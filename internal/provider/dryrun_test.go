package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	domeneshop "github.com/vidarno/external-dns-domeneshop-webhook/internal/client"
	"sigs.k8s.io/external-dns/endpoint"
	"sigs.k8s.io/external-dns/plan"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// newCountingProvider returns a provider whose API traffic is answered in
// memory (the client uses http.DefaultTransport, which the test swaps out), and
// a function listing every request that was not a read.
func newCountingProvider(t *testing.T) (*Provider, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var writes []string
	existing := []domeneshop.DNSRecord{
		{ID: 1, Host: "www", Type: "A", Data: "1.1.1.1", TTL: 300},
		{ID: 2, Host: "mail", Type: "MX", Data: "mx.example.com.", TTL: 300, Priority: 10},
	}
	respond := func(v any) (*http.Response, error) {
		b, _ := json.Marshal(v)
		return &http.Response{StatusCode: 200, Status: "200 OK", Body: io.NopCloser(bytes.NewReader(b))}, nil
	}
	orig := http.DefaultTransport
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet {
			mu.Lock()
			writes = append(writes, r.Method+" "+r.URL.Path)
			mu.Unlock()
			return respond(map[string]any{})
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/domains"):
			return respond(testDomains())
		case strings.HasSuffix(r.URL.Path, "/domains/1/dns"):
			return respond(existing)
		}
		return respond([]any{})
	})
	t.Cleanup(func() { http.DefaultTransport = orig })

	p := NewProvider("token", "secret")
	p.domeneshopClient.BaseURL = "http://fake"
	return p, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), writes...)
	}
}

func applyChanges(t *testing.T, p *Provider, c plan.Changes) string {
	t.Helper()
	b, _ := json.Marshal(c)
	return p.ApplyChanges(context.Background(), io.NopCloser(bytes.NewReader(b)))
}

func sampleChanges() plan.Changes {
	return plan.Changes{
		Create:    []*endpoint.Endpoint{endpoint.NewEndpointWithTTL("new.example.com", "A", 300, "2.2.2.2")},
		UpdateOld: []*endpoint.Endpoint{endpoint.NewEndpointWithTTL("www.example.com", "A", 300, "1.1.1.1")},
		UpdateNew: []*endpoint.Endpoint{endpoint.NewEndpointWithTTL("www.example.com", "A", 600, "1.1.1.1")},
		Delete:    []*endpoint.Endpoint{endpoint.NewEndpointWithTTL("mail.example.com", "MX", 300, "10 mx.example.com")},
	}
}

func TestDryRunMakesNoWrites(t *testing.T) {
	p, writes := newCountingProvider(t)
	p.SetDryRun(true)
	if res := applyChanges(t, p, sampleChanges()); res != "StatusNoContent" {
		t.Fatalf("got %s", res)
	}
	if w := writes(); len(w) != 0 {
		t.Errorf("dry run made write requests: %v", w)
	}
}

// Guards the test above: the same changes must write when dry run is off.
func TestWithoutDryRunWrites(t *testing.T) {
	p, writes := newCountingProvider(t)
	if res := applyChanges(t, p, sampleChanges()); res != "StatusNoContent" {
		t.Fatalf("got %s", res)
	}
	// create (POST), in-place update (PUT) and delete (DELETE)
	if w := writes(); len(w) != 3 {
		t.Errorf("expected 3 write requests, got %v", w)
	}
}

func TestDryRunStillReadsRecords(t *testing.T) {
	p, _ := newCountingProvider(t)
	p.SetDryRun(true)
	eps, err := p.Records(context.Background())
	if err != nil || len(eps) != 2 {
		t.Fatalf("got %v, %v", eps, err)
	}
}
