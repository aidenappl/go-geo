package geo

import (
	"fmt"
	"strings"
	"time"

	geov1 "github.com/aidenappl/geo-proto/gen/go/geo/v1"
	"google.golang.org/protobuf/types/known/durationpb"
)

// Enums travel as proto enums and surface as REST-spelled strings: the value
// name without its prefix, lower case (MATCH_LEVEL_LOCALITY is "locality").

func enumString(names map[int32]string, prefix string, v int32) string {
	if v == 0 {
		return ""
	}
	if n, ok := names[v]; ok {
		return strings.ToLower(strings.TrimPrefix(n, prefix))
	}
	// A value newer than this client: keep it visible rather than empty.
	return fmt.Sprintf("unknown_%d", v)
}

func enumValue(values map[string]int32, prefix, s string) (int32, error) {
	if s == "" {
		return 0, nil
	}
	v, ok := values[prefix+strings.ToUpper(s)]
	if !ok {
		return 0, &Error{Code: "invalid_argument", Reason: ReasonInvalidQuery, Message: fmt.Sprintf("unknown %s%q", strings.ToLower(prefix), s)}
	}
	return v, nil
}

func latLngToProto(p *LatLng) *geov1.LatLng {
	if p == nil {
		return nil
	}
	return &geov1.LatLng{Lat: p.Lat, Lng: p.Lng}
}

func latLngFromProto(p *geov1.LatLng) LatLng {
	return LatLng{Lat: p.GetLat(), Lng: p.GetLng()}
}

func addressFromProto(a *geov1.AddressComponents) Address {
	return Address{
		HouseNumber: a.GetHouseNumber(),
		Street:      a.GetStreet(),
		Locality:    a.GetLocality(),
		County:      a.GetCounty(),
		Region:      a.GetRegion(),
		RegionCode:  a.GetRegionCode(),
		Postcode:    a.GetPostcode(),
		Country:     a.GetCountry(),
		CountryCode: a.GetCountryCode(),
	}
}

func placeFromProto(p *geov1.Place) Place {
	out := Place{
		ID:          p.GetId(),
		Label:       p.GetLabel(),
		Address:     addressFromProto(p.GetComponents()),
		Position:    latLngFromProto(p.GetPosition()),
		MatchLevel:  MatchLevel(enumString(geov1.MatchLevel_name, "MATCH_LEVEL_", int32(p.GetMatchLevel()))),
		Confidence:  p.GetConfidence(),
		Source:      Source(enumString(geov1.Source_name, "SOURCE_", int32(p.GetSource()))),
		DataVersion: p.GetDataVersion(),
		Attribution: p.GetAttribution(),
	}
	if b := p.GetBbox(); b != nil {
		out.BBox = &BoundingBox{Min: latLngFromProto(b.GetMin()), Max: latLngFromProto(b.GetMax())}
	}
	return out
}

func lookupInfoFromProto(i *geov1.LookupInfo) LookupInfo {
	return LookupInfo{
		ServedFrom:     ServedFrom(enumString(geov1.ServedFrom_name, "SERVED_FROM_", int32(i.GetServedFrom()))),
		Took:           durationFromProto(i.GetTook()),
		Classification: i.GetClassification(),
	}
}

func durationFromProto(d *durationpb.Duration) time.Duration {
	if d == nil {
		return 0
	}
	return d.AsDuration()
}

func resultsFromProto(places []*geov1.Place, info *geov1.LookupInfo) *Results {
	r := &Results{Places: make([]Place, 0, len(places)), Info: lookupInfoFromProto(info)}
	for _, p := range places {
		r.Places = append(r.Places, placeFromProto(p))
	}
	return r
}

func (c *Client) lang(l string) string {
	if l != "" {
		return l
	}
	return c.language
}

func (c *Client) forwardToProto(r ForwardRequest) *geov1.ForwardRequest {
	return &geov1.ForwardRequest{
		Query:     r.Query,
		Countries: r.Countries,
		Bias:      latLngToProto(r.Bias),
		Limit:     int32(r.Limit),
		Language:  c.lang(r.Language),
	}
}

func (c *Client) structuredToProto(r StructuredRequest) *geov1.StructuredRequest {
	a := r.Address
	return &geov1.StructuredRequest{
		Address: &geov1.StructuredAddress{
			HouseNumber: a.HouseNumber,
			Street:      a.Street,
			Locality:    a.Locality,
			County:      a.County,
			Region:      a.Region,
			Postcode:    a.Postcode,
			Country:     a.Country,
		},
		Countries: r.Countries,
		Limit:     int32(r.Limit),
		Language:  c.lang(r.Language),
	}
}

func (c *Client) reverseToProto(r ReverseRequest) (*geov1.ReverseRequest, error) {
	level, err := enumValue(geov1.MatchLevel_value, "MATCH_LEVEL_", string(r.Level))
	if err != nil {
		return nil, err
	}
	return &geov1.ReverseRequest{
		Position: latLngToProto(&r.Position),
		Level:    geov1.MatchLevel(level),
		Limit:    int32(r.Limit),
		Language: c.lang(r.Language),
	}, nil
}

func (c *Client) autocompleteToProto(r AutocompleteRequest) *geov1.AutocompleteRequest {
	return &geov1.AutocompleteRequest{
		Query:     r.Query,
		SessionId: r.SessionID,
		Bias:      latLngToProto(r.Bias),
		Countries: r.Countries,
		Limit:     int32(r.Limit),
		Language:  c.lang(r.Language),
	}
}

func ipLocationFromProto(l *geov1.IpLocation) IPLocation {
	out := IPLocation{
		IP:               l.GetIp(),
		Found:            l.GetFound(),
		Address:          addressFromProto(l.GetComponents()),
		Position:         latLngFromProto(l.GetPosition()),
		AccuracyRadiusKm: int(l.GetAccuracyRadiusKm()),
		TimeZone:         l.GetTimeZone(),
		Network:          l.GetNetwork(),
		Source:           Source(enumString(geov1.Source_name, "SOURCE_", int32(l.GetSource()))),
		DataVersion:      l.GetDataVersion(),
		Attribution:      l.GetAttribution(),
	}
	if a := l.GetAsn(); a != nil {
		out.ASN = &ASN{Number: a.GetNumber(), Organization: a.GetOrganization()}
	}
	return out
}
