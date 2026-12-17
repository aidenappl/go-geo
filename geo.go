// Package geo is the Go client for Geo (geo.appleby.cloud), appleby.cloud's
// self-hosted geocoding, autocomplete and IP-location service.
//
//	client, err := geo.NewFromKeyring(ctx, "trailblaze", geo.WithLANURLs("http://10.15.10.x:8098", "http://10.15.10.x:8099"))
//	res, err := client.Forward(ctx, geo.ForwardRequest{Query: "Boulder, CO", Countries: []string{"US"}})
//	place, err := res.First() // errors.Is(err, geo.ErrNotFound) when nothing matched
//
// It speaks geo.v1 (github.com/aidenappl/geo-proto) through connect-go. With a
// LAN URL it calls geo-api directly with native gRPC over cleartext HTTP/2
// (h2c, one pooled connection per address). With several, each call goes to
// the healthy one with the fewest calls in flight (ties in turn), and an
// address that can't be reached is skipped for 30s while the others carry the
// load. Only when no LAN address is reachable does it fall back to the Connect
// protocol over HTTPS (geo-api.appleby.cloud, through Cloudflare). Without
// one, every call goes over HTTPS.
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
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"github.com/aidenappl/geo-proto/gen/go/geo/v1/geov1connect"
)

// DefaultBaseURL is the production API, through Cloudflare.
const DefaultBaseURL = "https://geo-api.appleby.cloud"

// Version is reported in the User-Agent.
const Version = "0.2.0"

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
	lanURLs      []string
	http         *http.Client
	protocol     Protocol
	attempts     int
	timeout      time.Duration
	maxRetryWait time.Duration
	language     string

	web  *transport    // baseURL
	lans []*lanAddr    // one per LAN URL; empty without one
	next atomic.Uint64 // rotates the tie-break among equally busy addresses
}

// lanAddr is one LAN address with its own health and load.
type lanAddr struct {
	url string
	t   *transport
	// downUntil is a unix-nano time before which the address is skipped.
	downUntil atomic.Int64
	inFlight  atomic.Int64
}

func (l *lanAddr) healthy(now int64) bool { return now >= l.downUntil.Load() }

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

// WithLANURL adds a geo-api LAN address (http://host:port). Calls go to the
// LAN first, as gRPC over h2c on one pooled HTTP/2 connection per address,
// and fall back to the base URL only when no LAN address can be reached.
// Empty adds nothing (HTTPS only). A comma-separated list adds each address,
// so one env var (GEO_LAN_URL="http://a:8098,http://a:8099") can carry
// several; repeated calls add up. See WithLANURLs.
func WithLANURL(u string) Option { return WithLANURLs(strings.Split(u, ",")...) }

// WithLANURLs adds several geo-api LAN addresses, e.g. the copies of one
// geo-api on different ports. Each call goes to the healthy address with the
// fewest calls in flight, taking turns among equals; one that can't be
// reached is skipped for 30s and the call moves to the next. Duplicates and
// empty entries are ignored.
func WithLANURLs(urls ...string) Option {
	return func(c *Client) {
		for _, u := range urls {
			u = strings.TrimRight(strings.TrimSpace(u), "/")
			if u != "" && !slices.Contains(c.lanURLs, u) {
				c.lanURLs = append(c.lanURLs, u)
			}
		}
	}
}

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
	if len(c.lanURLs) > 0 {
		h2c := pooledHTTPClient(true)
		for _, u := range c.lanURLs {
			c.lans = append(c.lans, &lanAddr{url: u, t: newTransport("lan", h2c, u, interceptors, connect.WithGRPC())})
		}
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
	lan := strings.Join(c.lanURLs, ",")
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

// once makes one attempt: on the least busy healthy LAN address, moving to
// the next healthy one when an address can't be reached (it then cools down
// for 30s), and to the base URL only when none could be. Moving on is not
// counted as a retry.
func once[Res any](ctx context.Context, c *Client, fn func(context.Context, *transport) (*connect.Response[Res], error)) (*connect.Response[Res], error) {
	tried := make([]bool, len(c.lans))
	for {
		i := c.pickLAN(tried)
		if i < 0 {
			break
		}
		tried[i] = true
		l := c.lans[i]
		l.inFlight.Add(1)
		res, err := fn(ctx, l.t)
		l.inFlight.Add(-1)
		if err == nil || !unreachable(err) || ctx.Err() != nil {
			return res, err
		}
		l.downUntil.Store(time.Now().Add(lanCooldown).UnixNano())
	}
	return fn(ctx, c.web)
}

// pickLAN is the index of the healthy, untried LAN address with the fewest
// calls in flight, starting the scan at a rotating offset so equally busy
// addresses take turns; -1 when there is none.
func (c *Client) pickLAN(tried []bool) int {
	n := len(c.lans)
	if n == 0 {
		return -1
	}
	now := time.Now().UnixNano()
	start := int(c.next.Add(1) % uint64(n))
	best, bestLoad := -1, int64(0)
	for k := range n {
		i := (start + k) % n
		l := c.lans[i]
		if tried[i] || !l.healthy(now) {
			continue
		}
		if load := l.inFlight.Load(); best < 0 || load < bestLoad {
			best, bestLoad = i, load
		}
	}
	return best
}

// UsingLAN reports whether calls currently go to the LAN first: true while
// at least one LAN address is healthy (false without one, or while every
// address is in its 30s cooldown after being unreachable).
func (c *Client) UsingLAN() bool {
	now := time.Now().UnixNano()
	for _, l := range c.lans {
		if l.healthy(now) {
			return true
		}
	}
	return false
}

// LANStatus is one LAN address's state, for health pages and logs.
type LANStatus struct {
	URL      string
	Healthy  bool  // false during the 30s after it was unreachable
	InFlight int64 // calls on it right now
}

// LANStatus reports each LAN address's health and load, in the order they
// were configured. Empty without a LAN URL.
func (c *Client) LANStatus() []LANStatus {
	now := time.Now().UnixNano()
	out := make([]LANStatus, len(c.lans))
	for i, l := range c.lans {
		out[i] = LANStatus{URL: l.url, Healthy: l.healthy(now), InFlight: l.inFlight.Load()}
	}
	return out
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
