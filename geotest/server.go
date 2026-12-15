// Package geotest is an in-memory fake of geo-api for testing code that uses
// go-geo, with no network beyond loopback and no real key.
//
//	srv := geotest.NewServer(t)
//	srv.AddPlace("boulder, co", geotest.Boulder)
//	client := geo.New(geotest.Key, geo.WithBaseURL(srv.URL))
//
// It serves the real geo.v1 GeocodeService, IpService and KeysService
// (MintFrontendToken) handlers over HTTP/1.1 and h2c (NewServer) or TLS
// (NewTLSServer), checks the Authorization header like geo-api does, records
// every call, and can fail the next calls with geo-api's exact rejections
// (RateLimitNext, QuotaNext, FailNext).
package geotest

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	geov1 "github.com/aidenappl/geo-proto/gen/go/geo/v1"
	"github.com/aidenappl/geo-proto/gen/go/geo/v1/geov1connect"
	"github.com/aidenappl/go-geo"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Key is the secret key the fake accepts. It is not a real key.
const Key = "geo_sk_" + "geotest_fake_key"

// Request is one recorded call.
type Request struct {
	// Procedure is the full method, e.g. "/geo.v1.GeocodeService/Forward".
	Procedure string
	// Protocol is "grpc", "connect" or "grpcweb".
	Protocol string
	Header   http.Header
	// Msg is the request message, e.g. *geov1.ForwardRequest.
	Msg proto.Message
}

// Method is the procedure's last part, e.g. "Forward".
func (r Request) Method() string { return r.Procedure[strings.LastIndex(r.Procedure, "/")+1:] }

// Server is a fake geo-api. Its fields and methods are safe for concurrent
// use.
type Server struct {
	*httptest.Server

	mu       sync.Mutex
	places   map[string][]geo.Place // normalised query → results
	all      []geo.Place            // every added place, for reverse and autocomplete
	ips      map[string]geo.IPLocation
	failures []*connect.Error
	requests []Request
	minted   int
	delay    time.Duration
}

// NewServer starts a fake over plain HTTP that speaks HTTP/1.1 and h2c, so
// a client with an http:// base URL (or LAN URL) uses gRPC, as it does
// against geo-api on the LAN. It is closed when the test ends.
func NewServer(t testing.TB) *Server {
	s := newServer()
	s.Server = httptest.NewUnstartedServer(s.handler())
	p := new(http.Protocols)
	p.SetHTTP1(true)
	p.SetUnencryptedHTTP2(true)
	s.Config.Protocols = p
	s.Start()
	t.Cleanup(s.Close)
	return s
}

// NewTLSServer starts a fake over HTTPS (HTTP/1.1 and HTTP/2), like
// geo-api.appleby.cloud. Pass geo.WithHTTPClient(srv.Client()) so the
// client trusts its certificate.
func NewTLSServer(t testing.TB) *Server {
	s := newServer()
	s.Server = httptest.NewUnstartedServer(s.handler())
	s.EnableHTTP2 = true
	s.StartTLS()
	t.Cleanup(s.Close)
	return s
}

func newServer() *Server {
	return &Server{places: map[string][]geo.Place{}, ips: map[string]geo.IPLocation{}}
}

func (s *Server) handler() http.Handler {
	opts := connect.WithInterceptors(s.interceptor())
	mux := http.NewServeMux()
	mux.Handle(geov1connect.NewGeocodeServiceHandler(geocodeHandler{s: s}, opts))
	mux.Handle(geov1connect.NewIpServiceHandler(ipHandler{s: s}, opts))
	mux.Handle(geov1connect.NewKeysServiceHandler(keysHandler{s: s}, opts))
	return mux
}

// AddPlace makes Forward, Structured and Autocomplete answer query (matched
// case- and space-insensitively) with places, and Reverse consider them.
func (s *Server) AddPlace(query string, places ...geo.Place) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := norm(query)
	s.places[k] = append(s.places[k], places...)
	s.all = append(s.all, places...)
}

// AddIP makes IP and IPBatch answer ip with loc (Found is set for you).
func (s *Server) AddIP(ip string, loc geo.IPLocation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	loc.IP = ip
	loc.Found = true
	s.ips[ip] = loc
}

// FailNext makes the next n calls fail with err, e.g. from Reject.
func (s *Server) FailNext(n int, err *connect.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for range n {
		s.failures = append(s.failures, err)
	}
}

// FailNextCode makes the next n calls fail with a bare code, e.g.
// connect.CodeUnavailable for a transient outage.
func (s *Server) FailNextCode(n int, code connect.Code) {
	s.FailNext(n, connect.NewError(code, fmt.Errorf("geotest: injected %s", code)))
}

// RateLimitNext makes the next n calls fail with RATE_LIMITED for scope
// ("key" or "ip") and retryAfter.
func (s *Server) RateLimitNext(n int, scope string, retryAfter time.Duration) {
	s.FailNext(n, Reject(geo.ReasonRateLimited, map[string]string{
		"scope":          scope,
		"retry_after_ms": strconv.FormatInt(retryAfter.Milliseconds(), 10),
	}))
}

// QuotaNext makes the next call fail with QUOTA_EXHAUSTED for period
// ("daily" or "monthly"), resetting at resetsAt.
func (s *Server) QuotaNext(period string, resetsAt time.Time) {
	s.FailNext(1, Reject(geo.ReasonQuotaExhausted, map[string]string{
		"period":    period,
		"resets_at": resetsAt.UTC().Format(time.RFC3339),
	}))
}

// SetDelay makes every call wait d before answering (0 to stop), for
// timeout tests. A call whose context ends first fails as the client sees it.
func (s *Server) SetDelay(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.delay = d
}

// Requests returns every call so far, oldest first.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.requests...)
}

// Reject builds geo-api's rejection for reason: the run's wire contract (the
// Connect code for the reason, a google.rpc.ErrorInfo with domain
// geo.appleby.cloud and the metadata, and a Retry-After header in whole
// seconds, rounded up, when it has retry_after_ms or resets_at).
func Reject(reason string, metadata map[string]string) *connect.Error {
	code := connect.CodeUnknown
	switch reason {
	case geo.ReasonRateLimited, geo.ReasonQuotaExhausted, geo.ReasonIPBlocked:
		code = connect.CodeResourceExhausted
	case geo.ReasonKeyInvalid, geo.ReasonKeyExpired:
		code = connect.CodeUnauthenticated
	case geo.ReasonOriginNotAllowed, geo.ReasonAppIDNotAllowed, geo.ReasonNetworkNotAllowed,
		geo.ReasonEndpointNotAllowed, geo.ReasonSecretKeyInBrowser:
		code = connect.CodePermissionDenied
	case geo.ReasonInvalidQuery:
		code = connect.CodeInvalidArgument
	}
	e := connect.NewError(code, fmt.Errorf("geotest: %s", strings.ToLower(strings.ReplaceAll(reason, "_", " "))))
	if d, err := connect.NewErrorDetail(&errdetails.ErrorInfo{Reason: reason, Domain: geo.ErrorDomain, Metadata: metadata}); err == nil {
		e.AddDetail(d)
	}
	if ms, err := strconv.ParseInt(metadata["retry_after_ms"], 10, 64); err == nil && ms > 0 {
		e.Meta().Set("Retry-After", strconv.FormatInt((ms+999)/1000, 10))
	} else if t, err := time.Parse(time.RFC3339, metadata["resets_at"]); err == nil {
		e.Meta().Set("Retry-After", strconv.FormatInt(int64(math.Ceil(time.Until(t).Seconds())), 10))
	}
	return e
}

// interceptor records the call, checks the key, then applies FailNext.
func (s *Server) interceptor() connect.UnaryInterceptorFunc {
	return func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			s.mu.Lock()
			msg, _ := req.Any().(proto.Message)
			s.requests = append(s.requests, Request{
				Procedure: req.Spec().Procedure,
				Protocol:  req.Peer().Protocol,
				Header:    req.Header().Clone(),
				Msg:       msg,
			})
			var fail *connect.Error
			if len(s.failures) > 0 {
				fail, s.failures = s.failures[0], s.failures[1:]
			}
			delay := s.delay
			s.mu.Unlock()

			if delay > 0 {
				select {
				case <-ctx.Done():
					return nil, connect.NewError(connect.CodeDeadlineExceeded, ctx.Err())
				case <-time.After(delay):
				}
			}
			if req.Header().Get("Authorization") != "Bearer "+Key {
				return nil, Reject(geo.ReasonKeyInvalid, nil)
			}
			if fail != nil {
				return nil, fail
			}
			return next(ctx, req)
		}
	}
}

func norm(q string) string { return strings.Join(strings.Fields(strings.ToLower(q)), " ") }

func (s *Server) lookup(q string, limit int32) []*geov1.Place {
	s.mu.Lock()
	defer s.mu.Unlock()
	return toProto(s.places[norm(q)], limit)
}

func toProto(ps []geo.Place, limit int32) []*geov1.Place {
	out := []*geov1.Place{}
	for _, p := range ps {
		if limit > 0 && len(out) >= int(limit) {
			break
		}
		out = append(out, PlaceToProto(p))
	}
	return out
}

func info() *geov1.LookupInfo {
	return &geov1.LookupInfo{ServedFrom: geov1.ServedFrom_SERVED_FROM_ENGINE, Took: durationpb.New(time.Millisecond)}
}

func invalid(field, _ string) *connect.Error {
	return Reject(geo.ReasonInvalidQuery, map[string]string{"field": field})
}

type geocodeHandler struct {
	geov1connect.UnimplementedGeocodeServiceHandler
	s *Server
}

func (h geocodeHandler) forward(r *geov1.ForwardRequest) (*geov1.ForwardResponse, *connect.Error) {
	if strings.TrimSpace(r.GetQuery()) == "" {
		return nil, invalid("query", "empty query")
	}
	return &geov1.ForwardResponse{Results: h.s.lookup(r.GetQuery(), r.GetLimit()), Info: info()}, nil
}

func (h geocodeHandler) structured(r *geov1.StructuredRequest) *geov1.StructuredResponse {
	a := r.GetAddress()
	var parts []string
	for _, p := range []string{a.GetHouseNumber() + " " + a.GetStreet(), a.GetLocality(), a.GetRegion(), a.GetPostcode(), a.GetCountry()} {
		if strings.TrimSpace(p) != "" {
			parts = append(parts, strings.TrimSpace(p))
		}
	}
	return &geov1.StructuredResponse{Results: h.s.lookup(strings.Join(parts, ", "), r.GetLimit()), Info: info()}
}

func (h geocodeHandler) reverse(r *geov1.ReverseRequest) *geov1.ReverseResponse {
	h.s.mu.Lock()
	var best *geo.Place
	bestD := math.Inf(1)
	for i := range h.s.all {
		p := &h.s.all[i]
		d := math.Hypot(p.Position.Lat-r.GetPosition().GetLat(), p.Position.Lng-r.GetPosition().GetLng())
		if d < bestD {
			best, bestD = p, d
		}
	}
	h.s.mu.Unlock()
	res := &geov1.ReverseResponse{Info: info()}
	if best != nil {
		res.Results = []*geov1.Place{PlaceToProto(*best)}
	}
	return res
}

func (h geocodeHandler) Forward(_ context.Context, req *connect.Request[geov1.ForwardRequest]) (*connect.Response[geov1.ForwardResponse], error) {
	res, err := h.forward(req.Msg)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(res), nil
}

func (h geocodeHandler) Structured(_ context.Context, req *connect.Request[geov1.StructuredRequest]) (*connect.Response[geov1.StructuredResponse], error) {
	return connect.NewResponse(h.structured(req.Msg)), nil
}

func (h geocodeHandler) Reverse(_ context.Context, req *connect.Request[geov1.ReverseRequest]) (*connect.Response[geov1.ReverseResponse], error) {
	return connect.NewResponse(h.reverse(req.Msg)), nil
}

// Autocomplete answers every added place whose query or label starts with
// the text typed so far.
func (h geocodeHandler) Autocomplete(_ context.Context, req *connect.Request[geov1.AutocompleteRequest]) (*connect.Response[geov1.AutocompleteResponse], error) {
	q := norm(req.Msg.GetQuery())
	res := &geov1.AutocompleteResponse{Info: info()}
	if q == "" {
		return connect.NewResponse(res), nil
	}
	h.s.mu.Lock()
	var hits []geo.Place
	seen := map[string]bool{}
	for k, ps := range h.s.places {
		for _, p := range ps {
			if (strings.HasPrefix(k, q) || strings.HasPrefix(norm(p.Label), q)) && !seen[p.ID+p.Label] {
				seen[p.ID+p.Label] = true
				hits = append(hits, p)
			}
		}
	}
	h.s.mu.Unlock()
	res.Results = toProto(hits, req.Msg.GetLimit())
	return connect.NewResponse(res), nil
}

func (h geocodeHandler) Batch(_ context.Context, req *connect.Request[geov1.BatchRequest]) (*connect.Response[geov1.BatchResponse], error) {
	res := &geov1.BatchResponse{}
	for i, it := range req.Msg.GetItems() {
		r := &geov1.BatchItemResult{Index: int32(i), Id: it.GetId()}
		switch v := it.GetRequest().(type) {
		case *geov1.BatchItem_Forward:
			if fr, err := h.forward(v.Forward); err != nil {
				r.Result = &geov1.BatchItemResult_Error{Error: &geov1.ItemError{Code: "invalid_argument", Message: err.Message()}}
			} else {
				r.Result = &geov1.BatchItemResult_Forward{Forward: fr}
			}
		case *geov1.BatchItem_Structured:
			r.Result = &geov1.BatchItemResult_Structured{Structured: h.structured(v.Structured)}
		case *geov1.BatchItem_Reverse:
			r.Result = &geov1.BatchItemResult_Reverse{Reverse: h.reverse(v.Reverse)}
		default:
			r.Result = &geov1.BatchItemResult_Error{Error: &geov1.ItemError{Code: "invalid_argument", Message: "empty item"}}
		}
		res.Results = append(res.Results, r)
	}
	return connect.NewResponse(res), nil
}

type ipHandler struct {
	geov1connect.UnimplementedIpServiceHandler
	s *Server
}

func (h ipHandler) locate(ip string) *geov1.IpLocation {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	if loc, ok := h.s.ips[ip]; ok {
		return IPLocationToProto(loc)
	}
	return &geov1.IpLocation{Ip: ip}
}

func (h ipHandler) Lookup(_ context.Context, req *connect.Request[geov1.LookupRequest]) (*connect.Response[geov1.LookupResponse], error) {
	if req.Msg.GetIp() == "" {
		return nil, invalid("ip", "empty ip")
	}
	return connect.NewResponse(&geov1.LookupResponse{Location: h.locate(req.Msg.GetIp()), Info: info()}), nil
}

func (h ipHandler) Batch(_ context.Context, req *connect.Request[geov1.IpServiceBatchRequest]) (*connect.Response[geov1.IpServiceBatchResponse], error) {
	res := &geov1.IpServiceBatchResponse{}
	for _, ip := range req.Msg.GetIps() {
		res.Locations = append(res.Locations, h.locate(ip))
	}
	return connect.NewResponse(res), nil
}

type keysHandler struct {
	geov1connect.UnimplementedKeysServiceHandler
	s *Server
}

// MintFrontendToken answers a fake geo_ft_ token, valid for the requested
// TTL (at most 15 minutes).
func (h keysHandler) MintFrontendToken(_ context.Context, req *connect.Request[geov1.MintFrontendTokenRequest]) (*connect.Response[geov1.MintFrontendTokenResponse], error) {
	if req.Msg.GetSubject() == "" {
		return nil, invalid("subject", "empty subject")
	}
	ttl := time.Duration(req.Msg.GetTtlSeconds()) * time.Second
	if ttl <= 0 || ttl > 15*time.Minute {
		ttl = 15 * time.Minute
	}
	h.s.mu.Lock()
	h.s.minted++
	n := h.s.minted
	h.s.mu.Unlock()
	return connect.NewResponse(&geov1.MintFrontendTokenResponse{
		FrontendToken: fmt.Sprintf("geo_ft_geotest_%d", n),
		ExpiresAt:     timestamppb.New(time.Now().Add(ttl)),
	}), nil
}
