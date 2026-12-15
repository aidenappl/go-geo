// Package geo is the Go client for Geo (geo.appleby.cloud), appleby.cloud's
// self-hosted geocoding, autocomplete and IP-location service.
//
//	client, err := geo.NewFromKeyring(ctx, "trailblaze", geo.WithLANURL("http://10.15.10.x:port"))
//	res, err := client.Forward(ctx, geo.ForwardRequest{Query: "Boulder, CO", Countries: []string{"US"}})
//	place, err := res.First() // errors.Is(err, geo.ErrNotFound) when nothing matched
//
// It speaks geo.v1 (github.com/aidenappl/geo-proto) through connect-go. With a
// LAN URL it calls geo-api directly with native gRPC over cleartext HTTP/2
// (h2c, one pooled connection), and falls back to the Connect protocol over
// HTTPS (geo-api.appleby.cloud, through Cloudflare) when the LAN address can't
// be reached. Without one, every call goes over HTTPS.
//
// The key (geo_sk_…) is sent only as an Authorization header. It never appears
// in an error, a log line or the client's String().
package geo

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"github.com/aidenappl/geo-proto/gen/go/geo/v1/geov1connect"
)

// DefaultBaseURL is the production API, through Cloudflare.
const DefaultBaseURL = "https://geo-api.appleby.cloud"

// Version is reported in the User-Agent.
const Version = "0.1.0"

// Defaults.
const (
	// DefaultTimeout bounds a whole call, retries and fallback included,
	// unless the caller's context has an earlier deadline.
	DefaultTimeout = 5 * time.Second
	// DefaultAttempts is how many times a retryable failure is tried.
	DefaultAttempts = 3
	// DefaultMaxRetryWait is the longest RATE_LIMITED Retry-After the client
	// waits out by itself; a longer one is returned as a *RateLimitError.
	DefaultMaxRetryWait = time.Second
	// lanCooldown is how long the client skips an unreachable LAN address
	// before trying it again.
	lanCooldown = 30 * time.Second
)

// Protocol is the wire protocol for the base URL.
type Protocol int

const (
	// ProtocolAuto (the default) picks gRPC over h2c for an http:// URL and
	// Connect for https://.
	ProtocolAuto Protocol = iota
	// ProtocolConnect is the Connect protocol over HTTP/1.1 or HTTP/2; it
	// works through any proxy.
	ProtocolConnect
	// ProtocolGRPC is native gRPC. Over http:// it needs a server that speaks
	// h2c with prior knowledge, which geo-api does.
	ProtocolGRPC
)

// Client calls Geo with an app's secret key (geo_sk_…). It is safe for
// concurrent use; build one per process and share it.
type Client struct {
	key          string
	baseURL      string
	lanURL       string
	http         *http.Client
	protocol     Protocol
	attempts     int
	timeout      time.Duration
	maxRetryWait time.Duration
	language     string

	web *transport // baseURL
	lan *transport // lanURL; nil without one
	// lanDownUntil is a unix-nano time before which the LAN is skipped.
	lanDownUntil atomic.Int64
}

// transport is the generated clients for one base URL.
type transport struct {
	name    string // "lan" or "web", for tests and errors
	geocode geov1connect.GeocodeServiceClient
	ip      geov1connect.IpServiceClient
	keys    geov1connect.KeysServiceClient
}

// Option configures a Client.
type Option func(*Client)

// WithBaseURL replaces DefaultBaseURL, e.g. a staging host. An http:// URL is
// called with gRPC over h2c.
func WithBaseURL(u string) Option { return func(c *Client) { c.baseURL = strings.TrimRight(u, "/") } }

// WithLANURL sets geo-api's LAN address (http://host:port). Calls go there
// first, as gRPC over h2c on one pooled HTTP/2 connection, and fall back to
// the base URL when it can't be reached. Empty means HTTPS only.
func WithLANURL(u string) Option { return func(c *Client) { c.lanURL = strings.TrimRight(u, "/") } }

// WithHTTPClient replaces the HTTP client used for the base URL (default:
// pooled, HTTP/1.1 and HTTP/2 over TLS). The LAN client is always the
// built-in h2c one.
func WithHTTPClient(h *http.Client) Option { return func(c *Client) { c.http = h } }

// WithProtocol overrides the protocol ProtocolAuto picks for the base URL.
func WithProtocol(p Protocol) Option { return func(c *Client) { c.protocol = p } }

// WithAttempts sets how many times a retryable failure is tried (default 3).
// Every geo.v1 call is safe to retry.
func WithAttempts(n int) Option {
	return func(c *Client) {
		if n > 0 {
			c.attempts = n
		}
	}
}

// WithTimeout bounds each call, retries and fallback included (default 5s).
// A context with an earlier deadline wins.
func WithTimeout(d time.Duration) Option {
	return func(c *Client) {
		if d > 0 {
			c.timeout = d
		}
	}
}

// WithMaxRetryWait is the longest RATE_LIMITED wait the client sits out
// before retrying (default 1s). 0 never waits: every rate limit is returned.
func WithMaxRetryWait(d time.Duration) Option {
	return func(c *Client) {
		if d >= 0 {
			c.maxRetryWait = d
		}
	}
}

// WithLanguage sets the BCP 47 language for labels and names on every
// request that doesn't set its own, e.g. "en".
func WithLanguage(lang string) Option { return func(c *Client) { c.language = lang } }

// New builds a client. key is an app's geo_sk_ secret key: see
// NewFromKeyring for reading it from Keyring.
func New(key string, opts ...Option) *Client {
	c := &Client{
		key:          key,
		baseURL:      DefaultBaseURL,
		attempts:     DefaultAttempts,
		timeout:      DefaultTimeout,
		maxRetryWait: DefaultMaxRetryWait,
	}
	for _, o := range opts {
		o(c)
	}
	interceptors := connect.WithInterceptors(c.authInterceptor())

	grpc := c.protocol == ProtocolGRPC ||
		(c.protocol == ProtocolAuto && strings.HasPrefix(c.baseURL, "http://"))
	if c.http == nil {
		c.http = pooledHTTPClient(grpc && strings.HasPrefix(c.baseURL, "http://"))
	}
	webOpts := []connect.ClientOption{interceptors}
	if grpc {
		webOpts = append(webOpts, connect.WithGRPC())
	}
	c.web = newTransport("web", c.http, c.baseURL, webOpts...)
	if c.lanURL != "" {
		c.lan = newTransport("lan", pooledHTTPClient(true), c.lanURL, interceptors, connect.WithGRPC())
	}
	return c
}

func newTransport(name string, h *http.Client, base string, opts ...connect.ClientOption) *transport {
	return &transport{
		name:    name,
		geocode: geov1connect.NewGeocodeServiceClient(h, base, opts...),
		ip:      geov1connect.NewIpServiceClient(h, base, opts...),
		keys:    geov1connect.NewKeysServiceClient(h, base, opts...),
	}
}

// pooledHTTPClient keeps connections open between calls. For h2c it speaks
// only HTTP/2 over cleartext with prior knowledge, which multiplexes every
// call over one connection. The per-call deadline comes from the context.
func pooledHTTPClient(h2c bool) *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.MaxIdleConns = 64
	t.MaxIdleConnsPerHost = 16
	t.IdleConnTimeout = 90 * time.Second
	if h2c {
		p := new(http.Protocols)
		p.SetUnencryptedHTTP2(true)
		t.Protocols = p
	}
	return &http.Client{Transport: t}
}

// String describes the client without its key, so printing one is safe.
func (c *Client) String() string {
	lan := c.lanURL
	if lan == "" {
		lan = "none"
	}
	return fmt.Sprintf("geo.Client{base: %s, lan: %s, key: %s}", c.baseURL, lan, redactKey(c.key))
}

// GoString is String, for %#v.
func (c *Client) GoString() string { return c.String() }

// redactKey keeps only the key's type prefix.
func redactKey(k string) string {
	for _, p := range []string{"geo_sk_", "geo_pk_", "geo_ft_"} {
		if strings.HasPrefix(k, p) {
			return p + "[redacted]"
		}
	}
	if k == "" {
		return "[none]"
	}
	return "[redacted]"
}

// authInterceptor adds the key and the User-Agent to every call.
func (c *Client) authInterceptor() connect.UnaryInterceptorFunc {
	return func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			req.Header().Set("Authorization", "Bearer "+c.key)
			req.Header().Set("User-Agent", "go-geo/"+Version)
			return next(ctx, req)
		}
	}
}

// call runs one RPC with the client's timeout, LAN-first routing, HTTPS
// fallback and retries. fn makes the call on a transport.
func call[Res any](ctx context.Context, c *Client, fn func(context.Context, *transport) (*connect.Response[Res], error)) (*Res, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}
	var last error
	for attempt := 0; attempt < c.attempts; attempt++ {
		if attempt > 0 {
			wait := backoff(attempt)
			if rl := rateLimitWait(last); rl > 0 {
				wait = rl
			}
			if err := sleep(ctx, wait); err != nil {
				return nil, c.wrapErr(last)
			}
		}
		res, err := once(ctx, c, fn)
		if err == nil {
			return res.Msg, nil
		}
		last = err
		if !c.retryable(ctx, err) {
			break
		}
	}
	return nil, c.wrapErr(last)
}

// once makes one attempt: on the LAN when it is configured and not cooling
// down, falling straight through to the base URL when the LAN can't be
// reached (that fallback is not counted as a retry).
func once[Res any](ctx context.Context, c *Client, fn func(context.Context, *transport) (*connect.Response[Res], error)) (*connect.Response[Res], error) {
	if c.lan != nil && time.Now().UnixNano() >= c.lanDownUntil.Load() {
		res, err := fn(ctx, c.lan)
		if err == nil || !unreachable(err) || ctx.Err() != nil {
			return res, err
		}
		c.lanDownUntil.Store(time.Now().Add(lanCooldown).UnixNano())
	}
	return fn(ctx, c.web)
}

// UsingLAN reports whether calls currently go to the LAN address first
// (false without one, or for 30s after it was unreachable).
func (c *Client) UsingLAN() bool {
	return c.lan != nil && time.Now().UnixNano() >= c.lanDownUntil.Load()
}

func backoff(attempt int) time.Duration { return time.Duration(100<<attempt) * time.Millisecond }

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// unreachable reports a failure to reach the server at all: nothing answered,
// so trying another address is safe and useful.
func unreachable(err error) bool {
	var ne net.Error
	if errors.As(err, &ne) {
		return true
	}
	if errors.Is(err, net.ErrClosed) {
		return true
	}
	var ce *connect.Error
	if errors.As(err, &ce) && ce.Code() == connect.CodeUnavailable && ce.Meta().Get("Content-Type") == "" {
		// Unavailable without any response headers: connect's own code for
		// a failed dial or a reset connection.
		return true
	}
	return false
}

// retryable reports whether err is worth another attempt: transient server
// and transport failures, and a short RATE_LIMITED. Never QUOTA_EXHAUSTED,
// IP_BLOCKED, auth, validation or not-found answers.
func (c *Client) retryable(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	if unreachable(err) {
		return true
	}
	switch connect.CodeOf(err) {
	case connect.CodeUnavailable, connect.CodeAborted, connect.CodeInternal:
		return true
	case connect.CodeResourceExhausted:
		info := errorInfo(err)
		if info == nil || info.reason != ReasonRateLimited {
			return false
		}
		wait := rateLimitWait(err)
		return wait > 0 && wait <= c.maxRetryWait
	}
	return false
}
