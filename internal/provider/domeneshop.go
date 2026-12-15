package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	domeneshop "github.com/vidarno/external-dns-domeneshop-webhook/internal/client"
	"github.com/vidarno/external-dns-domeneshop-webhook/internal/logging"

	"sigs.k8s.io/external-dns/endpoint"
	"sigs.k8s.io/external-dns/plan"
)

type Provider struct {
	domeneshopClient *domeneshop.Client
	dryRun           bool
}

// SetDryRun makes ApplyChanges log what it would create, update and delete
// without changing anything at Domeneshop. Reading records still works.
func (p *Provider) SetDryRun(dryRun bool) {
	p.dryRun = dryRun
}

// SetAPITimeout sets the time limit for each request to the Domeneshop API.
func (p *Provider) SetAPITimeout(d time.Duration) {
	p.domeneshopClient.SetTimeout(d)
}

// SetDomainCacheTTL sets how long the Domeneshop domain list is cached.
func (p *Provider) SetDomainCacheTTL(ttl time.Duration) {
	p.domeneshopClient.SetDomainCacheTTL(ttl)
}

// createRecord creates one record target, or only logs it in dry-run mode.
func (p *Provider) createRecord(ctx context.Context, zone string, ep *endpoint.Endpoint, target string, rec domeneshop.DNSRecord) bool {
	log := logging.FromContext(ctx).With("name", ep.DNSName, "type", ep.RecordType, "target", target, "ttl", rec.TTL)
	if p.dryRun {
		log.Info("dry run: would create record")
		return true
	}
	if !p.domeneshopClient.CreateRecord(ctx, zone, rec) {
		log.Error("failed to create record", "domain", zone)
		return false
	}
	log.Info("created record")
	return true
}

// updateRecord updates one record target in place, or only logs it in dry-run mode.
func (p *Provider) updateRecord(ctx context.Context, zone string, ep *endpoint.Endpoint, target string, oldRec, newRec domeneshop.DNSRecord) bool {
	log := logging.FromContext(ctx).With("name", ep.DNSName, "type", ep.RecordType, "target", target, "ttl", newRec.TTL, "old_ttl", oldRec.TTL)
	if p.dryRun {
		log.Info("dry run: would update record")
		return true
	}
	if !p.domeneshopClient.UpdateRecord(ctx, zone, oldRec, newRec) {
		log.Error("failed to update record", "domain", zone)
		return false
	}
	log.Info("updated record")
	return true
}

// deleteRecord deletes one record target, or only logs it in dry-run mode.
func (p *Provider) deleteRecord(ctx context.Context, zone string, ep *endpoint.Endpoint, target string, rec domeneshop.DNSRecord) bool {
	log := logging.FromContext(ctx).With("name", ep.DNSName, "type", ep.RecordType, "target", target)
	if p.dryRun {
		log.Info("dry run: would delete record")
		return true
	}
	if err := p.domeneshopClient.DeleteRecord(ctx, zone, rec); err != nil {
		log.Error("failed to delete record", "domain", zone, "error", err)
		return false
	}
	log.Info("deleted record")
	return true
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

func (p *Provider) AdjustEndpoints(ctx context.Context, body io.ReadCloser) ([]byte, error) {
	log := logging.FromContext(ctx)
	var pve []*endpoint.Endpoint
	if err := json.NewDecoder(body).Decode(&pve); err != nil {
		log.Warn("failed to decode endpoints", "error", err)
		return nil, errors.New("empty name")
	}

	// Domeneshop does not accept TTLs below minTTL. Adjust the desired TTL here so
	// it matches what Domeneshop stores and returns, otherwise external-dns sees a
	// TTL difference on every sync and keeps trying to update the record.
	for _, ep := range pve {
		if adjusted := normalizeTTL(ep.RecordTTL); adjusted != ep.RecordTTL {
			log.Debug("raised TTL to the Domeneshop minimum", "name", ep.DNSName, "type", ep.RecordType, "from", ep.RecordTTL, "to", adjusted)
			ep.RecordTTL = adjusted
		}
	}
	log.Debug("adjusted endpoints", "count", len(pve))

	out, _ := json.Marshal(&pve)
	return out, nil

}
func (p *Provider) ApplyChanges(ctx context.Context, body io.ReadCloser) (error string) {
	log := logging.FromContext(ctx)
	// Records are listed once per domain for this call and kept in step with our own writes.
	ctx = domeneshop.WithRecordCache(ctx)
	callsBefore := p.domeneshopClient.APICalls()
	defer func() {
		log.Debug("apply changes API calls", "calls", p.domeneshopClient.APICalls()-callsBefore)
	}()
	var changes plan.Changes
	if err := json.NewDecoder(body).Decode(&changes); err != nil {
		log.Warn("failed to decode changes", "error", err)
		return "StatusBadRequest"
	}
	log.Info("applying changes",
		"create", len(changes.Create), "update_old", len(changes.UpdateOld), "update_new", len(changes.UpdateNew), "delete", len(changes.Delete))

	if p.dryRun {
		log.Info("dry run enabled, no changes will be made at Domeneshop")
	}

	for _, record := range changes.Create {
		// Is the domain valid ?
		domainZone, ok := getDomainZone(ctx, p.domeneshopClient, record.DNSName)
		if !ok {
			log.Warn("no matching Domeneshop domain, skipping create", "name", record.DNSName, "type", record.RecordType)
			continue
		}

		// Loop over all targets
		for _, target := range record.Targets {

			// Convert to Domeneshop Domain-struct
			dnsRecord := endpointToDnsRecord(ctx, domainZone, record, target)

			// Call appropriate Domeneshop-function
			if !p.createRecord(ctx, domainZone, record, target, dnsRecord) {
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
		domainZone, ok := getDomainZone(ctx, p.domeneshopClient, record.DNSName)
		if !ok {
			log.Warn("no matching Domeneshop domain, skipping update", "name", record.DNSName, "type", record.RecordType)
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
			if !p.deleteRecord(ctx, domainZone, oldRecord, t, endpointToDnsRecord(ctx, domainZone, oldRecord, t)) {
				return "StatusInternalServerError"
			}
		}
		for _, t := range record.Targets {
			newR := endpointToDnsRecord(ctx, domainZone, record, t)
			if !oldTargets[t] {
				if !p.createRecord(ctx, domainZone, record, t, newR) {
					return "StatusInternalServerError"
				}
				continue
			}
			oldR := endpointToDnsRecord(ctx, domainZone, oldRecord, t)
			if oldR == newR {
				log.Debug("record unchanged", "name", record.DNSName, "type", record.RecordType, "target", t)
				continue
			}
			if !p.updateRecord(ctx, domainZone, record, t, oldR, newR) {
				return "StatusInternalServerError"
			}
		}

	}

	for _, record := range changes.Delete {
		// Is the domain valid ?
		domainZone, ok := getDomainZone(ctx, p.domeneshopClient, record.DNSName)
		if !ok {
			log.Warn("no matching Domeneshop domain, skipping delete", "name", record.DNSName, "type", record.RecordType)
			continue
		}

		// Loop over all targets
		for _, target := range record.Targets {

			// Convert to Domeneshop Domain-struct
			dnsRecord := endpointToDnsRecord(ctx, domainZone, record, target)

			// Call appropriate Domeneshop-function
			if !p.deleteRecord(ctx, domainZone, record, target, dnsRecord) {
				return "StatusInternalServerError"
			}

		}

	}

	log.Debug("changes applied")
	return "StatusNoContent"

}

// Records returns all records in all DNS-enabled domains on the account.
// Records sharing name and type are grouped into a single endpoint with multiple targets.
func (p *Provider) Records(ctx context.Context) ([]*endpoint.Endpoint, error) {
	log := logging.FromContext(ctx)

	endpoints := make([]*endpoint.Endpoint, 0)

	// Get all domains
	domains, err := p.domeneshopClient.GetDomains(ctx)
	if err != nil {
		log.Error("failed to get domains", "error", err)
		return nil, fmt.Errorf("failed to get domains: %w", err)
	}

	// Get all records for each domain
	for _, domain := range domains {
		records, err := p.domeneshopClient.GetRecords(ctx, domain.ID)
		if err != nil {
			log.Error("failed to get records", "domain", domain.Name, "error", err)
			return nil, fmt.Errorf("failed to get records for domain %s: %w", domain.Name, err)
		}

		grouped := make(map[string]*endpoint.Endpoint)
		for _, record := range records {
			fqdn := hostToFQDN(record.Host, domain.Name)
			key := fqdn + "|" + record.Type
			if ep, ok := grouped[key]; ok {
				ep.Targets = append(ep.Targets, recordTarget(record, domain.Name))
				continue
			}
			ep := endpoint.NewEndpointWithTTL(fqdn, record.Type, endpoint.TTL(record.TTL), recordTarget(record, domain.Name))
			grouped[key] = ep
			endpoints = append(endpoints, ep)
		}

	}
	log.Debug("listed records", "domains", len(domains), "endpoints", len(endpoints))
	// TODO: use SupportedRecordType in provider-package for external-dns to filter records

	return endpoints, nil
}

// getDomainZone returns the name of the Domeneshop domain that DNSName belongs to.
// If several domains match (e.g. example.com and sub.example.com), the longest one wins.
func getDomainZone(ctx context.Context, client *domeneshop.Client, DNSName string) (string, bool) {
	domains, err := client.GetDomains(ctx)
	if err != nil {
		logging.FromContext(ctx).Error("failed to get domains", "error", err)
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

func endpointToDnsRecord(ctx context.Context, domainZone string, record *endpoint.Endpoint, target string) domeneshop.DNSRecord {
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
			logging.FromContext(ctx).Warn("invalid MX target", "name", record.DNSName, "target", target, "error", err)
		}
	}

	return domain

}

// recordTarget returns the external-dns target for a Domeneshop record.
// MX targets are "<priority> <host>"; everything else is the record data.
// CNAME and MX hostnames are expanded to FQDNs without trailing dot: Domeneshop
// returns absolute ones with a dot and relative ones (created in the console) as
// written, e.g. "mail" for mail.<zone>.
func recordTarget(r domeneshop.DNSRecord, zone string) string {
	switch r.Type {
	case "MX":
		return fmt.Sprintf("%d %s", r.Priority, domeneshop.ExpandHostname(r.Data, zone))
	case "CNAME":
		return domeneshop.ExpandHostname(r.Data, zone)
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
