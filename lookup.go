package geo

import (
	"context"
	"fmt"
	"time"

	"connectrpc.com/connect"
	geov1 "github.com/aidenappl/geo-proto/gen/go/geo/v1"
)

// Forward geocodes free text, e.g. "1600 Pennsylvania Ave, Washington DC".
// No match is not an error: Results.Places is empty (Results.First returns
// ErrNotFound).
func (c *Client) Forward(ctx context.Context, r ForwardRequest) (*Results, error) {
	req := c.forwardToProto(r)
	res, err := call(ctx, c, func(ctx context.Context, t *transport) (*connect.Response[geov1.ForwardResponse], error) {
		return t.geocode.Forward(ctx, connect.NewRequest(req))
	})
	if err != nil {
		return nil, err
	}
	return resultsFromProto(res.GetResults(), res.GetInfo()), nil
}

// Structured geocodes an address given in parts.
func (c *Client) Structured(ctx context.Context, r StructuredRequest) (*Results, error) {
	req := c.structuredToProto(r)
	res, err := call(ctx, c, func(ctx context.Context, t *transport) (*connect.Response[geov1.StructuredResponse], error) {
		return t.geocode.Structured(ctx, connect.NewRequest(req))
	})
	if err != nil {
		return nil, err
	}
	return resultsFromProto(res.GetResults(), res.GetInfo()), nil
}

// Reverse finds what is at a position, nearest first.
func (c *Client) Reverse(ctx context.Context, r ReverseRequest) (*Results, error) {
	req, err := c.reverseToProto(r)
	if err != nil {
		return nil, err
	}
	res, err := call(ctx, c, func(ctx context.Context, t *transport) (*connect.Response[geov1.ReverseResponse], error) {
		return t.geocode.Reverse(ctx, connect.NewRequest(req))
	})
	if err != nil {
		return nil, err
	}
	return resultsFromProto(res.GetResults(), res.GetInfo()), nil
}

// Autocomplete suggests places for a partial query. A query shorter than the
// key's minimum answers no results without a lookup.
func (c *Client) Autocomplete(ctx context.Context, r AutocompleteRequest) (*Results, error) {
	req := c.autocompleteToProto(r)
	res, err := call(ctx, c, func(ctx context.Context, t *transport) (*connect.Response[geov1.AutocompleteResponse], error) {
		return t.geocode.Autocomplete(ctx, connect.NewRequest(req))
	})
	if err != nil {
		return nil, err
	}
	return resultsFromProto(res.GetResults(), res.GetInfo()), nil
}

// Batch runs many lookups in one call and answers in request order. A failed
// item has BatchResult.Err set; the rest still run. The error return is for
// the call as a whole (auth, quota, geo-api unreachable).
func (c *Client) Batch(ctx context.Context, items []BatchItem) ([]BatchResult, error) {
	req := &geov1.BatchRequest{Items: make([]*geov1.BatchItem, 0, len(items))}
	for i, it := range items {
		pi := &geov1.BatchItem{Id: it.ID}
		set := 0
		if it.Forward != nil {
			pi.Request = &geov1.BatchItem_Forward{Forward: c.forwardToProto(*it.Forward)}
			set++
		}
		if it.Structured != nil {
			pi.Request = &geov1.BatchItem_Structured{Structured: c.structuredToProto(*it.Structured)}
			set++
		}
		if it.Reverse != nil {
			rr, err := c.reverseToProto(*it.Reverse)
			if err != nil {
				return nil, err
			}
			pi.Request = &geov1.BatchItem_Reverse{Reverse: rr}
			set++
		}
		if set != 1 {
			return nil, &Error{Code: "invalid_argument", Reason: ReasonInvalidQuery,
				Message:  fmt.Sprintf("batch item %d: set exactly one of Forward, Structured or Reverse", i),
				Metadata: map[string]string{"field": fmt.Sprintf("items[%d]", i)}}
		}
		req.Items = append(req.Items, pi)
	}
	res, err := call(ctx, c, func(ctx context.Context, t *transport) (*connect.Response[geov1.BatchResponse], error) {
		return t.geocode.Batch(ctx, connect.NewRequest(req))
	})
	if err != nil {
		return nil, err
	}
	out := make([]BatchResult, 0, len(res.GetResults()))
	for _, r := range res.GetResults() {
		br := BatchResult{Index: int(r.GetIndex()), ID: r.GetId()}
		switch v := r.GetResult().(type) {
		case *geov1.BatchItemResult_Forward:
			br.Results = resultsFromProto(v.Forward.GetResults(), v.Forward.GetInfo())
		case *geov1.BatchItemResult_Structured:
			br.Results = resultsFromProto(v.Structured.GetResults(), v.Structured.GetInfo())
		case *geov1.BatchItemResult_Reverse:
			br.Results = resultsFromProto(v.Reverse.GetResults(), v.Reverse.GetInfo())
		case *geov1.BatchItemResult_Error:
			br.Err = &Error{Code: v.Error.GetCode(), Message: c.scrub(v.Error.GetMessage())}
		default:
			br.Err = &Error{Code: "unknown", Message: "batch item has no result"}
		}
		out = append(out, br)
	}
	return out, nil
}

// IP locates one IPv4 or IPv6 address. An address the data doesn't place
// is not an error: IPLocation.Found is false.
func (c *Client) IP(ctx context.Context, ip string) (*IPLocation, error) {
	req := &geov1.LookupRequest{Ip: ip, Language: c.language}
	res, err := call(ctx, c, func(ctx context.Context, t *transport) (*connect.Response[geov1.LookupResponse], error) {
		return t.ip.Lookup(ctx, connect.NewRequest(req))
	})
	if err != nil {
		return nil, err
	}
	loc := ipLocationFromProto(res.GetLocation())
	return &loc, nil
}

// IPBatch locates many addresses, answered in request order.
func (c *Client) IPBatch(ctx context.Context, ips []string) ([]IPLocation, error) {
	req := &geov1.IpServiceBatchRequest{Ips: ips, Language: c.language}
	res, err := call(ctx, c, func(ctx context.Context, t *transport) (*connect.Response[geov1.IpServiceBatchResponse], error) {
		return t.ip.Batch(ctx, connect.NewRequest(req))
	})
	if err != nil {
		return nil, err
	}
	out := make([]IPLocation, 0, len(res.GetLocations()))
	for _, l := range res.GetLocations() {
		out = append(out, ipLocationFromProto(l))
	}
	return out, nil
}

// MintFrontendToken mints a short-lived geo_ft_ token for one signed-in user
// of the app, for the browser's X-Geo-Key header (instead of shipping a
// geo_pk_ key). Only a backend with the app's geo_sk_ key can call it.
func (c *Client) MintFrontendToken(ctx context.Context, r FrontendTokenRequest) (*FrontendToken, error) {
	req := &geov1.MintFrontendTokenRequest{Subject: r.Subject, TtlSeconds: int32(r.TTL / time.Second)}
	if r.Origin != "" {
		req.Origin = &r.Origin
	}
	if len(r.Endpoints) > 0 {
		req.AllowedEndpoints = &geov1.Endpoints{}
		for _, e := range r.Endpoints {
			v, err := enumValue(geov1.Endpoint_value, "ENDPOINT_", string(e))
			if err != nil {
				return nil, err
			}
			req.AllowedEndpoints.Values = append(req.AllowedEndpoints.Values, geov1.Endpoint(v))
		}
	}
	res, err := call(ctx, c, func(ctx context.Context, t *transport) (*connect.Response[geov1.MintFrontendTokenResponse], error) {
		return t.keys.MintFrontendToken(ctx, connect.NewRequest(req))
	})
	if err != nil {
		return nil, err
	}
	tok := &FrontendToken{Token: res.GetFrontendToken()}
	if res.GetExpiresAt() != nil {
		tok.ExpiresAt = res.GetExpiresAt().AsTime()
	}
	return tok, nil
}
