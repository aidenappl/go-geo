# go-geo

Go client for Geo (geo.appleby.cloud): geocoding, autocomplete and IP lookup
from appleby.cloud's own geo-api, instead of calling HERE or Nominatim from
each service.

```sh
go get github.com/aidenappl/go-geo
```

Releases are tagged (`v0.1.0`; several LAN addresses arrive in the next tag):
`go get github.com/aidenappl/go-geo@latest`.

## Use

```go
import "github.com/aidenappl/go-geo"

// Reads TRAILBLAZE_GEO_API_KEY: the environment first, then Keyring.
client, err := geo.NewFromKeyring(ctx, "trailblaze",
	// optional: h2c gRPC on the LAN, one address or several
	// (GEO_LAN_URL="http://10.15.10.224:8098,http://10.15.10.224:8099")
	geo.WithLANURL(os.Getenv("GEO_LAN_URL")),
)

res, err := client.Forward(ctx, geo.ForwardRequest{Query: "Boulder, CO", Countries: []string{"US"}})
place, err := res.First() // errors.Is(err, geo.ErrNotFound) when nothing matched
fmt.Println(place.Label, place.Position.Lat, place.Position.Lng)
```

| Call | What it does |
|---|---|
| `Forward(ctx, ForwardRequest)` | Free text to places. |
| `Structured(ctx, StructuredRequest)` | An address in parts to places. |
| `Reverse(ctx, ReverseRequest)` | A position to the nearest places, at a `MatchLevel`. |
| `Autocomplete(ctx, AutocompleteRequest)` | Suggestions for a partial query. Pass one `SessionID` per search box. |
| `Batch(ctx, []BatchItem)` | Many lookups in one call, in request order. A failed item sets `BatchResult.Err`. |
| `IP(ctx, ip)` / `IPBatch(ctx, ips)` | City-level IP location. `Found` is false for unknown addresses. |
| `MintFrontendToken(ctx, FrontendTokenRequest)` | A 15-minute `geo_ft_` token for one signed-in user's browser. |

No match is not an error: `Results.Places` is empty. Every call takes a
context; without a deadline, `WithTimeout` (default 5s) bounds it, retries
included.

### Options

| Option | Default |
|---|---|
| `WithBaseURL(url)` | `https://geo-api.appleby.cloud` (Connect over HTTPS). |
| `WithLANURL(url)` | None. Adds a LAN address (or a comma-separated list); repeated calls add up. Calls go to the LAN first as gRPC over h2c, one pooled HTTP/2 connection per address. |
| `WithLANURLs(urls...)` | None. Adds several LAN addresses, e.g. geo-api's copies on `:8098` and `:8099`. |

With several LAN addresses, each call goes to the healthy one with the fewest calls in
flight (equals take turns). An address that can't be reached is skipped for 30s and the
same call moves to the next one; only when no LAN address answers does it fall back to
the base URL over HTTPS. `UsingLAN()` is true while any LAN address is healthy, and
`LANStatus()` lists each address's health and calls in flight for a health page.
| `WithTimeout(d)` | 5s per call, retries and fallback included. An earlier context deadline wins. |
| `WithAttempts(n)` | 3. |
| `WithMaxRetryWait(d)` | 1s: a `RATE_LIMITED` asking for longer is returned, not waited out. |
| `WithLanguage(lang)` | None (local names). |
| `WithHTTPClient(c)`, `WithProtocol(p)` | Pooled client; gRPC for `http://`, Connect for `https://`. |

### Keys

- A backend uses its app's **secret key** (`geo_sk_…`), sent only as
  `Authorization: Bearer`. geo-api refuses it from a browser.
- `NewFromKeyring(ctx, app)` reads `KeyName(app)`, which is
  `<APP>_GEO_API_KEY` (upper case, dashes to underscores), through
  [go-keyring](https://github.com/aidenappl/go-keyring): the environment
  first, then Keyring.
- The key never appears in errors or in the client's `String()`/`%#v`.
  The tests prove it, including against a server that echoes it back.
- Browsers get either the app's publishable key (`geo_pk_…`) or a frontend
  token minted by the backend:

  ```go
  tok, err := client.MintFrontendToken(ctx, geo.FrontendTokenRequest{
  	Subject:   hmacOf(userID), // opaque; never a raw user id or email
  	Endpoints: []geo.Endpoint{geo.EndpointAutocomplete, geo.EndpointReverse},
  })
  // return tok.Token to that user only; it goes in their X-Geo-Key header
  ```

### Errors

Every error matches one sentinel through `errors.Is`. Rejections from
geo-api's key checks also come as typed errors. These are based on the
`google.rpc.ErrorInfo` reason (domain `geo.appleby.cloud`), never on the
message.

| Sentinel | Typed error | Reasons | Retried? |
|---|---|---|---|
| `ErrRateLimited` | `*RateLimitError{Scope, RetryAfter}` | `RATE_LIMITED`, `IP_BLOCKED` | `RATE_LIMITED` only, when `RetryAfter` ≤ `WithMaxRetryWait` |
| `ErrQuotaExhausted` | `*QuotaError{Period, ResetsAt}` | `QUOTA_EXHAUSTED` | Never |
| `ErrUnauthenticated` | `*AuthError{Reason}` | `KEY_INVALID`, `KEY_EXPIRED` | No |
| `ErrPermissionDenied` | `*AuthError{Reason}` | `ORIGIN_NOT_ALLOWED`, `APP_ID_NOT_ALLOWED`, `NETWORK_NOT_ALLOWED`, `ENDPOINT_NOT_ALLOWED`, `SECRET_KEY_IN_BROWSER` | No |
| `ErrInvalid` | `*Error{Metadata["field"]}` | `INVALID_QUERY` | No |
| `ErrUnavailable` | `*Error` | Unreachable, `unavailable`, timed out (also `context.DeadlineExceeded`) | Yes |
| `ErrNotFound` | `*Error` | `Results.First()` with no results | No |
| `ErrFailed` | `*Error` | Anything else (`internal` and `aborted` are retried) | Some |

A canceled context is returned as is (`errors.Is(err, context.Canceled)`).

```go
var rl *geo.RateLimitError
switch {
case errors.As(err, &rl):
	retryLater(rl.RetryAfter)
case errors.Is(err, geo.ErrQuotaExhausted):
	degrade() // until QuotaError.ResetsAt
case errors.Is(err, geo.ErrUnavailable):
	fallback()
}
```

## Testing your code: `geotest`

`geotest` is an in-process fake geo-api that serves the real geo.v1
handlers:

```go
srv := geotest.NewServer(t)              // HTTP/1.1 + h2c; NewTLSServer for HTTPS
srv.AddPlace("boulder, co", geotest.Boulder)
srv.AddIP("192.0.2.10", geo.IPLocation{TimeZone: "America/Denver"})
client := geo.New(geotest.Key, geo.WithBaseURL(srv.URL))

srv.RateLimitNext(1, "key", 2*time.Second)  // geo-api's exact rejections
srv.QuotaNext("daily", tomorrow)
srv.FailNext(1, geotest.Reject(geo.ReasonEndpointNotAllowed, nil))
srv.FailNextCode(2, connect.CodeUnavailable)
srv.SetDelay(time.Second)                // for timeout tests
srv.Requests()                           // every call: method, protocol, headers, message
```

How the fake behaves:

- It only accepts `geotest.Key`.
- `Forward` matches added queries, ignoring case and spacing.
- `Reverse` answers the nearest added place.
- `Autocomplete` matches added queries and labels by prefix.
- `MintFrontendToken` answers fake `geo_ft_` tokens.

## Migrating from Trailblaze's `tools/go-trailblaze/geocode`

That package calls HERE directly with a HERE key. go-geo replaces it, and
the `localizer` code in core-service-v2 that builds HERE URLs on top of
`geocode.Get`.

| `geocode` (HERE) | go-geo |
|---|---|
| `geocode.InitHere(env.HereAPIKey)` at startup | `client := geo.MustNewFromKeyring("trailblaze")` (key `TRAILBLAZE_GEO_API_KEY`), kept in a package var or passed down |
| `geocode.ReverseGeocode(&geocode.ReverseGeocodeRequest{Latitude: lat, Longitude: lng})` | `res, err := client.Reverse(ctx, geo.ReverseRequest{Position: geo.LatLng{Lat: lat, Lng: lng}})` then `place, err := res.First()` |
| core-service-v2 `localizer` forward geocoding (`geocode.Get` on `geocode.search.hereapi.com/v1/geocode?q=…`) | `client.Forward(ctx, geo.ForwardRequest{Query: q, Countries: []string{"US"}})` |
| auth-service-v2 `util/geocode.util.go` (public Nominatim search/reverse) | `client.Forward` / `client.Reverse` |
| `geocode.Get`, `geocode.RedactError`, `HTTPClient`, `HERE_TIMEOUT` (10s) | Not needed: the key is a header, errors never carry it, and `WithTimeout` (5s) bounds each call. |
| `"no results found for coordinates"` error | `res.First()` returns an error matching `geo.ErrNotFound`. Check it with `errors.Is`, not the text. |
| `HERE API returned status: 429` | `*geo.RateLimitError` / `*geo.QuotaError`. |

Field mapping (`ReverseGeocodeResponse` to `geo.Place`):

| HERE | go-geo |
|---|---|
| `Title`, `Address.Label` | `Label` |
| `ID` | `ID` |
| `ResultType` (`locality`, `street`, `houseNumber`, …) | `MatchLevel` (`locality`, `street`, `address`, …) |
| `Position.Lat/Lng` | `Position.Lat/Lng` |
| `MapView{West, South, East, North}` | `BBox{Min: {South, West}, Max: {North, East}}`; nil for a point |
| `Address.City` | `Address.Locality` |
| `Address.State` / `Address.StateCode` | `Address.Region` / `Address.RegionCode` |
| `Address.CountryName` / `Address.CountryCode` | `Address.Country` / `Address.CountryCode`. go-geo uses ISO 3166-1 **alpha-2** ("US"), where HERE used alpha-3 ("USA"). |
| `Address.County`, `Street`, `HouseNumber` | Same names |
| `Address.PostalCode` | `Address.Postcode` |
| `Distance`, `Access`, `HouseNumberType` | No equivalent. Compute the distance from `Position` if you need it. |

Show `Place.Attribution` wherever the result is displayed (OpenStreetMap
data needs it).

Tests that stubbed HERE with an `httptest` server (by overriding
`hereRevGeocodeURL`) can use `geotest.NewServer` instead.

## Development

```sh
gofmt -s -l . ; go vet ./... ; go test -race ./...
```

See [AGENTS.md](AGENTS.md) for layout, conventions and how it is released.
