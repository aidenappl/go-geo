package geo_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	geov1 "github.com/aidenappl/geo-proto/gen/go/geo/v1"
	"github.com/aidenappl/go-geo"
	"github.com/aidenappl/go-geo/geotest"
)

func newClient(t *testing.T, opts ...geo.Option) (*geo.Client, *geotest.Server) {
	t.Helper()
	srv := geotest.NewServer(t)
	srv.AddPlace("Boulder, CO", geotest.Boulder)
	srv.AddPlace("Denver", geotest.Denver)
	opts = append([]geo.Option{geo.WithBaseURL(srv.URL), geo.WithMaxRetryWait(0)}, opts...)
	return geo.New(geotest.Key, opts...), srv
}

func TestForwardOverH2CGRPC(t *testing.T) {
	c, srv := newClient(t, geo.WithLanguage("en"))
	res, err := c.Forward(context.Background(), geo.ForwardRequest{Query: "  boulder,   co", Countries: []string{"US"}})
	if err != nil {
		t.Fatal(err)
	}
	p, err := res.First()
	if err != nil {
		t.Fatal(err)
	}
	if p.Label != geotest.Boulder.Label || p.Address.RegionCode != "CO" || p.MatchLevel != geo.MatchLocality ||
		p.Source != "photon" || p.Position != geotest.Boulder.Position {
		t.Fatalf("place = %+v", p)
	}
	if res.Info.ServedFrom != "engine" || res.Info.Took != time.Millisecond {
		t.Fatalf("info = %+v", res.Info)
	}
	reqs := srv.Requests()
	if len(reqs) != 1 {
		t.Fatalf("%d requests", len(reqs))
	}
	r := reqs[0]
	if r.Method() != "Forward" || r.Protocol != connect.ProtocolGRPC {
		t.Fatalf("method %s protocol %s", r.Method(), r.Protocol)
	}
	if r.Header.Get("Authorization") != "Bearer "+geotest.Key || !strings.HasPrefix(r.Header.Get("User-Agent"), "go-geo/"+geo.Version) {
		t.Fatalf("headers %v", r.Header)
	}
	if fr := r.Msg.(*geov1.ForwardRequest); fr.GetLanguage() != "en" || fr.GetCountries()[0] != "US" {
		t.Fatalf("request %v", fr)
	}
}

func TestForwardOverTLSConnect(t *testing.T) {
	srv := geotest.NewTLSServer(t)
	srv.AddPlace("boulder", geotest.Boulder)
	c := geo.New(geotest.Key, geo.WithBaseURL(srv.URL), geo.WithHTTPClient(srv.Client()))
	res, err := c.Forward(context.Background(), geo.ForwardRequest{Query: "Boulder"})
	if err != nil || len(res.Places) != 1 {
		t.Fatalf("%v %v", res, err)
	}
	if p := srv.Requests()[0].Protocol; p != connect.ProtocolConnect {
		t.Fatalf("protocol %s", p)
	}
}

func TestNoMatchIsNotAnError(t *testing.T) {
	c, _ := newClient(t)
	res, err := c.Forward(context.Background(), geo.ForwardRequest{Query: "nowhere at all"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := res.First(); !errors.Is(err, geo.ErrNotFound) {
		t.Fatalf("First on no results = %v", err)
	}
}

func TestStructuredReverseAutocomplete(t *testing.T) {
	c, srv := newClient(t)
	srv.AddPlace("boulder, co, us", geotest.Boulder)
	ctx := context.Background()

	res, err := c.Structured(ctx, geo.StructuredRequest{Address: geo.StructuredAddress{Locality: "Boulder", Region: "CO", Country: "US"}})
	if err != nil || len(res.Places) != 1 {
		t.Fatalf("structured %v %v", res, err)
	}

	res, err = c.Reverse(ctx, geo.ReverseRequest{Position: geo.LatLng{Lat: 39.7, Lng: -105.0}, Level: geo.MatchLocality})
	if err != nil {
		t.Fatal(err)
	}
	if p, _ := res.First(); p.ID != geotest.Denver.ID {
		t.Fatalf("reverse got %q", p.ID)
	}
	last := srv.Requests()[len(srv.Requests())-1].Msg.(*geov1.ReverseRequest)
	if last.GetLevel() != geov1.MatchLevel_MATCH_LEVEL_LOCALITY {
		t.Fatalf("level %v", last.GetLevel())
	}
	if _, err := c.Reverse(ctx, geo.ReverseRequest{Level: "galaxy"}); !errors.Is(err, geo.ErrInvalid) {
		t.Fatalf("bad level = %v", err)
	}

	res, err = c.Autocomplete(ctx, geo.AutocompleteRequest{Query: "Den", SessionID: "s1"})
	if err != nil || len(res.Places) != 1 || res.Places[0].ID != geotest.Denver.ID {
		t.Fatalf("autocomplete %v %v", res, err)
	}
}

func TestBatch(t *testing.T) {
	c, _ := newClient(t)
	out, err := c.Batch(context.Background(), []geo.BatchItem{
		{ID: "a", Forward: &geo.ForwardRequest{Query: "Denver"}},
		{ID: "b", Forward: &geo.ForwardRequest{Query: " "}},
		{ID: "c", Reverse: &geo.ReverseRequest{Position: geotest.Boulder.Position}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 3 || out[0].ID != "a" || out[0].Results.Places[0].ID != geotest.Denver.ID {
		t.Fatalf("batch %+v", out)
	}
	if !errors.Is(out[1].Err, geo.ErrInvalid) || out[1].Results != nil {
		t.Fatalf("item b = %+v", out[1])
	}
	if out[2].Index != 2 || out[2].Results.Places[0].ID != geotest.Boulder.ID {
		t.Fatalf("item c = %+v", out[2])
	}

	_, err = c.Batch(context.Background(), []geo.BatchItem{{ID: "x"}})
	if !errors.Is(err, geo.ErrInvalid) {
		t.Fatalf("empty item = %v", err)
	}
}

func TestIP(t *testing.T) {
	c, srv := newClient(t)
	srv.AddIP("192.0.2.10", geo.IPLocation{
		Address: geo.Address{Locality: "Boulder", CountryCode: "US"}, AccuracyRadiusKm: 20,
		TimeZone: "America/Denver", Network: "192.0.2.0/24", ASN: &geo.ASN{Number: 64500, Organization: "Example"},
		Source: "geolite2",
	})
	loc, err := c.IP(context.Background(), "192.0.2.10")
	if err != nil {
		t.Fatal(err)
	}
	if !loc.Found || loc.TimeZone != "America/Denver" || loc.ASN.Number != 64500 || loc.Source != "geolite2" {
		t.Fatalf("loc %+v", loc)
	}
	locs, err := c.IPBatch(context.Background(), []string{"192.0.2.10", "10.0.0.1"})
	if err != nil || len(locs) != 2 || !locs[0].Found || locs[1].Found || locs[1].IP != "10.0.0.1" {
		t.Fatalf("batch %+v %v", locs, err)
	}
}

func TestMintFrontendToken(t *testing.T) {
	c, srv := newClient(t)
	tok, err := c.MintFrontendToken(context.Background(), geo.FrontendTokenRequest{
		Subject: "hmac-of-user", TTL: 5 * time.Minute, Origin: "https://app.example",
		Endpoints: []geo.Endpoint{geo.EndpointAutocomplete, geo.EndpointReverse},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(tok.Token, "geo_ft_") || time.Until(tok.ExpiresAt) > 5*time.Minute+time.Second {
		t.Fatalf("token %v", tok)
	}
	if s := fmt.Sprint(tok); strings.Contains(s, tok.Token) {
		t.Fatalf("String() shows the token: %s", s)
	}
	req := srv.Requests()[0].Msg.(*geov1.MintFrontendTokenRequest)
	if req.GetTtlSeconds() != 300 || req.GetOrigin() != "https://app.example" || len(req.GetAllowedEndpoints().GetValues()) != 2 {
		t.Fatalf("request %v", req)
	}
	if _, err := c.MintFrontendToken(context.Background(), geo.FrontendTokenRequest{Subject: "s", Endpoints: []geo.Endpoint{"teleport"}}); !errors.Is(err, geo.ErrInvalid) {
		t.Fatalf("bad endpoint = %v", err)
	}
}

func TestRetriesTransientFailures(t *testing.T) {
	c, srv := newClient(t)
	srv.FailNextCode(2, connect.CodeUnavailable)
	if _, err := c.Forward(context.Background(), geo.ForwardRequest{Query: "Denver"}); err != nil {
		t.Fatal(err)
	}
	if n := len(srv.Requests()); n != 3 {
		t.Fatalf("%d requests, want 3", n)
	}

	srv.FailNextCode(3, connect.CodeUnavailable)
	_, err := c.Forward(context.Background(), geo.ForwardRequest{Query: "Denver"})
	if !errors.Is(err, geo.ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if n := len(srv.Requests()); n != 6 {
		t.Fatalf("%d requests, want 6", n)
	}
}

func TestDoesNotRetryPermanentFailures(t *testing.T) {
	for _, code := range []connect.Code{connect.CodeInvalidArgument, connect.CodeNotFound, connect.CodePermissionDenied, connect.CodeFailedPrecondition} {
		c, srv := newClient(t)
		srv.FailNextCode(1, code)
		_, err := c.Forward(context.Background(), geo.ForwardRequest{Query: "Denver"})
		if err == nil || len(srv.Requests()) != 1 {
			t.Fatalf("%s: err %v after %d requests", code, err, len(srv.Requests()))
		}
	}
}

func TestShortRateLimitIsWaitedOut(t *testing.T) {
	c, srv := newClient(t, geo.WithMaxRetryWait(time.Second))
	srv.RateLimitNext(1, "key", 50*time.Millisecond)
	start := time.Now()
	if _, err := c.Forward(context.Background(), geo.ForwardRequest{Query: "Denver"}); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < 50*time.Millisecond {
		t.Fatalf("retried after %s, before Retry-After", d)
	}
	if n := len(srv.Requests()); n != 2 {
		t.Fatalf("%d requests", n)
	}
}

func TestLongRateLimitIsReturned(t *testing.T) {
	c, srv := newClient(t, geo.WithMaxRetryWait(time.Second))
	srv.RateLimitNext(1, "ip", 5*time.Second)
	_, err := c.Forward(context.Background(), geo.ForwardRequest{Query: "Denver"})
	var rl *geo.RateLimitError
	if !errors.As(err, &rl) || !errors.Is(err, geo.ErrRateLimited) {
		t.Fatalf("err = %#v", err)
	}
	if rl.Scope != "ip" || rl.RetryAfter != 5*time.Second || rl.Err.Reason != geo.ReasonRateLimited {
		t.Fatalf("rate limit = %+v", rl)
	}
	if n := len(srv.Requests()); n != 1 {
		t.Fatalf("%d requests", n)
	}
}

func TestQuotaIsNeverRetried(t *testing.T) {
	c, srv := newClient(t, geo.WithMaxRetryWait(time.Hour), geo.WithAttempts(5))
	resets := time.Now().Add(3 * time.Hour).UTC().Truncate(time.Second)
	srv.QuotaNext("daily", resets)
	_, err := c.Forward(context.Background(), geo.ForwardRequest{Query: "Denver"})
	var q *geo.QuotaError
	if !errors.As(err, &q) || !errors.Is(err, geo.ErrQuotaExhausted) || errors.Is(err, geo.ErrRateLimited) {
		t.Fatalf("err = %v", err)
	}
	if q.Period != "daily" || !q.ResetsAt.Equal(resets) {
		t.Fatalf("quota = %+v", q)
	}
	if n := len(srv.Requests()); n != 1 {
		t.Fatalf("%d requests, want 1", n)
	}
}

// TestErrorContract maps every reason in the run #67 wire contract to its
// sentinel and typed error.
func TestErrorContract(t *testing.T) {
	cases := []struct {
		reason   string
		meta     map[string]string
		sentinel error
		auth     bool
	}{
		{geo.ReasonRateLimited, map[string]string{"scope": "key", "retry_after_ms": "2500"}, geo.ErrRateLimited, false},
		{geo.ReasonQuotaExhausted, map[string]string{"period": "monthly", "resets_at": "2027-01-01T00:00:00Z"}, geo.ErrQuotaExhausted, false},
		{geo.ReasonIPBlocked, map[string]string{"retry_after_ms": "60000"}, geo.ErrRateLimited, false},
		{geo.ReasonKeyInvalid, nil, geo.ErrUnauthenticated, true},
		{geo.ReasonKeyExpired, nil, geo.ErrUnauthenticated, true},
		{geo.ReasonOriginNotAllowed, nil, geo.ErrPermissionDenied, true},
		{geo.ReasonAppIDNotAllowed, nil, geo.ErrPermissionDenied, true},
		{geo.ReasonNetworkNotAllowed, nil, geo.ErrPermissionDenied, true},
		{geo.ReasonEndpointNotAllowed, nil, geo.ErrPermissionDenied, true},
		{geo.ReasonSecretKeyInBrowser, nil, geo.ErrPermissionDenied, true},
		{geo.ReasonInvalidQuery, map[string]string{"field": "query"}, geo.ErrInvalid, false},
	}
	for _, tc := range cases {
		t.Run(tc.reason, func(t *testing.T) {
			c, srv := newClient(t)
			srv.FailNext(1, geotest.Reject(tc.reason, tc.meta))
			_, err := c.Forward(context.Background(), geo.ForwardRequest{Query: "Denver"})
			if !errors.Is(err, tc.sentinel) {
				t.Fatalf("err = %v, want %v", err, tc.sentinel)
			}
			var ge *geo.Error
			if !errors.As(err, &ge) || ge.Reason != tc.reason {
				t.Fatalf("reason = %v", ge)
			}
			for k, v := range tc.meta {
				if ge.Metadata[k] != v {
					t.Fatalf("metadata %s = %q", k, ge.Metadata[k])
				}
			}
			var ae *geo.AuthError
			if errors.As(err, &ae) != tc.auth || (tc.auth && ae.Reason != tc.reason) {
				t.Fatalf("AuthError = %v, want %v", ae, tc.auth)
			}
			if n := len(srv.Requests()); n != 1 {
				t.Fatalf("%d requests, want 1 (no retry)", n)
			}
		})
	}
}

func TestTimeout(t *testing.T) {
	c, srv := newClient(t, geo.WithTimeout(100*time.Millisecond))
	srv.SetDelay(time.Second)
	start := time.Now()
	_, err := c.Forward(context.Background(), geo.ForwardRequest{Query: "Denver"})
	if !errors.Is(err, geo.ErrUnavailable) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if d := time.Since(start); d > 900*time.Millisecond {
		t.Fatalf("took %s", d)
	}

	// The caller's own deadline wins over WithTimeout.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	c2 := geo.New(geotest.Key, geo.WithBaseURL(srv.URL), geo.WithTimeout(time.Minute))
	if _, err := c2.Forward(ctx, geo.ForwardRequest{Query: "Denver"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ctx deadline: %v", err)
	}
}

func TestCanceledContextPassesThrough(t *testing.T) {
	c, _ := newClient(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Forward(ctx, geo.ForwardRequest{Query: "Denver"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

// closedAddr is a loopback address nothing listens on.
func closedAddr(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	return "http://" + addr
}

func TestLANFirst(t *testing.T) {
	lan := geotest.NewServer(t)
	lan.AddPlace("denver", geotest.Denver)
	web := geotest.NewTLSServer(t)
	c := geo.New(geotest.Key, geo.WithLANURL(lan.URL), geo.WithBaseURL(web.URL), geo.WithHTTPClient(web.Client()))
	for range 3 {
		if _, err := c.Forward(context.Background(), geo.ForwardRequest{Query: "Denver"}); err != nil {
			t.Fatal(err)
		}
	}
	if len(lan.Requests()) != 3 || len(web.Requests()) != 0 || !c.UsingLAN() {
		t.Fatalf("lan %d web %d", len(lan.Requests()), len(web.Requests()))
	}
	if p := lan.Requests()[0].Protocol; p != connect.ProtocolGRPC {
		t.Fatalf("LAN protocol %s", p)
	}
}

func TestFallsBackToHTTPSWhenLANIsDown(t *testing.T) {
	web := geotest.NewTLSServer(t)
	web.AddPlace("denver", geotest.Denver)
	c := geo.New(geotest.Key, geo.WithLANURL(closedAddr(t)), geo.WithBaseURL(web.URL), geo.WithHTTPClient(web.Client()))
	res, err := c.Forward(context.Background(), geo.ForwardRequest{Query: "Denver"})
	if err != nil || len(res.Places) != 1 {
		t.Fatalf("%v %v", res, err)
	}
	if c.UsingLAN() {
		t.Fatal("still using the LAN after it was unreachable")
	}
	if _, err := c.Forward(context.Background(), geo.ForwardRequest{Query: "Denver"}); err != nil {
		t.Fatal(err)
	}
	if n := len(web.Requests()); n != 2 {
		t.Fatalf("web got %d requests", n)
	}
}

func TestLANAnswersAreNotRetriedOverHTTPS(t *testing.T) {
	lan := geotest.NewServer(t)
	web := geotest.NewTLSServer(t)
	c := geo.New(geotest.Key, geo.WithLANURL(lan.URL), geo.WithBaseURL(web.URL), geo.WithHTTPClient(web.Client()))
	lan.FailNext(1, geotest.Reject(geo.ReasonEndpointNotAllowed, nil))
	if _, err := c.Forward(context.Background(), geo.ForwardRequest{Query: "Denver"}); !errors.Is(err, geo.ErrPermissionDenied) {
		t.Fatalf("err = %v", err)
	}
	if len(web.Requests()) != 0 || !c.UsingLAN() {
		t.Fatal("a LAN answer fell back to HTTPS")
	}
}

func TestUnreachableEverywhere(t *testing.T) {
	c := geo.New(geotest.Key, geo.WithBaseURL(closedAddr(t)), geo.WithAttempts(2))
	_, err := c.Forward(context.Background(), geo.ForwardRequest{Query: "Denver"})
	var ge *geo.Error
	if !errors.Is(err, geo.ErrUnavailable) || !errors.As(err, &ge) || ge.Code != "unavailable" {
		t.Fatalf("err = %v", err)
	}
}

// TestKeyNeverLeaks proves the key is absent from the client's String(),
// every %v form, and errors, including one whose server message echoed it.
func TestKeyNeverLeaks(t *testing.T) {
	// Built at runtime: a realistic-looking key that the fake rejects.
	key := "geo_sk_" + strings.Repeat("Zq7", 10)
	srv := geotest.NewServer(t)
	lanDown := closedAddr(t)
	c := geo.New(key, geo.WithBaseURL(srv.URL), geo.WithLANURL(lanDown))

	var outputs []string
	for _, f := range []string{"%v", "%+v", "%#v", "%s"} {
		outputs = append(outputs, fmt.Sprintf(f, c))
	}

	_, err := c.Forward(context.Background(), geo.ForwardRequest{Query: "Denver"})
	if !errors.Is(err, geo.ErrUnauthenticated) {
		t.Fatalf("wrong key: %v", err)
	}
	outputs = append(outputs, err.Error(), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err))

	// A server (or proxy) that echoes the Authorization header back.
	good := geo.New(geotest.Key, geo.WithBaseURL(srv.URL))
	srv.FailNext(1, connect.NewError(connect.CodeInternal, fmt.Errorf("bad header Bearer %s", geotest.Key)))
	srv.FailNext(2, connect.NewError(connect.CodeInternal, fmt.Errorf("bad header Bearer %s", geotest.Key)))
	_, err = good.Forward(context.Background(), geo.ForwardRequest{Query: "Denver"})
	if err == nil {
		t.Fatal("want an error")
	}
	echoed := []string{err.Error(), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err)}
	for _, s := range echoed {
		if strings.Contains(s, geotest.Key) {
			t.Fatalf("echoed key leaked: %s", s)
		}
	}
	if !strings.Contains(err.Error(), "geo_sk_[redacted]") {
		t.Fatalf("echoed key not redacted: %s", err)
	}

	for _, s := range outputs {
		if strings.Contains(s, key) || strings.Contains(s, "Zq7Zq7") {
			t.Fatalf("key leaked: %s", s)
		}
	}
	if !strings.Contains(outputs[0], "geo_sk_[redacted]") {
		t.Fatalf("String() = %s", outputs[0])
	}
}

func TestKeyName(t *testing.T) {
	for in, want := range map[string]string{"trailblaze": "TRAILBLAZE_GEO_API_KEY", "trailblaze-web": "TRAILBLAZE_WEB_GEO_API_KEY", " sns ": "SNS_GEO_API_KEY"} {
		if got := geo.KeyName(in); got != want {
			t.Fatalf("KeyName(%q) = %q", in, got)
		}
	}
}

func TestNewFromKeyring(t *testing.T) {
	t.Setenv("KEYRING_URL", "")
	t.Setenv("KEYRING_ACCESS_KEY_ID", "")
	t.Setenv("KEYRING_SECRET_ACCESS_KEY", "")

	srv := geotest.NewServer(t)
	srv.AddPlace("denver", geotest.Denver)
	t.Setenv("GEOTEST_APP_GEO_API_KEY", geotest.Key)
	c, err := geo.NewFromKeyring(context.Background(), "geotest-app", geo.WithBaseURL(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Forward(context.Background(), geo.ForwardRequest{Query: "Denver"}); err != nil {
		t.Fatal(err)
	}

	// A frontend key in the backend slot is refused without echoing it.
	pk := "geo_pk_" + strings.Repeat("Xy9", 8)
	t.Setenv("GEOTEST_APP_GEO_API_KEY", pk)
	_, err = geo.NewFromKeyring(context.Background(), "geotest-app")
	if err == nil || strings.Contains(err.Error(), pk) || !strings.Contains(err.Error(), "GEOTEST_APP_GEO_API_KEY") {
		t.Fatalf("err = %v", err)
	}

	_, err = geo.NewFromKeyring(context.Background(), "geotest-missing")
	if err == nil || !strings.Contains(err.Error(), "GEOTEST_MISSING_GEO_API_KEY") {
		t.Fatalf("missing: %v", err)
	}
}
