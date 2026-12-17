# go-geo

## 1. What this repo is

The Go client that app backends use to call Geo (geo.appleby.cloud). Geo is
appleby.cloud's self-hosted geocoding, autocomplete and IP-location service,
and it replaces direct HERE and Nominatim calls.

This repo owns the client side of the `geo.v1` contract:

- transport choice (LAN h2c gRPC with an HTTPS Connect fallback)
- auth with a secret key read from Keyring
- timeouts and retries
- the typed errors of the run #67 error contract
- frontend-token minting
- a test fake

It does not own the contract (`aidenappl/geo-proto`) or any server logic
(`aidenappl/geo-api`).

Plan: Nexus project **APL-727**. This client is **APL-736**.

## 2. Stack & dependencies

- Go 1.26 (`go 1.26.12` in `go.mod`). Library only, no `main`.
- `github.com/aidenappl/geo-proto`, pinned by **pseudo-version** (it has no tags yet).
  It provides the generated `geo.v1` messages and connect-go clients
  (`gen/go/geo/v1`, `geov1connect`).
- `connectrpc.com/connect` v1.21.1 and `google.golang.org/protobuf`.
- `google.golang.org/genproto/googleapis/rpc` for `errdetails.ErrorInfo`.
- `github.com/aidenappl/go-keyring` v1.2.0, for `NewFromKeyring`.
- Everything else is the standard library. Keep it that way: every backend imports this.

## 3. Project structure

```text
geo.go              Client, options, transport (LAN h2c gRPC first, HTTPS Connect
                    fallback with a 30s cooldown), auth interceptor, the call loop
                    (timeout, retries), String() without the key
errors.go           Reason* constants, sentinels, Error / RateLimitError / QuotaError /
                    AuthError, ErrorInfo parsing, key scrubbing
lookup.go           Forward, Structured, Reverse, Autocomplete, Batch, IP, IPBatch,
                    MintFrontendToken
types.go            Public types (Place, Address, Results, requests, IPLocation,
                    FrontendToken with a redacting String())
convert.go          go-geo types ↔ geo.v1 messages; enums as REST-spelled strings
keyring.go          KeyName, NewFromKeyring, MustNewFromKeyring, IsKeyMissing
geotest/server.go   Server: in-process geo.v1 fake (h2c or TLS), key check, recorded
                    calls, FailNext / RateLimitNext / QuotaNext / SetDelay, Reject
geotest/convert.go  Boulder / Denver fixtures, PlaceToProto, IPLocationToProto
geo_test.go         Tests (package geo_test), against geotest.Server
```

## 4. Running, building & testing

```sh
dev check            # gofmt -w -s . && go vet ./... && go test ./...
go test -race ./...  # what review expects
```

- Tests need no Docker, no network and no secrets. They run against `geotest.Server`
  in process, on both transports, plus a closed loopback port for the LAN fallback.
- CI (`.github/workflows/ci.yml`) runs `gofmt -s -l`, `go mod tidy -diff`, `go vet` and
  `go test -race` on `ubuntu-latest`, for every PR into `main` and every push to `main`.
- CI stays GitHub-hosted because the repo is public: fork PRs must never reach the
  self-hosted runners.
- There is no publish or deploy workflow. A release is a tag, and tags are Aiden's call.

## 5. How code is written here

### Transport

- LAN URLs (`WithLANURL`, comma-separated or repeated, and `WithLANURLs`;
  `http://host:port`) are tried first, as gRPC over h2c, sharing one pooled h2c HTTP
  client (one HTTP/2 connection per address). Production has two: geo-api's copies on
  `:8098` and `:8099` (APL-730, APL-751).
- Each attempt picks the healthy LAN address with the fewest calls in flight
  (`pickLAN`; the scan starts at a rotating offset so equals take turns). Health is per
  address (`lanAddr.downUntil`).
- `unreachable()` means nothing answered: a dial failure, a reset, or `unavailable`
  without response headers. Only then is that address skipped for 30s and the same
  attempt moves to the next healthy LAN address; the base URL is used only when none
  answered. Moving on is not a retry.
- An answer from the LAN, error or not, is never re-sent over HTTPS.
- The base URL defaults to `https://geo-api.appleby.cloud` (Connect).

### Timeouts

- Every call gets `WithTimeout` (default 5s) unless the context already has a deadline.
- The timeout covers retries and the fallback.

### Retries

- Retried: `unavailable`, `aborted`, `internal`, unreachable, and `RATE_LIMITED` when its
  wait is ≤ `WithMaxRetryWait`.
- Never retried: `QUOTA_EXHAUSTED` (by contract), `IP_BLOCKED`, auth, invalid or
  not-found.
- Backoff is 200ms, then 400ms, …; a rate-limit wait replaces it.
- All geo.v1 lookups are idempotent.

### Errors (run #67 wire contract)

- Rejections carry a `google.rpc.ErrorInfo` with domain `geo.appleby.cloud`.
- Map on its `reason`, never on the message.
- `wrapErr` turns every failure into one of the sentinels and the typed errors.
- When you add a reason, add it to `Reason*`, `geotest.Reject`, `TestErrorContract` and
  the README table.

### Key hygiene

- The key goes only into the `Authorization: Bearer` header.
- `String()`/`GoString()` show `geo_sk_[redacted]`, and `scrub` removes the key from
  every error message and metadata value.
- `FrontendToken` redacts itself the same way.
- `TestKeyNeverLeaks` must keep passing.
- Build realistic-looking key fixtures at runtime (GitGuardian scans PRs).

### Public types

- Public types are plain Go: no proto types in the API.
- Enums are REST-spelled strings (`"locality"`), so values newer than this client
  survive as `unknown_<n>`.

## 6. Domain & architecture

### Key types

- `geo_sk_`: a secret key for backends. Bearer only, and refused with a browser
  `Origin` (`SECRET_KEY_IN_BROWSER`).
- `geo_pk_`: a publishable key, sent in the `X-Geo-Key` header.
- `geo_ft_`: a 15-minute frontend token, which backends mint with
  `MintFrontendToken` for one user.
- Mobile apps also send `X-Geo-App-Id`. That is geo-js's concern, not this client's.

### Keyring

- `NewFromKeyring(ctx, app)` reads `<APP>_GEO_API_KEY` through go-keyring: the
  environment first, then Keyring.
- It refuses a value that isn't `geo_sk_…`, naming the variable but never the value.

### Privacy

- The client never logs.
- Callers must not log queries or IPs raw. geo-api's Monitor events hash queries and
  truncate IPs (/24, /48).
- `FrontendTokenRequest.Subject` must be an opaque hash.

### Not wrapped yet

- `GeocodeService.StreamBatch` and `IpService.LookupMe` (a backend has no "me").
- The admin services (Keys CRUD, Apps, Orgs, Usage, …), which belong to geo-web and
  geo-mcp.

## 7. Ecosystem & related repos

- `aidenappl/geo-proto`: the `geo.v1` contract and generated clients.
- `aidenappl/geo-api`: the server (Connect at `geo-api.appleby.cloud`, h2c gRPC on the
  LAN).
- `aidenappl/geo-js`: the browser and React Native SDK, with the same error contract.
- First callers: Trailblaze (`TeamTrailblaze/trailblaze`). The README has the migration
  guide from `tools/go-trailblaze/geocode` (HERE) and the Nominatim helpers.
- `aidenappl/go-sns` is the template this repo mirrors (layout, options, fake, CI).

## 8. Operations

A library: nothing deploys when it merges, and callers pick up a change by bumping
their pin.

### Deploy

What a caller needs before using go-geo in production. All of it is outside this repo
and is Aiden's or the orchestrator's call:

1. **geo-api live**, at `geo-api.appleby.cloud` (and on the LAN for h2c).
2. **An app and a secret key** for the caller in Geo. The `geo_sk_` value is stored in
   Keyring as `<APP>_GEO_API_KEY` (e.g. `TRAILBLAZE_GEO_API_KEY`) and granted to the
   service's Keyring token.
3. **Optionally, the LAN URLs** in the service's env (e.g.
   `GEO_LAN_URL=http://10.15.10.224:8098,http://10.15.10.224:8099`), passed to
   `WithLANURL`.
4. **A tag here** (`v0.1.0` exists; the `Version` constant names the next one) so callers
   pin a version instead of a pseudo-version. Tagging is Aiden's call.

## 9. Rules & guardrails

- Never log, print or put in an error the key, a frontend token, a raw query or an IP.
- Never auto-retry `QUOTA_EXHAUSTED`. Never match errors on message text.
- Never remove an exported name or field without noting it in the README.
- No deploy, publish or tag workflows. CI checks only.

### Nexus

Work for this repo lives in Nexus namespace `appleby`, tag `repo:go-geo`. Check it
before starting, and record pain points and follow-ups there.

## 10. Verification

```sh
gofmt -s -l .         # prints nothing
go mod tidy -diff
go vet ./...
go test -race ./...
```

## 11. Keeping this file updated

Any change to structure, dependencies, the transport, the exported API, the error
contract or the supported RPC set updates this file and the README in the same change.
