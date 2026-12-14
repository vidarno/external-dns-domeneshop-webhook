package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	domeneshop "github.com/vidarno/external-dns-domeneshop-webhook/internal/client"

	"sigs.k8s.io/external-dns/endpoint"
	"sigs.k8s.io/external-dns/plan"
)

type Provider struct {
	domeneshopClient *domeneshop.Client
}

func NewProvider(apiToken, apiSecret string) *Provider {
	provider := Provider{
		domeneshopClient: domeneshop.NewClient(apiToken, apiSecret),
	}

	return &provider
}

// NewProviderWithClient creates a provider using an existing Domeneshop client
func NewProviderWithClient(client *domeneshop.Client) *Provider {
	return &Provider{domeneshopClient: client}
}

func (p *Provider) AdjustEndpoints(body io.ReadCloser) ([]byte, error) {
	var pve []*endpoint.Endpoint
	if err := json.NewDecoder(body).Decode(&pve); err != nil {
		return nil, errors.New("empty name")
	}

	// Domeneshop does not accept TTLs below minTTL. Adjust the desired TTL here so
	// it matches what Domeneshop stores and returns, otherwise external-dns sees a
	// TTL difference on every sync and keeps trying to update the record.
	for _, ep := range pve {
		ep.RecordTTL = normalizeTTL(ep.RecordTTL)
	}

	out, _ := json.Marshal(&pve)
	return out, nil

}
func (p *Provider) ApplyChanges(body io.ReadCloser) (error string) {
	var changes plan.Changes
	if err := json.NewDecoder(body).Decode(&changes); err != nil {
		return "StatusBadRequest"
	}
	fmt.Printf("requesting apply changes, create: %d , updateOld: %d, updateNew: %d, delete: %d",
		len(changes.Create), len(changes.UpdateOld), len(changes.UpdateNew), len(changes.Delete))

	// TODO: Support dry-run
	// Log total requested and total processed to debug failures more easily

	for _, record := range changes.Create {
		// Is the domain valid ?
		domainZone, ok := getDomainZone(p.domeneshopClient, record.DNSName)
		if !ok {
			fmt.Printf("Could not find appropriate domain, skip this record")
			continue
		}

		// Loop over all targets
		for _, target := range record.Targets {

			// Convert to Domeneshop Domain-struct
			dnsRecord := endpointToDnsRecord(domainZone, record, target)

			// Call appropriate Domeneshop-function
			ok := p.domeneshopClient.CreateRecord(domainZone, dnsRecord)
			if !ok {
				return "StatusInternalServerError"
			}

		}

	}

	for changeIndex, record := range changes.UpdateNew {

		oldRecord := changes.UpdateOld[changeIndex]
		if isSameEndpoint(record, oldRecord) {
			// Do nothing if there is no actual change
			continue
		}

		// Is the domain valid ?
		domainZone, ok := getDomainZone(p.domeneshopClient, record.DNSName)
		if !ok {
			fmt.Printf("Could not find appropriate domain, skip this record")
			continue
		}

		oldTargets := make(map[string]bool, len(oldRecord.Targets))
		for _, t := range oldRecord.Targets {
			oldTargets[t] = true
		}
		newTargets := make(map[string]bool, len(record.Targets))
		for _, t := range record.Targets {
			newTargets[t] = true
		}

		for _, t := range oldRecord.Targets {
			if newTargets[t] {
				continue
			}
			if err := p.domeneshopClient.DeleteRecord(domainZone, endpointToDnsRecord(domainZone, oldRecord, t)); err != nil {
				return "StatusInternalServerError"
			}
		}
		for _, t := range record.Targets {
			newR := endpointToDnsRecord(domainZone, record, t)
			if !oldTargets[t] {
				if !p.domeneshopClient.CreateRecord(domainZone, newR) {
					return "StatusInternalServerError"
				}
				continue
			}
			oldR := endpointToDnsRecord(domainZone, oldRecord, t)
			if oldR == newR {
				continue
			}
			if !p.domeneshopClient.UpdateRecord(domainZone, oldR, newR) {
				return "StatusInternalServerError"
			}
		}

	}

	for _, record := range changes.Delete {
		// Is the domain valid ?
		domainZone, ok := getDomainZone(p.domeneshopClient, record.DNSName)
		if !ok {
			fmt.Printf("Could not find appropriate domain, skip this record")
			continue
		}

		// Loop over all targets
		for _, target := range record.Targets {

			// Convert to Domeneshop Domain-struct
			dnsRecord := endpointToDnsRecord(domainZone, record, target)

			// Call appropriate Domeneshop-function
			err := p.domeneshopClient.DeleteRecord(domainZone, dnsRecord)
			if err != nil {
				return "StatusInternalServerError"
			}

		}

	}

	return "StatusNoContent"

}

// Records returns all records in all DNS-enabled domains on the account.
// Records sharing name and type are grouped into a single endpoint with multiple targets.
func (p *Provider) Records() ([]*endpoint.Endpoint, error) {

	endpoints := make([]*endpoint.Endpoint, 0)

	// Get all domains
	domains, err := p.domeneshopClient.GetDomains()
	if err != nil {
		return nil, fmt.Errorf("failed to get domains: %w", err)
	}

	// Get all records for each domain
	for _, domain := range domains {
		records, err := p.domeneshopClient.GetRecords(domain.ID)
		if err != nil {
			return nil, fmt.Errorf("failed to get records for domain %s: %w", domain.Name, err)
		}

		grouped := make(map[string]*endpoint.Endpoint)
		for _, record := range records {
			fqdn := hostToFQDN(record.Host, domain.Name)
			key := fqdn + "|" + record.Type
			if ep, ok := grouped[key]; ok {
				ep.Targets = append(ep.Targets, recordTarget(record))
				continue
			}
			ep := endpoint.NewEndpointWithTTL(fqdn, record.Type, endpoint.TTL(record.TTL), recordTarget(record))
			grouped[key] = ep
			endpoints = append(endpoints, ep)
		}

	}
	// TODO: use SupportedRecordType in provider-package for external-dns to filter records

	return endpoints, nil
}

// getDomainZone returns the name of the Domeneshop domain that DNSName belongs to.
// If several domains match (e.g. example.com and sub.example.com), the longest one wins.
func getDomainZone(client *domeneshop.Client, DNSName string) (string, bool) {
	domains, err := client.GetDomains()
	if err != nil {
		fmt.Printf("failed to get domains: %v\n", err)
		return "", false
	}
	return findDomainZone(domains, DNSName)
}

func findDomainZone(domains []domeneshop.Domain, DNSName string) (string, bool) {
	name := strings.ToLower(strings.TrimSuffix(DNSName, "."))
	best := ""
	for _, d := range domains {
		zone := strings.ToLower(strings.TrimSuffix(d.Name, "."))
		if zone == "" {
			continue
		}
		if name == zone || strings.HasSuffix(name, "."+zone) {
			if len(zone) > len(best) {
				best = zone
			}
		}
	}
	return best, best != ""
}

// hostToFQDN converts a Domeneshop host ("@" for the apex) into a fully qualified name
func hostToFQDN(host, domainZone string) string {
	if host == "" || host == "@" {
		return domainZone
	}
	return host + "." + domainZone
}

// fqdnToHost converts a fully qualified name into a Domeneshop host ("@" for the apex)
func fqdnToHost(fqdn, domainZone string) string {
	name := strings.ToLower(strings.TrimSuffix(fqdn, "."))
	zone := strings.ToLower(strings.TrimSuffix(domainZone, "."))
	if name == zone {
		return "@"
	}
	return strings.TrimSuffix(name, "."+zone)
}

const (
	// defaultTTL is the Domeneshop API default, used when no TTL is configured.
	defaultTTL = 3600
	// minTTL is the lowest TTL the Domeneshop API accepts.
	minTTL = 60
)

// normalizeTTL raises TTLs below minTTL to minTTL. 0 means "not configured" in
// external-dns and is left alone.
func normalizeTTL(ttl endpoint.TTL) endpoint.TTL {
	if ttl > 0 && ttl < minTTL {
		return minTTL
	}
	return ttl
}

func endpointToDnsRecord(domainZone string, record *endpoint.Endpoint, target string) domeneshop.DNSRecord {
	host := fqdnToHost(record.DNSName, domainZone)
	ttl := int(normalizeTTL(record.RecordTTL))
	if ttl == 0 {
		ttl = defaultTTL
	}
	domain := domeneshop.DNSRecord{
		Host: host,
		Data: target,
		TTL:  ttl,
		Type: record.RecordType,
	}
	if record.RecordType == "MX" {
		// external-dns formats MX targets as "<priority> <host>"
		if priority, mxHost, err := parseMXTarget(target); err == nil {
			domain.Priority = domeneshop.Priority(priority)
			domain.Data = mxHost
		} else {
			fmt.Printf("invalid MX target %q for %s: %v\n", target, record.DNSName, err)
		}
	}

	return domain

}

// recordTarget returns the external-dns target for a Domeneshop record.
// MX targets are "<priority> <host>"; everything else is the record data.
func recordTarget(r domeneshop.DNSRecord) string {
	if r.Type == "MX" {
		// Domeneshop returns MX hosts with a trailing dot; external-dns uses none
		return endpoint.NormalizeMXTarget(fmt.Sprintf("%d %s", r.Priority, r.Data))
	}
	return r.Data
}

// parseMXTarget splits an external-dns MX target ("10 mx.example.com") into
// priority and host. A trailing dot on the host is removed, as Domeneshop stores
// hostnames without it.
func parseMXTarget(target string) (int, string, error) {
	fields := strings.Fields(target)
	if len(fields) != 2 {
		return 0, "", fmt.Errorf("expected \"<priority> <host>\"")
	}
	priority, err := strconv.ParseUint(fields[0], 10, 16)
	if err != nil || priority > 32767 {
		return 0, "", fmt.Errorf("invalid priority %q", fields[0])
	}
	host := strings.TrimSuffix(fields[1], ".")
	if host == "" {
		return 0, "", fmt.Errorf("empty host")
	}
	return int(priority), host, nil
}

func isSameEndpoint(a *endpoint.Endpoint, b *endpoint.Endpoint) bool {
	return a.DNSName == b.DNSName && a.RecordType == b.RecordType && a.RecordTTL == b.RecordTTL && a.Targets.Same(b.Targets)
}
