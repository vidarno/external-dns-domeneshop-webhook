package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const apiURL string = "https://api.domeneshop.no/v0"
const version string = "0.0.1"

// DefaultDomainCacheTTL is how long the domain list is reused before it is
// fetched again. The domain list almost never changes, and Domeneshop
// invalidates API tokens and blocks IPs that call the API too often.
const DefaultDomainCacheTTL = time.Hour

// DefaultAPITimeout is the time limit for one request to the Domeneshop API,
// so a hung connection cannot block a sync forever.
const DefaultAPITimeout = 30 * time.Second

// This code was based on the cert-manager-webhook-domeneshop made by Domeneshop
// and extending it with more functions and support for other recordtypes than TXT
//
// https://api.domeneshop.no/docs/
type Client struct {
	APIToken  string
	APISecret string
	BaseURL   string
	http      http.Client

	domainCacheTTL time.Duration
	now            func() time.Time // replaced in tests

	domainsMu      sync.Mutex
	domains        []Domain
	domainsFetched time.Time
	domainsValid   bool

	apiCalls atomic.Int64
}

// APICalls returns how many requests the client has sent to the API so far.
func (c *Client) APICalls() int64 {
	return c.apiCalls.Load()
}

type recordCacheKey struct{}

// recordCache holds each domain's record list for the lifetime of one
// ApplyChanges call, so a batch of updates and deletes lists a zone once
// instead of once per record. It is never shared between calls.
type recordCache struct {
	mu      sync.Mutex
	records map[int][]DNSRecord
}

// WithRecordCache returns a context that makes UpdateRecord, DeleteRecord and
// CreateRecord reuse one record list per domain. Use it for one batch of
// changes only: the cache is kept consistent with the writes made through the
// client, but it never sees changes made by anyone else.
func WithRecordCache(ctx context.Context) context.Context {
	return context.WithValue(ctx, recordCacheKey{}, &recordCache{records: map[int][]DNSRecord{}})
}

func cacheFrom(ctx context.Context) *recordCache {
	rc, _ := ctx.Value(recordCacheKey{}).(*recordCache)
	return rc
}

// zoneRecords returns the domain's records, listing them only if the context's
// cache does not have them yet. Without a cache every call lists the zone.
func (c *Client) zoneRecords(ctx context.Context, domainID int) ([]DNSRecord, error) {
	rc := cacheFrom(ctx)
	if rc == nil {
		return c.GetRecords(ctx, domainID)
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if recs, ok := rc.records[domainID]; ok {
		return recs, nil
	}
	recs, err := c.GetRecords(ctx, domainID)
	if err != nil {
		return nil, err
	}
	rc.records[domainID] = recs
	return recs, nil
}

// cacheMutate applies fn to the cached list of a domain, if there is one.
func cacheMutate(ctx context.Context, domainID int, fn func([]DNSRecord) []DNSRecord) {
	rc := cacheFrom(ctx)
	if rc == nil {
		return
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if recs, ok := rc.records[domainID]; ok {
		rc.records[domainID] = fn(recs)
	}
}

// cacheInvalidate forgets a domain's cached list, so the next lookup lists it again.
func cacheInvalidate(ctx context.Context, domainID int) {
	if rc := cacheFrom(ctx); rc != nil {
		rc.mu.Lock()
		delete(rc.records, domainID)
		rc.mu.Unlock()
	}
}

// Domain JSON data structure
type Domain struct {
	Name           string   `json:"domain"`
	ID             int      `json:"id"`
	ExpiryDate     string   `json:"expiry_date"`
	Nameservers    []string `json:"nameservers"`
	RegisteredDate string   `json:"registered_date"`
	Registrant     string   `json:"registrant"`
	Renew          bool     `json:"renew"`
	Services       struct {
		DNS       bool   `json:"dns"`
		Email     bool   `json:"email"`
		Registrar bool   `json:"registrar"`
		Webhotel  string `json:"webhotel"`
	} `json:"services"`
	Status string
}

// DNSRecord JSON data structure
type DNSRecord struct {
	Data string `json:"data"`
	Host string `json:"host"`
	ID   int    `json:"id"`
	TTL  int    `json:"ttl"`
	Type string `json:"type"`
	// Priority is only used by MX records. It is omitted when 0 here; MX records
	// are written with mxPayload, which always includes it (0 is a valid priority).
	Priority Priority `json:"priority,omitempty"`
}

// Priority is an MX priority. The API documents it as an integer, but returns
// it as a string ("10") for existing records, so decoding accepts both.
type Priority int

func (p *Priority) UnmarshalJSON(b []byte) error {
	var n int
	if err := json.Unmarshal(b, &n); err == nil {
		*p = Priority(n)
		return nil
	}
	var str string
	if err := json.Unmarshal(b, &str); err != nil {
		return fmt.Errorf("invalid priority %s", b)
	}
	n, err := strconv.Atoi(str)
	if err != nil {
		return fmt.Errorf("invalid priority %q", str)
	}
	*p = Priority(n)
	return nil
}

// mxPayload is the request body for creating or updating an MX record.
type mxPayload struct {
	Host     string `json:"host"`
	TTL      int    `json:"ttl"`
	Type     string `json:"type"`
	Data     string `json:"data"`
	Priority int    `json:"priority"`
}

func newMXPayload(r DNSRecord) mxPayload {
	return mxPayload{Host: r.Host, TTL: r.TTL, Type: "MX", Data: r.Data, Priority: int(r.Priority)}
}

// NewClient returns an instance of the Domeneshop API wrapper
func NewClient(apiToken, apiSecret string) *Client {
	client := Client{
		APIToken:  apiToken,
		APISecret: apiSecret,
		BaseURL:   apiURL,
		http:      http.Client{Timeout: DefaultAPITimeout},

		domainCacheTTL: DefaultDomainCacheTTL,
		now:            time.Now,
	}

	return &client
}

// SetTimeout sets the time limit for one request to the API. 0 means no limit.
func (c *Client) SetTimeout(d time.Duration) {
	c.http.Timeout = d
}

// SetDomainCacheTTL sets how long the domain list is cached. 0 disables the
// cache, so every lookup calls the API; avoid that outside of tests.
func (c *Client) SetDomainCacheTTL(ttl time.Duration) {
	c.domainsMu.Lock()
	defer c.domainsMu.Unlock()
	c.domainCacheTTL = ttl
}

// allDomains returns the account's domains, from the cache while it is fresh.
// If refreshing fails and an older list exists, the older list is returned so
// a short API outage does not stop every sync.
func (c *Client) allDomains(ctx context.Context) ([]Domain, error) {
	c.domainsMu.Lock()
	defer c.domainsMu.Unlock()

	if c.domainsValid && c.domainCacheTTL > 0 && c.now().Sub(c.domainsFetched) < c.domainCacheTTL {
		return c.domains, nil
	}

	var domains []Domain
	if err := c.request(ctx, "GET", "domains", nil, &domains); err != nil {
		if c.domainsValid {
			slog.Warn("failed to refresh domain list, using cached list", "age", c.now().Sub(c.domainsFetched).String(), "error", err)
			return c.domains, nil
		}
		return nil, err
	}
	c.domains = domains
	c.domainsFetched = c.now()
	c.domainsValid = true
	return domains, nil
}

// GetDomainByName looks up the domain list (cached, see SetDomainCacheTTL) and returns the Domain object
// for the matching domain.
func (c *Client) GetDomainByName(ctx context.Context, domain string) (*Domain, error) {
	domains, err := c.allDomains(ctx)
	if err != nil {
		return nil, err
	}

	for _, d := range domains {
		if !d.Services.DNS {
			// Domains without DNS service cannot have DNS record added
			continue
		}
		if d.Name == domain {
			return &d, nil
		}
	}

	return nil, fmt.Errorf("failed to find matching domain name: %s", domain)
}

// getDNSRecordByHostDataType finds the first matching DNS record with the provided host, data and type.
// For MX records the priority must match as well, since a host can have several MX records
// with the same data and different priorities.
func (c *Client) getDNSRecordByHostDataType(ctx context.Context, domain Domain, want DNSRecord) (*DNSRecord, error) {
	records, err := c.zoneRecords(ctx, domain.ID)
	if err != nil {
		return nil, err
	}

	for _, r := range records {
		if r.Host != want.Host || r.Type != want.Type {
			continue
		}
		switch want.Type {
		case "MX":
			if r.Priority == want.Priority && sameHostname(r.Data, want.Data, domain.Name) {
				return &r, nil
			}
		case "CNAME":
			if sameHostname(r.Data, want.Data, domain.Name) {
				return &r, nil
			}
		default:
			if r.Data == want.Data {
				return &r, nil
			}
		}
	}

	return nil, fmt.Errorf("failed to find record with host %s for domain %s", want.Host, domain.Name)

}

// ExpandHostname returns the hostname a stored CNAME or MX target refers to, as an
// FQDN without trailing dot, which is external-dns's normalized form.
// Domeneshop stores absolute targets with a trailing dot ("mail.example.no.") and
// treats a target without one as relative to the domain ("mail" is "mail.<zone>",
// "@" is the zone itself).
func ExpandHostname(data, zone string) string {
	data = strings.TrimSpace(data)
	if data == "@" {
		return zone
	}
	if strings.HasSuffix(data, ".") {
		return strings.TrimSuffix(data, ".")
	}
	if data == "" {
		return data
	}
	return data + "." + zone
}

// sameHostname compares a stored target (see ExpandHostname) with a desired one.
// The desired target comes from external-dns, which sends absolute names with or
// without a trailing dot, so it is never treated as relative.
func sameHostname(stored, want, zone string) bool {
	return strings.EqualFold(ExpandHostname(stored, zone), strings.TrimSuffix(want, "."))
}

// GetDomains returns the domains with DNS service (cached, see SetDomainCacheTTL).
func (c *Client) GetDomains(ctx context.Context) ([]Domain, error) {
	domains_list := make([]Domain, 0)

	domains, err := c.allDomains(ctx)
	if err != nil {
		return nil, err
	}

	for _, d := range domains {
		if !d.Services.DNS {
			// Domains without DNS service cannot have DNS record added
			continue
		}
		domains_list = append(domains_list, d)
	}

	return domains_list, nil
}

// GetRecords fetches the records for the specified domain.
// A domain without any records returns an empty slice and no error.
func (c *Client) GetRecords(ctx context.Context, domainId int) ([]DNSRecord, error) {
	records := make([]DNSRecord, 0)
	endpoint := "domains/" + strconv.Itoa(domainId) + "/dns"

	err := c.request(ctx, "GET", endpoint, nil, &records)
	if err != nil {
		return nil, err
	}

	return records, nil
}

func (c *Client) CreateRecord(ctx context.Context, domainZone string, record DNSRecord) bool {
	var err error
	domain, err := c.GetDomainByName(ctx, domainZone)
	if err != nil {
		return false
	}
	switch record.Type {
	case "A", "AAAA", "CNAME", "TXT":
		err = c.createSimpleRecord(ctx, domain, record)
	case "MX":
		err = c.createMXRecord(ctx, domain, record)
	default:
		// We can't handle other types at the moment
		return false
	}

	return err == nil

}

// DeleteRecord deletes the DNS record matching the provided host and data
func (c *Client) DeleteRecord(ctx context.Context, domainZone string, dnsRecord DNSRecord) error {

	domain, err := c.GetDomainByName(ctx, domainZone)
	if err != nil {
		return fmt.Errorf("failed to find domain with name %s", domainZone)
	}

	var record *DNSRecord

	switch dnsRecord.Type {
	case "A", "AAAA", "CNAME", "TXT", "MX":
		record, err = c.getDNSRecordByHostDataType(ctx, *domain, dnsRecord)
		if err != nil {
			return fmt.Errorf("failed to find record with data %s", dnsRecord.Data)
		}
	default:
		// We can't handle other types at the moment
		return fmt.Errorf("unsupported recordType")
	}

	if err := c.request(ctx, "DELETE", fmt.Sprintf("domains/%d/dns/%d", domain.ID, record.ID), nil, nil); err != nil {
		return err
	}
	id := record.ID
	cacheMutate(ctx, domain.ID, func(recs []DNSRecord) []DNSRecord {
		out := make([]DNSRecord, 0, len(recs))
		for _, r := range recs {
			if r.ID != id {
				out = append(out, r)
			}
		}
		return out
	})
	return nil
}

// UpdateRecord updates the record matching oldDnsRecord with values from newDnsRecord
func (c *Client) UpdateRecord(ctx context.Context, domainZone string, oldDnsRecord, newDnsRecord DNSRecord) bool {

	domain, err := c.GetDomainByName(ctx, domainZone)
	if err != nil {
		// failed to find domain with name domainZone
		return false
	}

	recordType := oldDnsRecord.Type

	switch recordType {
	case "A", "AAAA", "CNAME", "TXT", "MX":
		record, err := c.getDNSRecordByHostDataType(ctx, *domain, oldDnsRecord)
		if err != nil {
			// failed to find record with data oldDnsRecord.Data
			return false
		}
		err = c.updateSimpleRecord(ctx, domain, record, newDnsRecord)
		if err != nil {
			// failed to update record with data newDnsRecord.Data
			return false
		}

	default:
		// We can't handle other types at the moment
		return false
	}

	return true
}

// request makes a request against the API with an optional body, and makes sure
// that the required Authorization header is set using `setBasicAuth`
func (c *Client) request(ctx context.Context, method string, endpoint string, reqBody []byte, v interface{}) error {

	var buf = bytes.NewBuffer(reqBody)

	req, err := http.NewRequestWithContext(ctx, method, fmt.Sprintf("%s/%s", c.BaseURL, endpoint), buf)
	if err != nil {
		return err
	}

	req.SetBasicAuth(c.APIToken, c.APISecret)

	versionInfo := version

	req.Header.Set("User-Agent", "external-dns-domeneshop-webhook/v"+versionInfo)

	c.apiCalls.Add(1)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}

	if resp.StatusCode > 399 {
		return fmt.Errorf("API returned %s: %s", resp.Status, respBody)
	}

	if v != nil && len(bytes.TrimSpace(respBody)) > 0 {
		return json.Unmarshal(respBody, &v)
	}
	return nil
}

func (c *Client) createSimpleRecord(ctx context.Context, domain *Domain, record DNSRecord) error {

	jsonRecord, err := json.Marshal(DNSRecord{
		Data: record.Data,
		Host: record.Host,
		TTL:  record.TTL,
		Type: record.Type,
	})

	if err != nil {
		return err
	}

	return c.postRecord(ctx, domain, jsonRecord, record)
}

func (c *Client) createMXRecord(ctx context.Context, domain *Domain, record DNSRecord) error {

	jsonRecord, err := json.Marshal(newMXPayload(record))

	if err != nil {
		return err
	}

	return c.postRecord(ctx, domain, jsonRecord, record)
}

// postRecord creates a record and adds it to the cached zone list. The API
// answers with the new record's id; if it does not, the cached list is dropped
// so it is listed again if needed.
func (c *Client) postRecord(ctx context.Context, domain *Domain, body []byte, record DNSRecord) error {
	var created struct {
		ID int `json:"id"`
	}
	if err := c.request(ctx, "POST", fmt.Sprintf("domains/%d/dns", domain.ID), body, &created); err != nil {
		return err
	}
	if created.ID == 0 {
		cacheInvalidate(ctx, domain.ID)
		return nil
	}
	record.ID = created.ID
	cacheMutate(ctx, domain.ID, func(recs []DNSRecord) []DNSRecord { return append(recs, record) })
	return nil
}

func (c *Client) updateSimpleRecord(ctx context.Context, domain *Domain, oldRecord *DNSRecord, newRecord DNSRecord) error {

	var payload interface{} = DNSRecord{
		Data: newRecord.Data,
		Host: newRecord.Host,
		TTL:  newRecord.TTL,
		Type: newRecord.Type,
	}
	if newRecord.Type == "MX" {
		payload = newMXPayload(newRecord)
	}
	jsonRecord, err := json.Marshal(payload)

	if err != nil {
		return err
	}

	if err := c.request(ctx, "PUT", fmt.Sprintf("domains/%d/dns/%d", domain.ID, oldRecord.ID), jsonRecord, nil); err != nil {
		// The record may or may not have changed.
		cacheInvalidate(ctx, domain.ID)
		return err
	}
	updated := newRecord
	updated.ID = oldRecord.ID
	cacheMutate(ctx, domain.ID, func(recs []DNSRecord) []DNSRecord {
		out := make([]DNSRecord, len(recs))
		copy(out, recs)
		for i := range out {
			if out[i].ID == updated.ID {
				out[i] = updated
			}
		}
		return out
	})
	return nil
}
