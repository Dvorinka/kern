// Package geoip resolves public IP addresses to coarse city-level locations
// either from a local MaxMind City .mmdb database or an explicitly configured
// HTTP lookup template. Both are opt-in: with neither configured the resolver
// is nil and no location data leaves the host.
package geoip

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/oschwald/maxminddb-golang"
)

// Geo is a coarse location. Lat/Lng are WGS84 degrees.
type Geo struct {
	Lat     float64 `json:"lat"`
	Lng     float64 `json:"lng"`
	City    string  `json:"city"`
	Country string  `json:"country"`
}

// Resolver performs lookups against a local MMDB file and/or an
// ipapi.co-shaped JSON endpoint.
type Resolver struct {
	url  string
	mmdb *maxminddb.Reader
	http *http.Client
}

// New returns a Resolver for the URL template ("{ip}" is replaced by the
// address; an empty address queries the caller's own egress) and the local
// MMDB path from KERN_GEOIP_MMDB when set. "off", "none" or an empty template
// (with no MMDB) returns nil - callers must nil-check.
func New(urlTemplate string) *Resolver {
	r, err := NewConfigured(urlTemplate, strings.TrimSpace(os.Getenv("KERN_GEOIP_MMDB")))
	if err != nil {
		log.Printf("geoip: local database unavailable, continuing without it: %v", err)
		if u := strings.TrimSpace(urlTemplate); u != "" && u != "off" && u != "none" {
			r, _ = NewConfigured(urlTemplate, "")
			return r
		}
		return nil
	}
	return r
}

// NewConfigured builds a resolver from the opt-in remote template and/or a
// local MaxMind City MMDB path. Both empty/"off"/"none" returns (nil, nil).
func NewConfigured(urlTemplate, mmdbPath string) (*Resolver, error) {
	urlTemplate = strings.TrimSpace(urlTemplate)
	if urlTemplate == "off" || urlTemplate == "none" {
		urlTemplate = ""
	}
	mmdbPath = strings.TrimSpace(mmdbPath)
	if mmdbPath == "off" || mmdbPath == "none" {
		mmdbPath = ""
	}
	if urlTemplate == "" && mmdbPath == "" {
		return nil, nil
	}
	r := &Resolver{url: urlTemplate, http: &http.Client{Timeout: 8 * time.Second}}
	if mmdbPath != "" {
		reader, err := maxminddb.Open(mmdbPath)
		if err != nil {
			return nil, fmt.Errorf("open maxmind database: %w", err)
		}
		r.mmdb = reader
	}
	return r, nil
}

// Close releases the local database handles.
func (r *Resolver) Close() error {
	if r == nil || r.mmdb == nil {
		return nil
	}
	return r.mmdb.Close()
}

// IsPublic reports whether ip is a routable public address worth resolving.
func IsPublic(ip string) bool {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	return a.IsGlobalUnicast() && !a.IsPrivate()
}

type mmdbPlace struct {
	Names map[string]string `maxminddb:"names"`
}

type mmdbCityRecord struct {
	City struct {
		Names map[string]string `maxminddb:"names"`
	} `maxminddb:"city"`
	Country           mmdbPlace `maxminddb:"country"`
	RegisteredCountry mmdbPlace `maxminddb:"registered_country"`
	Location          struct {
		Latitude  float64 `maxminddb:"latitude"`
		Longitude float64 `maxminddb:"longitude"`
	} `maxminddb:"location"`
}

func placeName(names map[string]string) string {
	if v := strings.TrimSpace(names["en"]); v != "" {
		return v
	}
	keys := make([]string, 0, len(names))
	for k := range names {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if v := strings.TrimSpace(names[k]); v != "" {
			return v
		}
	}
	return ""
}

func geoFromMMDBRecord(rec mmdbCityRecord) (Geo, bool) {
	city := placeName(rec.City.Names)
	country := placeName(rec.Country.Names)
	if country == "" {
		country = placeName(rec.RegisteredCountry.Names)
	}
	if rec.Location.Latitude == 0 && rec.Location.Longitude == 0 && city == "" && country == "" {
		return Geo{}, false
	}
	return Geo{
		Lat:     rec.Location.Latitude,
		Lng:     rec.Location.Longitude,
		City:    city,
		Country: country,
	}, true
}

func (r *Resolver) lookupMMDB(ip string) (Geo, error) {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return Geo{}, fmt.Errorf("geoip lookup: invalid ip %q", ip)
	}
	var rec mmdbCityRecord
	if err := r.mmdb.Lookup(net.IP(addr.AsSlice()), &rec); err != nil {
		return Geo{}, fmt.Errorf("geoip lookup: %w", err)
	}
	g, ok := geoFromMMDBRecord(rec)
	if !ok {
		return Geo{}, fmt.Errorf("geoip lookup: no location for %s", ip)
	}
	return g, nil
}

// Lookup resolves ip; an empty ip resolves the caller's own egress address
// and therefore needs an HTTP resolver. A local MMDB never makes a network
// request; a missing/failed local record falls back to HTTP only when a
// template was also configured.
func (r *Resolver) Lookup(ctx context.Context, ip string) (Geo, error) {
	if r == nil {
		return Geo{}, fmt.Errorf("geoip disabled")
	}
	if ip != "" && r.mmdb != nil {
		g, err := r.lookupMMDB(ip)
		if err == nil {
			return g, nil
		}
		if r.url == "" {
			return Geo{}, err
		}
	}
	if r.url == "" {
		return Geo{}, fmt.Errorf("geoip lookup: no local record for %s", ip)
	}
	u := r.url
	if ip == "" {
		u = strings.Replace(u, "{ip}/", "", 1)
	}
	u = strings.ReplaceAll(u, "{ip}", ip)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return Geo{}, err
	}
	resp, err := r.http.Do(req)
	if err != nil {
		return Geo{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Geo{}, fmt.Errorf("geoip lookup: status %d", resp.StatusCode)
	}
	// Tolerant decode covering ipwho.is (success/country) and ipapi.co
	// (error/country_name); both name lat/lng the same way.
	var payload struct {
		Success     *bool   `json:"success"`
		Error       bool    `json:"error"`
		Reason      string  `json:"reason"`
		Message     string  `json:"message"`
		Lat         float64 `json:"latitude"`
		Lng         float64 `json:"longitude"`
		City        string  `json:"city"`
		Country     string  `json:"country"`
		CountryName string  `json:"country_name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return Geo{}, err
	}
	if payload.Error || (payload.Success != nil && !*payload.Success) {
		why := payload.Reason
		if why == "" {
			why = payload.Message
		}
		return Geo{}, fmt.Errorf("geoip lookup: %s", why)
	}
	if payload.Lat == 0 && payload.Lng == 0 {
		return Geo{}, fmt.Errorf("geoip lookup: no location for %s", ip)
	}
	country := payload.CountryName
	if country == "" {
		country = payload.Country
	}
	return Geo{Lat: payload.Lat, Lng: payload.Lng, City: payload.City, Country: country}, nil
}
