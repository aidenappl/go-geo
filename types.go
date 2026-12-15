package geo

import (
	"fmt"
	"time"
)

// LatLng is a WGS 84 position in decimal degrees.
type LatLng struct {
	Lat float64
	Lng float64
}

// BoundingBox is the area a result covers.
type BoundingBox struct {
	Min LatLng // south-west
	Max LatLng // north-east
}

// Address is a result's address in parts. Any part may be empty.
type Address struct {
	HouseNumber string
	Street      string
	Locality    string // city, town or village
	County      string
	Region      string // state or province, e.g. "Colorado"
	RegionCode  string // ISO 3166-2 subdivision without the country, e.g. "CO"
	Postcode    string
	Country     string
	CountryCode string // ISO 3166-1 alpha-2, upper case
}

// MatchLevel is how precise a result is, in geo-api's REST spelling.
type MatchLevel string

const (
	MatchCountry  MatchLevel = "country"
	MatchRegion   MatchLevel = "region"
	MatchCounty   MatchLevel = "county"
	MatchLocality MatchLevel = "locality"
	MatchPostcode MatchLevel = "postcode"
	MatchDistrict MatchLevel = "district"
	MatchStreet   MatchLevel = "street"
	MatchAddress  MatchLevel = "address"
	MatchPOI      MatchLevel = "poi"
)

// Source is the data a result came from: "photon", "places", "override",
// "geolite2". New values may appear; handle ones you don't know.
type Source string

// ServedFrom is where geo-api found an answer: "l1", "l2", "override",
// "engine", "miss" or "error".
type ServedFrom string

// Endpoint names a lookup, as keys and frontend tokens restrict them:
// "forward", "structured", "reverse", "autocomplete", "batch", "ip_lookup",
// "ip_me", "ip_batch".
type Endpoint string

const (
	EndpointForward      Endpoint = "forward"
	EndpointStructured   Endpoint = "structured"
	EndpointReverse      Endpoint = "reverse"
	EndpointAutocomplete Endpoint = "autocomplete"
	EndpointBatch        Endpoint = "batch"
	EndpointIPLookup     Endpoint = "ip_lookup"
	EndpointIPMe         Endpoint = "ip_me"
	EndpointIPBatch      Endpoint = "ip_batch"
)

// Place is one result, the same shape whichever engine or cache answered.
type Place struct {
	// ID is the place's id within its source (stable within one
	// DataVersion).
	ID       string
	Label    string // a display line
	Address  Address
	Position LatLng
	// BBox is nil for a point.
	BBox       *BoundingBox
	MatchLevel MatchLevel
	Confidence float64 // 0-1
	Source     Source
	// DataVersion changes when the data is swapped.
	DataVersion string
	// Attribution is the licence notice to show with the result.
	Attribution string
}

// LookupInfo describes how a lookup was answered.
type LookupInfo struct {
	ServedFrom ServedFrom
	Took       time.Duration // server time
	// Classification is set when an override classified the query instead
	// of placing it (e.g. "remote"); there are no results then.
	Classification string
}

// Results is a lookup's answer, best (or nearest) first.
type Results struct {
	Places []Place
	Info   LookupInfo
}

// First returns the best result, or an error matching ErrNotFound when
// nothing matched (including a classified query).
func (r *Results) First() (Place, error) {
	if r == nil || len(r.Places) == 0 {
		return Place{}, &Error{Code: "not_found", Message: "no results"}
	}
	return r.Places[0], nil
}

// ForwardRequest geocodes free text.
type ForwardRequest struct {
	Query string
	// Countries (ISO 3166-1 alpha-2) narrows the app's country filter.
	Countries []string
	// Bias prefers results near a position.
	Bias *LatLng
	// Limit caps the results; 0 means the key's default.
	Limit int
	// Language for labels (BCP 47); empty uses WithLanguage, then local names.
	Language string
}

// StructuredAddress is an address in parts; give what you have.
type StructuredAddress struct {
	HouseNumber string
	Street      string
	Locality    string
	County      string
	Region      string // a name or a code
	Postcode    string
	Country     string // a name or an ISO 3166-1 alpha-2 code
}

// StructuredRequest geocodes an address given in parts.
type StructuredRequest struct {
	Address   StructuredAddress
	Countries []string
	Limit     int
	Language  string
}

// ReverseRequest finds what is at a position.
type ReverseRequest struct {
	Position LatLng
	// Level is the precision wanted: MatchLocality answers the town,
	// MatchAddress the nearest address. Empty means the finest available.
	Level    MatchLevel
	Limit    int // 0 means 1
	Language string
}

// AutocompleteRequest suggests places for a partial query.
type AutocompleteRequest struct {
	Query string
	// SessionID is one id per search-box session (e.g. a UUID), so usage
	// counts searches, not keystrokes.
	SessionID string
	Bias      *LatLng
	Countries []string
	Limit     int
	Language  string
}

// BatchItem is one lookup in a batch: set exactly one of Forward, Structured
// or Reverse.
type BatchItem struct {
	// ID is yours, echoed in the item's result.
	ID         string
	Forward    *ForwardRequest
	Structured *StructuredRequest
	Reverse    *ReverseRequest
}

// BatchResult is one item's answer: Results, or Err when that item failed
// (the rest of the batch still ran). Err is a *Error (or *RateLimitError,
// *QuotaError) matching the package's sentinels.
type BatchResult struct {
	Index   int
	ID      string
	Results *Results
	Err     error
}

// IPLocation is roughly where an IP address is: a city at best.
type IPLocation struct {
	IP string
	// Found is false when the data has no location for the address (private,
	// reserved or unknown); only IP, Network and ASN may be set then.
	Found            bool
	Address          Address
	Position         LatLng
	AccuracyRadiusKm int
	TimeZone         string // IANA, e.g. "America/Denver"
	Network          string // CIDR
	ASN              *ASN
	Source           Source
	DataVersion      string
	Attribution      string
}

// ASN is the autonomous system an address is routed by.
type ASN struct {
	Number       int64
	Organization string
}

// FrontendTokenRequest mints a geo_ft_ token for one signed-in user.
type FrontendTokenRequest struct {
	// Subject is an opaque per-user id. Hash it first (e.g. HMAC-SHA256 of
	// your user id): Geo stores it as given and it must not identify anyone.
	Subject string
	// TTL is at most 15 minutes; 0 means 15 minutes.
	TTL time.Duration
	// Origin binds the token to one browser origin; empty means the app's
	// frontend origins.
	Origin string
	// Endpoints narrows what the token may call; empty means the app's
	// frontend endpoints.
	Endpoints []Endpoint
}

// FrontendToken is a short-lived geo_ft_ token for a browser's X-Geo-Key
// header. Hand Token to that user's client only; never log it.
type FrontendToken struct {
	Token     string
	ExpiresAt time.Time
}

// String hides the token.
func (t FrontendToken) String() string {
	return fmt.Sprintf("geo.FrontendToken{token: %s, expires: %s}", redactKey(t.Token), t.ExpiresAt.Format(time.RFC3339))
}

// GoString is String, for %#v.
func (t FrontendToken) GoString() string { return t.String() }
