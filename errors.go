package geo

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
)

// ErrorDomain is the google.rpc.ErrorInfo domain on geo-api's rejections.
const ErrorDomain = "geo.appleby.cloud"

// Reasons geo-api puts in a rejection's google.rpc.ErrorInfo. Match on these
// (or the sentinels below), never on an error's message.
const (
	ReasonRateLimited        = "RATE_LIMITED"          // resource_exhausted; scope key or ip
	ReasonQuotaExhausted     = "QUOTA_EXHAUSTED"       // resource_exhausted; a hard daily or monthly cap
	ReasonIPBlocked          = "IP_BLOCKED"            // resource_exhausted
	ReasonKeyInvalid         = "KEY_INVALID"           // unauthenticated
	ReasonKeyExpired         = "KEY_EXPIRED"           // unauthenticated
	ReasonOriginNotAllowed   = "ORIGIN_NOT_ALLOWED"    // permission_denied
	ReasonAppIDNotAllowed    = "APP_ID_NOT_ALLOWED"    // permission_denied
	ReasonNetworkNotAllowed  = "NETWORK_NOT_ALLOWED"   // permission_denied
	ReasonEndpointNotAllowed = "ENDPOINT_NOT_ALLOWED"  // permission_denied
	ReasonSecretKeyInBrowser = "SECRET_KEY_IN_BROWSER" // permission_denied
	ReasonInvalidQuery       = "INVALID_QUERY"         // invalid_argument; metadata field
)

// Sentinels for errors.Is. Every error a Client returns (other than the
// caller's own context errors) matches exactly one of them.
var (
	// ErrNotFound: nothing matched (Results.First on no results), or geo-api
	// answered NotFound.
	ErrNotFound = errors.New("geo: not found")
	// ErrRateLimited: RATE_LIMITED or IP_BLOCKED (*RateLimitError). Wait
	// RetryAfter and try again.
	ErrRateLimited = errors.New("geo: rate limited")
	// ErrQuotaExhausted: the key's hard daily or monthly cap (*QuotaError).
	// Retrying before ResetsAt is pointless.
	ErrQuotaExhausted = errors.New("geo: quota exhausted")
	// ErrUnavailable: geo-api could not be reached or could not answer in
	// time, after retries and the LAN→HTTPS fallback.
	ErrUnavailable = errors.New("geo: unavailable")
	// ErrUnauthenticated: the key is missing, wrong or expired (*AuthError).
	ErrUnauthenticated = errors.New("geo: unauthenticated")
	// ErrPermissionDenied: the key may not do this (*AuthError), e.g.
	// ENDPOINT_NOT_ALLOWED.
	ErrPermissionDenied = errors.New("geo: permission denied")
	// ErrInvalid: the request was refused as malformed (INVALID_QUERY).
	ErrInvalid = errors.New("geo: invalid request")
	// ErrFailed: any other server error.
	ErrFailed = errors.New("geo: request failed")
)

// Error is an error answer from geo-api, or a failure to reach it. Its text
// never contains the key.
type Error struct {
	// Code is the Connect code, e.g. "resource_exhausted" or "unavailable".
	Code string
	// Reason is the ErrorInfo reason (Reason* constants); empty when geo-api
	// sent none.
	Reason string
	// Message is geo-api's message, for people. Don't match on it.
	Message string
	// Metadata is the ErrorInfo metadata, e.g. {"field": "query"} for
	// INVALID_QUERY.
	Metadata map[string]string

	// cause is context.DeadlineExceeded when the call ran out of time, so
	// errors.Is(err, context.DeadlineExceeded) holds too.
	cause error
}

// Unwrap returns context.DeadlineExceeded for a call that timed out.
func (e *Error) Unwrap() error { return e.cause }

func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString("geo: ")
	b.WriteString(e.Code)
	if e.Reason != "" {
		b.WriteString(" (" + e.Reason + ")")
	}
	if e.Message != "" {
		b.WriteString(": " + e.Message)
	}
	return b.String()
}

// Is matches the sentinel for the error's code and reason.
func (e *Error) Is(target error) bool { return target == e.sentinel() }

func (e *Error) sentinel() error {
	switch e.Code {
	case connect.CodeNotFound.String():
		return ErrNotFound
	case connect.CodeResourceExhausted.String():
		if e.Reason == ReasonQuotaExhausted {
			return ErrQuotaExhausted
		}
		return ErrRateLimited
	case connect.CodeUnavailable.String(), connect.CodeDeadlineExceeded.String():
		return ErrUnavailable
	case connect.CodeUnauthenticated.String():
		return ErrUnauthenticated
	case connect.CodePermissionDenied.String():
		return ErrPermissionDenied
	case connect.CodeInvalidArgument.String(), connect.CodeOutOfRange.String():
		return ErrInvalid
	}
	return ErrFailed
}

// RateLimitError is RATE_LIMITED or IP_BLOCKED. errors.Is(err,
// ErrRateLimited) matches it.
type RateLimitError struct {
	Err *Error
	// Scope is what was limited: "key" or "ip" (RATE_LIMITED only).
	Scope string
	// RetryAfter is how long geo-api asked to wait.
	RetryAfter time.Duration
}

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("%s (retry after %s)", e.Err.Error(), e.RetryAfter)
}
func (e *RateLimitError) Unwrap() error { return e.Err }

// QuotaError is QUOTA_EXHAUSTED: a hard cap. The client never retries it.
// errors.Is(err, ErrQuotaExhausted) matches it.
type QuotaError struct {
	Err *Error
	// Period is "daily" or "monthly".
	Period string
	// ResetsAt is when the cap's period ends; zero if geo-api didn't say.
	ResetsAt time.Time
}

func (e *QuotaError) Error() string {
	if e.ResetsAt.IsZero() {
		return e.Err.Error()
	}
	return fmt.Sprintf("%s (resets %s)", e.Err.Error(), e.ResetsAt.Format(time.RFC3339))
}
func (e *QuotaError) Unwrap() error { return e.Err }

// AuthError is an unauthenticated or permission_denied answer: a bad, expired
// or misused key. Reason says which (Reason* constants).
type AuthError struct {
	Err    *Error
	Reason string
}

func (e *AuthError) Error() string { return e.Err.Error() }
func (e *AuthError) Unwrap() error { return e.Err }

// info is the parsed ErrorInfo of a Connect error.
type info struct {
	reason   string
	metadata map[string]string
}

// errorInfo returns the geo.appleby.cloud ErrorInfo on err, or nil.
func errorInfo(err error) *info {
	var ce *connect.Error
	if !errors.As(err, &ce) {
		return nil
	}
	for _, d := range ce.Details() {
		v, derr := d.Value()
		if derr != nil {
			continue
		}
		ei, ok := v.(*errdetails.ErrorInfo)
		if !ok || ei.GetDomain() != ErrorDomain {
			continue
		}
		return &info{reason: ei.GetReason(), metadata: ei.GetMetadata()}
	}
	return nil
}

// rateLimitWait is how long a RATE_LIMITED or IP_BLOCKED answer asks to wait:
// metadata retry_after_ms, else the Retry-After header. 0 if neither.
func rateLimitWait(err error) time.Duration {
	if connect.CodeOf(err) != connect.CodeResourceExhausted {
		return 0
	}
	if in := errorInfo(err); in != nil {
		if ms, perr := strconv.ParseInt(in.metadata["retry_after_ms"], 10, 64); perr == nil && ms > 0 {
			return time.Duration(ms) * time.Millisecond
		}
	}
	var ce *connect.Error
	if errors.As(err, &ce) {
		if s, perr := strconv.Atoi(ce.Meta().Get("Retry-After")); perr == nil && s > 0 {
			return time.Duration(s) * time.Second
		}
	}
	return 0
}

// wrapErr turns whatever a call returned into the package's typed errors.
// Context errors from the caller pass through unchanged. The key is scrubbed
// from every message, whatever produced it.
func (c *Client) wrapErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	e := &Error{Code: connect.CodeUnknown.String()}
	var ce *connect.Error
	if errors.As(err, &ce) {
		e.Code = ce.Code().String()
		e.Message = ce.Message()
	} else {
		e.Message = err.Error()
	}
	if unreachable(err) || errors.Is(err, context.DeadlineExceeded) {
		// Transport failures carry dial errors and URLs, not useful upstream.
		e.Code = connect.CodeUnavailable.String()
		if errors.Is(err, context.DeadlineExceeded) {
			e.Code = connect.CodeDeadlineExceeded.String()
			e.cause = context.DeadlineExceeded
		}
	}
	if in := errorInfo(err); in != nil {
		e.Reason = in.reason
		e.Metadata = in.metadata
	}
	e.Message = c.scrub(e.Message)
	for k, v := range e.Metadata {
		e.Metadata[k] = c.scrub(v)
	}

	switch e.Reason {
	case ReasonRateLimited, ReasonIPBlocked:
		return &RateLimitError{Err: e, Scope: e.Metadata["scope"], RetryAfter: rateLimitWait(err)}
	case ReasonQuotaExhausted:
		q := &QuotaError{Err: e, Period: e.Metadata["period"]}
		if t, perr := time.Parse(time.RFC3339, e.Metadata["resets_at"]); perr == nil {
			q.ResetsAt = t
		}
		return q
	}
	if e.Code == connect.CodeUnauthenticated.String() || e.Code == connect.CodePermissionDenied.String() {
		return &AuthError{Err: e, Reason: e.Reason}
	}
	if e.Code == connect.CodeResourceExhausted.String() {
		// No ErrorInfo: still a rate limit, with whatever Retry-After said.
		return &RateLimitError{Err: e, RetryAfter: rateLimitWait(err)}
	}
	return e
}

// scrub removes the key from s, in case anything (a proxy, a buggy server)
// echoed it.
func (c *Client) scrub(s string) string {
	if c.key == "" || len(c.key) < 8 {
		return s
	}
	return strings.ReplaceAll(s, c.key, redactKey(c.key))
}
