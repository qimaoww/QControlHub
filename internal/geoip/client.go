// Package geoip resolves public addresses to countries and mainland provinces.
package geoip

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/githubfetch"
	"github.com/qimaoww/qcontrolhub/internal/netpolicy"
)

const (
	defaultEndpoint = "https://get.geojs.io/v1/ip/geo"
	// Free tiers: IPWho allows 1,000 requests/day; FreeIPAPI allows 10/10s
	// and 60/minute. Their documented response fields include regions.
	defaultIPWhoEndpoint     = "https://ipwho.is"
	defaultFreeIPAPIEndpoint = "https://free.freeipapi.com/api/v1/json"
	defaultFlagEndpoint      = "https://raw.githubusercontent.com/lipis/flag-icons/main/flags/4x3"
	requestTimeout           = 5 * time.Second
	// failureTTL keeps a failing provider out of the request path. Region
	// resolution runs inside the node list read, so a provider that is blocked,
	// rate limited, or black-holed would otherwise repeat one full
	// requestTimeout per unresolved node on every panel navigation. The memory
	// is per address and lookup mode, so one unreachable address never hides
	// the rest of the fleet and a GeoJS-only failure leaves fallbacks usable.
	failureTTL        = 2 * time.Minute
	maxResponseBytes  = 64 << 10
	maxFlagBytes      = 512 << 10 // Detailed coats of arms (e.g. Spain and Serbia) exceed 64 KiB.
	cacheTTL          = 48 * time.Hour
	partialChinaTTL   = 6 * time.Hour
	maxCachedRegions  = 4096
	maxCachedFailures = 4096
	maxCachedFlags    = 512
)

// errRecentFailure marks an address whose provider lookup failed inside
// failureTTL and was therefore skipped instead of retried.
var errRecentFailure = errors.New("the GeoIP provider failed recently for this address")

// Region is the country/region returned by the GeoIP provider.
type Region struct {
	ISOCode     string
	Name        string
	Province    string
	City        string
	Subdivision string
	Latitude    float64
	Longitude   float64
	HasCoords   bool
}

type cachedRegion struct {
	value           Region
	expiresAt       time.Time
	provinceChecked bool
}

type lookupFailureKey struct {
	address      string
	needProvince bool
}

type cachedFlag struct {
	body    []byte
	err     error
	retryAt time.Time
}

type cachedTimeZone struct {
	value     string
	expiresAt time.Time
}

// Client looks up public addresses and keeps a short-lived in-memory cache.
type Client struct {
	http              *http.Client
	endpoint          string
	ipWhoEndpoint     string
	freeIPAPIEndpoint string
	flagEndpoint      string

	mu               sync.Mutex
	cache            map[string]cachedRegion
	failures         map[lookupFailureKey]time.Time
	flagCache        map[string]cachedFlag
	flagReads        singleflight.Group
	freeAPICalls     []time.Time
	timeZones        map[string]cachedTimeZone
	timeZoneFailures map[string]time.Time
}

// LookupTimeZone resolves a public address to an IANA time-zone identifier
// using the existing bounded GeoIP provider client.
func (client *Client) LookupTimeZone(ctx context.Context, address netip.Addr, forceRefresh bool) (string, error) {
	address = address.Unmap()
	if !netpolicy.IsPublicAddress(address) {
		return "", errors.New("time-zone lookup requires a public IP address")
	}
	if client.ipWhoEndpoint == "" {
		return "", errors.New("time-zone provider is disabled")
	}
	key := address.String()
	now := time.Now()
	client.mu.Lock()
	if cached, ok := client.timeZones[key]; ok && !forceRefresh {
		if now.Before(cached.expiresAt) {
			client.mu.Unlock()
			return cached.value, nil
		}
		delete(client.timeZones, key)
	}
	if failedAt, ok := client.timeZoneFailures[key]; ok && !forceRefresh {
		if now.Before(failedAt.Add(failureTTL)) {
			client.mu.Unlock()
			return "", errRecentFailure
		}
		delete(client.timeZoneFailures, key)
	}
	client.mu.Unlock()
	var payload struct {
		Success  bool   `json:"success"`
		IP       string `json:"ip"`
		Timezone struct {
			ID string `json:"id"`
		} `json:"timezone"`
	}
	if err := client.readJSON(ctx, strings.TrimRight(client.ipWhoEndpoint, "/")+"/"+key, &payload); err != nil {
		client.rememberTimeZoneFailure(ctx, key)
		return "", err
	}
	if !payload.Success || !sameIP(payload.IP, address.String()) {
		client.rememberTimeZoneFailure(ctx, key)
		return "", errors.New("time-zone provider returned no location for the requested IP")
	}
	zone := strings.TrimSpace(payload.Timezone.ID)
	if !core.ValidTimeZone(zone) {
		client.rememberTimeZoneFailure(ctx, key)
		return "", errors.New("time-zone provider returned an invalid IANA time zone")
	}
	client.mu.Lock()
	if len(client.timeZones) >= maxCachedRegions {
		client.timeZones = make(map[string]cachedTimeZone)
	}
	delete(client.timeZoneFailures, key)
	client.timeZones[key] = cachedTimeZone{value: zone, expiresAt: now.Add(cacheTTL)}
	client.mu.Unlock()
	return zone, nil
}

func (client *Client) rememberTimeZoneFailure(ctx context.Context, key string) {
	if ctx.Err() != nil {
		return
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	if len(client.timeZoneFailures) >= maxCachedFailures {
		client.timeZoneFailures = make(map[string]time.Time)
	}
	client.timeZoneFailures[key] = time.Now()
}

// New creates a GeoIP client. The HTTP client is injectable for tests.
func New(httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = githubfetch.Wrap(&http.Client{Timeout: requestTimeout})
	}
	return &Client{
		http:              httpClient,
		endpoint:          defaultEndpoint,
		ipWhoEndpoint:     defaultIPWhoEndpoint,
		freeIPAPIEndpoint: defaultFreeIPAPIEndpoint,
		flagEndpoint:      defaultFlagEndpoint,
		cache:             make(map[string]cachedRegion),
		failures:          make(map[lookupFailureKey]time.Time),
		flagCache:         make(map[string]cachedFlag),
		timeZones:         make(map[string]cachedTimeZone),
		timeZoneFailures:  make(map[string]time.Time),
	}
}

// Lookup resolves one public address, including a mainland province when a
// provider can identify one.
func (client *Client) Lookup(ctx context.Context, address netip.Addr) (Region, error) {
	return client.lookup(ctx, address, true)
}

// LookupCountry skips province fallbacks for callers that only show flags.
func (client *Client) LookupCountry(ctx context.Context, address netip.Addr) (Region, error) {
	return client.lookup(ctx, address, false)
}

// CachedRegion returns a still-valid in-memory result without contacting a
// GeoIP provider. Callers can use it when an explicit country preference is
// present without changing that preference's no-network behavior.
func (client *Client) CachedRegion(address netip.Addr) (Region, bool) {
	if !address.IsValid() {
		return Region{}, false
	}
	key := address.Unmap().String()
	client.mu.Lock()
	defer client.mu.Unlock()
	cached, ok := client.cache[key]
	if !ok || !time.Now().Before(cached.expiresAt) {
		return Region{}, false
	}
	return cached.value, true
}

func (client *Client) lookup(ctx context.Context, address netip.Addr, needProvince bool) (Region, error) {
	address = address.Unmap()
	if !netpolicy.IsPublicAddress(address) {
		return Region{}, errors.New("GeoIP lookup requires a public IP address")
	}
	key := address.String()
	failureKey := lookupFailureKey{address: key, needProvince: needProvince}
	now := time.Now()
	client.mu.Lock()
	if cached, ok := client.cache[key]; ok {
		if now.Before(cached.expiresAt) && (!needProvince || cached.value.ISOCode != "CN" || cached.value.Province != "" || cached.provinceChecked) {
			client.mu.Unlock()
			return cached.value, nil
		}
		if !now.Before(cached.expiresAt) {
			delete(client.cache, key)
		}
	}
	if failedAt, ok := client.failures[failureKey]; ok {
		if now.Before(failedAt.Add(failureTTL)) {
			client.mu.Unlock()
			return Region{}, errRecentFailure
		}
		delete(client.failures, failureKey)
	}
	client.mu.Unlock()

	var region Region
	var err error
	if needProvince {
		region, err = client.lookupRegion(ctx, key)
	} else {
		region, err = client.lookupGeoJS(ctx, key)
	}
	if err != nil {
		client.rememberFailure(ctx, failureKey)
		return Region{}, err
	}
	ttl := cacheTTL
	if needProvince && region.ISOCode == "CN" && region.Province == "" {
		ttl = partialChinaTTL
	}
	client.mu.Lock()
	if len(client.cache) >= maxCachedRegions {
		client.cache = make(map[string]cachedRegion)
	}
	client.cache[key] = cachedRegion{value: region, expiresAt: now.Add(ttl), provinceChecked: needProvince}
	client.mu.Unlock()
	return region, nil
}

// rememberFailure keeps one address and lookup mode out of the request path for
// failureTTL. Caller cancellation and deadlines leave it retryable; a provider
// request timing out while the caller is still active remains a failure.
func (client *Client) rememberFailure(ctx context.Context, key lookupFailureKey) {
	if ctx.Err() != nil {
		return
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	if len(client.failures) >= maxCachedFailures {
		client.failures = make(map[lookupFailureKey]time.Time)
	}
	client.failures[key] = time.Now()
}

// The secondary providers are queried when GeoJS fails or cannot identify a
// mainland province. A country disagreement never overwrites a successful
// primary result.
func (client *Client) lookupRegion(ctx context.Context, ip string) (Region, error) {
	primary, primaryErr := client.lookupGeoJS(ctx, ip)
	if primaryErr == nil && (primary.ISOCode != "CN" || primary.Province != "") {
		return primary, nil
	}
	best := primary
	for _, lookup := range []func(context.Context, string) (Region, error){client.lookupIPWho, client.lookupFreeIPAPI} {
		if ctx.Err() != nil {
			break
		}
		candidate, err := lookup(ctx, ip)
		if err != nil {
			continue
		}
		if primaryErr == nil && candidate.ISOCode != primary.ISOCode {
			continue
		}
		if best.ISOCode == "" {
			best = candidate
		}
		if candidate.ISOCode == "CN" && candidate.Province != "" {
			if best.Name != "" {
				candidate.Name = best.Name
			}
			return candidate, nil
		}
		if best.ISOCode != "CN" {
			return best, nil
		}
	}
	if best.ISOCode != "" {
		return best, nil
	}
	if ctx.Err() != nil {
		return Region{}, ctx.Err()
	}
	return Region{}, primaryErr
}

func (client *Client) lookupGeoJS(ctx context.Context, ip string) (Region, error) {
	var payload struct {
		CountryCode string          `json:"country_code"`
		Country     string          `json:"country"`
		Region      string          `json:"region"`
		City        string          `json:"city"`
		Latitude    json.RawMessage `json:"latitude"`
		Longitude   json.RawMessage `json:"longitude"`
	}
	err := client.readJSON(ctx, strings.TrimRight(client.endpoint, "/")+"/"+ip+".json", &payload)
	if err != nil {
		return Region{}, err
	}
	return providerLocationRegion(payload.CountryCode, payload.Country, payload.City, payload.Region, payload.Latitude, payload.Longitude)
}

func (client *Client) lookupIPWho(ctx context.Context, ip string) (Region, error) {
	if client.ipWhoEndpoint == "" {
		return Region{}, errors.New("IPWho disabled")
	}
	var payload struct {
		Success     bool            `json:"success"`
		IP          string          `json:"ip"`
		CountryCode string          `json:"country_code"`
		Country     string          `json:"country"`
		Region      string          `json:"region"`
		City        string          `json:"city"`
		Latitude    json.RawMessage `json:"latitude"`
		Longitude   json.RawMessage `json:"longitude"`
	}
	err := client.readJSON(ctx, strings.TrimRight(client.ipWhoEndpoint, "/")+"/"+ip, &payload)
	if err != nil {
		return Region{}, err
	}
	if !payload.Success || !sameIP(payload.IP, ip) {
		return Region{}, errors.New("IPWho returned no location for the requested IP")
	}
	return providerLocationRegion(payload.CountryCode, payload.Country, payload.City, payload.Region, payload.Latitude, payload.Longitude)
}

func (client *Client) lookupFreeIPAPI(ctx context.Context, ip string) (Region, error) {
	if client.freeIPAPIEndpoint == "" {
		return Region{}, errors.New("FreeIPAPI disabled")
	}
	if !client.takeFreeAPIQuota() {
		return Region{}, errors.New("FreeIPAPI local rate limit reached")
	}
	var payload struct {
		IP          string          `json:"ipAddress"`
		CountryCode string          `json:"countryCode"`
		Country     string          `json:"countryName"`
		Region      string          `json:"regionName"`
		City        string          `json:"cityName"`
		Latitude    json.RawMessage `json:"latitude"`
		Longitude   json.RawMessage `json:"longitude"`
	}
	err := client.readJSON(ctx, strings.TrimRight(client.freeIPAPIEndpoint, "/")+"/"+ip, &payload)
	if err != nil {
		return Region{}, err
	}
	if !sameIP(payload.IP, ip) {
		return Region{}, errors.New("FreeIPAPI returned a different IP")
	}
	return providerLocationRegion(payload.CountryCode, payload.Country, payload.City, payload.Region, payload.Latitude, payload.Longitude)
}

func sameIP(got, want string) bool {
	a, err := netip.ParseAddr(got)
	if err != nil {
		return false
	}
	b, _ := netip.ParseAddr(want)
	return a.Unmap() == b.Unmap()
}

func (client *Client) takeFreeAPIQuota() bool {
	client.mu.Lock()
	defer client.mu.Unlock()
	now := time.Now()
	active := client.freeAPICalls[:0]
	lastTenSeconds := 0
	for _, at := range client.freeAPICalls {
		if now.Sub(at) >= time.Minute {
			continue
		}
		active = append(active, at)
		if now.Sub(at) < 10*time.Second {
			lastTenSeconds++
		}
	}
	client.freeAPICalls = active
	if len(active) >= 60 || lastTenSeconds >= 10 {
		return false
	}
	client.freeAPICalls = append(active, now)
	return true
}

func providerRegion(countryCode, country, subdivision string) (Region, error) {
	code := strings.ToUpper(strings.TrimSpace(countryCode))
	if !ValidRegionCode(code) {
		return Region{}, errors.New("GeoIP provider returned an invalid country code")
	}
	if len(country) > 200 || strings.ContainsRune(country, '\x00') {
		return Region{}, errors.New("GeoIP provider returned an invalid country name")
	}
	region := Region{ISOCode: code, Name: strings.TrimSpace(country)}
	if code == "CN" {
		region.Province = chinaProvince(subdivision)
	}
	return region, nil
}

func providerLocationRegion(countryCode, country, city, subdivision string, latitude, longitude json.RawMessage) (Region, error) {
	region, err := providerRegion(countryCode, country, subdivision)
	if err != nil {
		return Region{}, err
	}
	region.City = validLocationText(city)
	region.Subdivision = validLocationText(subdivision)
	if region.ISOCode == "CN" {
		region.Province = chinaProvince(region.Subdivision)
	}
	lat, latOK := parseProviderCoordinate(latitude)
	lon, lonOK := parseProviderCoordinate(longitude)
	if !latOK || !lonOK || lat < -90 || lat > 90 || lon < -180 || lon > 180 || (math.Abs(lat) < 1e-6 && math.Abs(lon) < 1e-6) {
		return region, nil
	}
	region.Latitude = lat
	region.Longitude = lon
	region.HasCoords = true
	return region, nil
}

func validLocationText(value string) string {
	value = strings.TrimSpace(value)
	if len(value) > 200 || strings.ContainsRune(value, '\x00') {
		return ""
	}
	return value
}

func parseProviderCoordinate(raw json.RawMessage) (float64, bool) {
	value := strings.TrimSpace(string(raw))
	if value == "" || value == "null" {
		return 0, false
	}
	if strings.HasPrefix(value, `"`) {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return 0, false
		}
		value = strings.TrimSpace(text)
	}
	coordinate, err := strconv.ParseFloat(value, 64)
	return coordinate, err == nil && !math.IsNaN(coordinate) && !math.IsInf(coordinate, 0)
}

func (client *Client) readJSON(ctx context.Context, url string, payload any) error {
	requestContext, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(requestContext, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("create GeoIP request: %w", err)
	}
	request.Header.Set("Accept", "application/json")
	response, err := client.http.Do(request)
	if err != nil {
		return fmt.Errorf("request GeoIP provider: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("GeoIP provider returned HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil {
		return fmt.Errorf("read GeoIP response: %w", err)
	}
	if len(body) > maxResponseBytes {
		return errors.New("GeoIP response is too large")
	}
	if err := json.Unmarshal(body, payload); err != nil {
		return fmt.Errorf("decode GeoIP response: %w", err)
	}
	return nil
}

// Flag returns a compact 4:3 SVG flag for one ISO country/region code. Artwork
// is fetched from lipis/flag-icons and cached in memory; callers only ever
// supply the validated two-letter code returned by the GeoIP provider.
func (client *Client) Flag(ctx context.Context, isoCode string) ([]byte, error) {
	code := strings.ToLower(strings.TrimSpace(isoCode))
	if len(code) != 2 || code[0] < 'a' || code[0] > 'z' || code[1] < 'a' || code[1] > 'z' {
		return nil, errors.New("flag requires a valid ISO country code")
	}
	if entry, ok := client.readCachedFlag(code); ok {
		return append([]byte(nil), entry.body...), entry.err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	result := client.flagReads.DoChan(code, func() (any, error) {
		if entry, ok := client.readCachedFlag(code); ok {
			return entry.body, entry.err
		}
		// Other views may still need the image when the first caller navigates away.
		body, err := client.fetchFlag(context.WithoutCancel(ctx), code)
		entry := cachedFlag{body: body, err: err}
		if err != nil {
			entry.retryAt = time.Now().Add(failureTTL)
		}
		client.mu.Lock()
		if len(client.flagCache) >= maxCachedFlags {
			for key := range client.flagCache {
				delete(client.flagCache, key)
				break
			}
		}
		client.flagCache[code] = entry
		client.mu.Unlock()
		return body, err
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-result:
		if r.Err != nil {
			return nil, r.Err
		}
		return append([]byte(nil), r.Val.([]byte)...), nil
	}
}
func (client *Client) readCachedFlag(code string) (cachedFlag, bool) {
	client.mu.Lock()
	defer client.mu.Unlock()
	entry, ok := client.flagCache[code]
	if ok && entry.err != nil && !time.Now().Before(entry.retryAt) {
		delete(client.flagCache, code)
		return cachedFlag{}, false
	}
	return entry, ok
}
func (client *Client) fetchFlag(ctx context.Context, code string) ([]byte, error) {
	requestContext, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(
		requestContext,
		http.MethodGet,
		strings.TrimRight(client.flagEndpoint, "/")+"/"+code+".svg",
		nil,
	)
	if err != nil {
		return nil, fmt.Errorf("create flag request: %w", err)
	}
	request.Header.Set("Accept", "image/svg+xml")
	response, err := client.http.Do(request)
	if err != nil {
		return nil, fmt.Errorf("request flag provider: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("flag provider returned HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxFlagBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read flag response: %w", err)
	}
	if len(body) > maxFlagBytes {
		return nil, errors.New("flag response is too large")
	}
	normalized := strings.ToLower(string(body))
	if !strings.Contains(normalized, "<svg") || strings.Contains(normalized, "<script") || strings.Contains(normalized, "<foreignobject") || strings.Contains(normalized, "onload=") {
		return nil, errors.New("flag provider returned unsafe SVG")
	}
	return body, nil
}
