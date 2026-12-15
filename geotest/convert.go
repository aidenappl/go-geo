package geotest

import (
	"strings"

	geov1 "github.com/aidenappl/geo-proto/gen/go/geo/v1"
	"github.com/aidenappl/go-geo"
)

// Boulder is a ready-made locality result for tests.
var Boulder = geo.Place{
	ID:    "geotest:boulder",
	Label: "Boulder, CO, United States",
	Address: geo.Address{
		Locality: "Boulder", County: "Boulder County", Region: "Colorado", RegionCode: "CO",
		Country: "United States", CountryCode: "US",
	},
	Position:    geo.LatLng{Lat: 40.01499, Lng: -105.27055},
	MatchLevel:  geo.MatchLocality,
	Confidence:  0.98,
	Source:      "photon",
	DataVersion: "geotest",
	Attribution: "© OpenStreetMap contributors",
}

// Denver is a second locality, for reverse and autocomplete tests.
var Denver = geo.Place{
	ID:    "geotest:denver",
	Label: "Denver, CO, United States",
	Address: geo.Address{
		Locality: "Denver", County: "Denver County", Region: "Colorado", RegionCode: "CO",
		Country: "United States", CountryCode: "US",
	},
	Position:    geo.LatLng{Lat: 39.73915, Lng: -104.9847},
	MatchLevel:  geo.MatchLocality,
	Confidence:  0.97,
	Source:      "photon",
	DataVersion: "geotest",
	Attribution: "© OpenStreetMap contributors",
}

func enumOf(values map[string]int32, prefix, s string) int32 {
	return values[prefix+strings.ToUpper(s)]
}

// PlaceToProto is geo-api's wire form of p.
func PlaceToProto(p geo.Place) *geov1.Place {
	out := &geov1.Place{
		Id:          p.ID,
		Label:       p.Label,
		Components:  addressToProto(p.Address),
		Position:    &geov1.LatLng{Lat: p.Position.Lat, Lng: p.Position.Lng},
		MatchLevel:  geov1.MatchLevel(enumOf(geov1.MatchLevel_value, "MATCH_LEVEL_", string(p.MatchLevel))),
		Confidence:  p.Confidence,
		Source:      geov1.Source(enumOf(geov1.Source_value, "SOURCE_", string(p.Source))),
		DataVersion: p.DataVersion,
		Attribution: p.Attribution,
	}
	if p.BBox != nil {
		out.Bbox = &geov1.BoundingBox{
			Min: &geov1.LatLng{Lat: p.BBox.Min.Lat, Lng: p.BBox.Min.Lng},
			Max: &geov1.LatLng{Lat: p.BBox.Max.Lat, Lng: p.BBox.Max.Lng},
		}
	}
	return out
}

// IPLocationToProto is geo-api's wire form of l.
func IPLocationToProto(l geo.IPLocation) *geov1.IpLocation {
	out := &geov1.IpLocation{
		Ip:               l.IP,
		Found:            l.Found,
		Components:       addressToProto(l.Address),
		Position:         &geov1.LatLng{Lat: l.Position.Lat, Lng: l.Position.Lng},
		AccuracyRadiusKm: int32(l.AccuracyRadiusKm),
		TimeZone:         l.TimeZone,
		Network:          l.Network,
		Source:           geov1.Source(enumOf(geov1.Source_value, "SOURCE_", string(l.Source))),
		DataVersion:      l.DataVersion,
		Attribution:      l.Attribution,
	}
	if l.ASN != nil {
		out.Asn = &geov1.Asn{Number: l.ASN.Number, Organization: l.ASN.Organization}
	}
	return out
}

func addressToProto(a geo.Address) *geov1.AddressComponents {
	return &geov1.AddressComponents{
		HouseNumber: a.HouseNumber,
		Street:      a.Street,
		Locality:    a.Locality,
		County:      a.County,
		Region:      a.Region,
		RegionCode:  a.RegionCode,
		Postcode:    a.Postcode,
		Country:     a.Country,
		CountryCode: a.CountryCode,
	}
}
