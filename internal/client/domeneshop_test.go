package client

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type call struct {
	method, path, body string
}

// newFakeClient returns a client whose HTTP traffic is answered in memory.
func newFakeClient(records []DNSRecord, calls *[]call) *Client {
	c := NewClient("token", "secret")
	c.BaseURL = "http://fake"
	c.http = http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var body string
		if r.Body != nil {
			b, _ := io.ReadAll(r.Body)
			body = string(b)
		}
		*calls = append(*calls, call{r.Method, r.URL.Path, body})
		var out []byte
		switch {
		case r.Method == "GET" && r.URL.Path == "/domains":
			out = []byte(`[{"id":1,"domain":"example.com","services":{"dns":true}}]`)
		case r.Method == "GET" && r.URL.Path == "/domains/1/dns":
			out, _ = json.Marshal(records)
		default:
			out = []byte(`{}`)
		}
		return &http.Response{StatusCode: 200, Status: "200 OK", Body: io.NopCloser(strings.NewReader(string(out)))}, nil
	})}
	return c
}

func lastCall(t *testing.T, calls []call) call {
	t.Helper()
	if len(calls) == 0 {
		t.Fatal("no calls")
	}
	return calls[len(calls)-1]
}

func TestMXRecordDecodesIntegerPriority(t *testing.T) {
	var calls []call
	c := newFakeClient([]DNSRecord{{ID: 5, Host: "@", Type: "MX", Data: "mx.example.com", TTL: 3600, Priority: 10}}, &calls)
	recs, err := c.GetRecords(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].Priority != 10 {
		t.Fatalf("unexpected records %+v", recs)
	}
}

func TestPriorityDecodesStringAndInteger(t *testing.T) {
	var recs []DNSRecord
	in := `[{"id":1,"type":"MX","data":"a","priority":"10"},{"id":2,"type":"MX","data":"b","priority":20},{"id":3,"type":"A","data":"1.2.3.4"}]`
	if err := json.Unmarshal([]byte(in), &recs); err != nil {
		t.Fatal(err)
	}
	if recs[0].Priority != 10 || recs[1].Priority != 20 || recs[2].Priority != 0 {
		t.Errorf("unexpected priorities %+v", recs)
	}
	if err := json.Unmarshal([]byte(`[{"priority":"x"}]`), &recs); err == nil {
		t.Error("expected error for non-numeric priority")
	}
}

func TestCreateMXRecord(t *testing.T) {
	var calls []call
	c := newFakeClient(nil, &calls)
	// priority 0 is valid and must be sent
	if !c.CreateRecord(context.Background(), "example.com", DNSRecord{Host: "@", Type: "MX", Data: "mx.example.com", TTL: 3600, Priority: 0}) {
		t.Fatal("create failed")
	}
	got := lastCall(t, calls)
	if got.method != "POST" || got.path != "/domains/1/dns" {
		t.Fatalf("unexpected call %+v", got)
	}
	var m map[string]any
	_ = json.Unmarshal([]byte(got.body), &m)
	if m["type"] != "MX" || m["data"] != "mx.example.com" || m["priority"] != float64(0) {
		t.Errorf("unexpected body %s", got.body)
	}
}

func TestDeleteMXRecordMatchesPriority(t *testing.T) {
	var calls []call
	c := newFakeClient([]DNSRecord{
		{ID: 5, Host: "@", Type: "MX", Data: "mx.example.com.", Priority: 10},
		{ID: 6, Host: "@", Type: "MX", Data: "mx.example.com.", Priority: 20},
	}, &calls)
	err := c.DeleteRecord(context.Background(), "example.com", DNSRecord{Host: "@", Type: "MX", Data: "mx.example.com", Priority: 20})
	if err != nil {
		t.Fatal(err)
	}
	if got := lastCall(t, calls); got.method != "DELETE" || got.path != "/domains/1/dns/6" {
		t.Errorf("unexpected call %+v", got)
	}
	// Domeneshop stores MX hosts with a trailing dot, external-dns does not send one
	calls = nil
	c = newFakeClient([]DNSRecord{{ID: 7, Host: "@", Type: "MX", Data: "mx.example.com.", Priority: 10}}, &calls)
	if err := c.DeleteRecord(context.Background(), "example.com", DNSRecord{Host: "@", Type: "MX", Data: "mx.example.com", Priority: 10}); err != nil {
		t.Fatal(err)
	}
	if got := lastCall(t, calls); got.path != "/domains/1/dns/7" {
		t.Errorf("unexpected call %+v", got)
	}
	if err := c.DeleteRecord(context.Background(), "example.com", DNSRecord{Host: "@", Type: "MX", Data: "mx.example.com", Priority: 30}); err == nil {
		t.Error("expected error for missing priority")
	}
}

func TestUpdateMXRecord(t *testing.T) {
	var calls []call
	c := newFakeClient([]DNSRecord{{ID: 5, Host: "@", Type: "MX", Data: "mx.example.com.", Priority: 10}}, &calls)
	ok := c.UpdateRecord(context.Background(), "example.com",
		DNSRecord{Host: "@", Type: "MX", Data: "mx.example.com", Priority: 10},
		DNSRecord{Host: "@", Type: "MX", Data: "mx.example.com", TTL: 600, Priority: 5})
	if !ok {
		t.Fatal("update failed")
	}
	got := lastCall(t, calls)
	if got.method != "PUT" || got.path != "/domains/1/dns/5" {
		t.Fatalf("unexpected call %+v", got)
	}
	var m map[string]any
	_ = json.Unmarshal([]byte(got.body), &m)
	if m["type"] != "MX" || m["priority"] != float64(5) || m["ttl"] != float64(600) {
		t.Errorf("unexpected body %s", got.body)
	}
}

func TestSimpleRecordBodyHasNoPriority(t *testing.T) {
	var calls []call
	c := newFakeClient(nil, &calls)
	c.CreateRecord(context.Background(), "example.com", DNSRecord{Host: "www", Type: "A", Data: "1.2.3.4", TTL: 300})
	if strings.Contains(lastCall(t, calls).body, "priority") {
		t.Errorf("unexpected priority in %s", lastCall(t, calls).body)
	}
}

func countDomainCalls(calls []call) int {
	n := 0
	for _, c := range calls {
		if c.method == "GET" && c.path == "/domains" {
			n++
		}
	}
	return n
}

func TestDomainListIsCached(t *testing.T) {
	var calls []call
	c := newFakeClient(nil, &calls)
	clock := time.Now()
	c.now = func() time.Time { return clock }

	// Many lookups, including the ones every record change makes, cost one API call.
	for i := 0; i < 5; i++ {
		if _, err := c.GetDomains(context.Background()); err != nil {
			t.Fatal(err)
		}
		if _, err := c.GetDomainByName(context.Background(), "example.com"); err != nil {
			t.Fatal(err)
		}
		if !c.CreateRecord(context.Background(), "example.com", DNSRecord{Host: "a", Type: "A", Data: "1.2.3.4", TTL: 300}) {
			t.Fatal("create failed")
		}
	}
	if n := countDomainCalls(calls); n != 1 {
		t.Errorf("expected 1 /domains call, got %d", n)
	}

	// After the TTL it is fetched again, once.
	clock = clock.Add(DefaultDomainCacheTTL + time.Second)
	_, _ = c.GetDomains(context.Background())
	_, _ = c.GetDomains(context.Background())
	if n := countDomainCalls(calls); n != 2 {
		t.Errorf("expected 2 /domains calls after expiry, got %d", n)
	}
}

func TestDomainCacheDefaultIsOneHour(t *testing.T) {
	if NewClient("t", "s").domainCacheTTL != time.Hour {
		t.Error("default domain cache TTL must be 1h")
	}
}

func TestDomainCacheTTLZeroDisablesCache(t *testing.T) {
	var calls []call
	c := newFakeClient(nil, &calls)
	c.SetDomainCacheTTL(0)
	_, _ = c.GetDomains(context.Background())
	_, _ = c.GetDomains(context.Background())
	if n := countDomainCalls(calls); n != 2 {
		t.Errorf("expected 2 /domains calls with cache disabled, got %d", n)
	}
}

func TestStaleDomainListServedOnError(t *testing.T) {
	var calls []call
	c := newFakeClient(nil, &calls)
	clock := time.Now()
	c.now = func() time.Time { return clock }
	if _, err := c.GetDomains(context.Background()); err != nil {
		t.Fatal(err)
	}

	fail := true
	inner := c.http.Transport
	c.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if fail && r.URL.Path == "/domains" {
			return &http.Response{StatusCode: 500, Status: "500", Body: io.NopCloser(strings.NewReader("boom"))}, nil
		}
		return inner.RoundTrip(r)
	})

	clock = clock.Add(2 * time.Hour)
	domains, err := c.GetDomains(context.Background())
	if err != nil || len(domains) != 1 {
		t.Fatalf("expected stale list on API error, got %v, %v", domains, err)
	}

	// With nothing cached the error is returned.
	c2 := newFakeClient(nil, &calls)
	c2.http.Transport = c.http.Transport
	if _, err := c2.GetDomains(context.Background()); err == nil {
		t.Error("expected error without a cached list")
	}
}

func TestExpandHostname(t *testing.T) {
	for _, tc := range []struct{ data, want string }{
		{"x.example.no.", "x.example.no"}, // absolute, as stored by Domeneshop
		{"mail", "mail.example.com"},      // relative to the zone
		{"a.b", "a.b.example.com"},        // relative, several labels
		{"@", "example.com"},              // the zone itself
		{"mail.example.com.", "mail.example.com"},
		{"", ""},
	} {
		if got := ExpandHostname(tc.data, "example.com"); got != tc.want {
			t.Errorf("ExpandHostname(%q) = %q, want %q", tc.data, got, tc.want)
		}
	}
}

func TestCNAMEMatchIgnoresTrailingDot(t *testing.T) {
	stored := []DNSRecord{
		{ID: 8, Host: "www", Type: "CNAME", Data: "x.example.no.", TTL: 300},
		{ID: 9, Host: "rel", Type: "CNAME", Data: "target", TTL: 300}, // relative: target.example.com
	}

	var calls []call
	c := newFakeClient(stored, &calls)
	for _, data := range []string{"x.example.no", "x.example.no."} {
		calls = nil
		if err := c.DeleteRecord(context.Background(), "example.com", DNSRecord{Host: "www", Type: "CNAME", Data: data}); err != nil {
			t.Fatalf("delete with %q: %v", data, err)
		}
		if got := lastCall(t, calls); got.method != "DELETE" || got.path != "/domains/1/dns/8" {
			t.Errorf("unexpected call %+v", got)
		}
	}

	calls = nil
	if err := c.DeleteRecord(context.Background(), "example.com", DNSRecord{Host: "rel", Type: "CNAME", Data: "target.example.com"}); err != nil {
		t.Fatalf("delete relative: %v", err)
	}
	if got := lastCall(t, calls); got.path != "/domains/1/dns/9" {
		t.Errorf("unexpected call %+v", got)
	}

	// a desired target is absolute, so "target" must not match the relative "target"
	if err := c.DeleteRecord(context.Background(), "example.com", DNSRecord{Host: "rel", Type: "CNAME", Data: "target"}); err == nil {
		t.Error("expected no match for a different hostname")
	}

	calls = nil
	ok := c.UpdateRecord(context.Background(), "example.com",
		DNSRecord{Host: "www", Type: "CNAME", Data: "x.example.no"},
		DNSRecord{Host: "www", Type: "CNAME", Data: "y.example.no", TTL: 600})
	if !ok {
		t.Fatal("update failed")
	}
	got := lastCall(t, calls)
	var m map[string]any
	_ = json.Unmarshal([]byte(got.body), &m)
	if got.method != "PUT" || got.path != "/domains/1/dns/8" || m["data"] != "y.example.no" {
		t.Errorf("unexpected call %+v", got)
	}
}

// blockingClient returns a client whose transport never answers; it only returns
// when the request's context ends, like a hung connection.
func blockingClient() *Client {
	c := NewClient("token", "secret")
	c.BaseURL = "http://fake"
	c.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	return c
}

func TestDefaultAPITimeout(t *testing.T) {
	if got := NewClient("t", "s").http.Timeout; got != DefaultAPITimeout {
		t.Errorf("default timeout = %v, want %v", got, DefaultAPITimeout)
	}
}

func TestRequestTimesOut(t *testing.T) {
	c := blockingClient()
	c.SetTimeout(20 * time.Millisecond)
	start := time.Now()
	_, err := c.GetRecords(context.Background(), 1)
	if err == nil {
		t.Fatal("expected a timeout error")
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("request took %v, the timeout did not apply", time.Since(start))
	}
}

func TestRequestCancelledByContext(t *testing.T) {
	c := blockingClient()
	c.SetTimeout(0) // only the context can end the request
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := c.GetRecords(ctx, 1)
		done <- err
	}()
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected an error after cancel")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight request was not cancelled with its context")
	}
}

func countCalls(calls []call, method, path string) int {
	n := 0
	for _, c := range calls {
		if c.method == method && c.path == path {
			n++
		}
	}
	return n
}

func TestRecordCacheListsZoneOncePerBatch(t *testing.T) {
	var calls []call
	c := newFakeClient([]DNSRecord{
		{ID: 1, Host: "a", Type: "A", Data: "1.1.1.1", TTL: 300},
		{ID: 2, Host: "b", Type: "A", Data: "2.2.2.2", TTL: 300},
		{ID: 3, Host: "c", Type: "A", Data: "3.3.3.3", TTL: 300},
		{ID: 4, Host: "d", Type: "A", Data: "4.4.4.4", TTL: 300},
	}, &calls)
	ctx := WithRecordCache(context.Background())

	if !c.UpdateRecord(ctx, "example.com", DNSRecord{Host: "a", Type: "A", Data: "1.1.1.1"}, DNSRecord{Host: "a", Type: "A", Data: "9.9.9.9", TTL: 300}) {
		t.Fatal("update a failed")
	}
	if !c.UpdateRecord(ctx, "example.com", DNSRecord{Host: "b", Type: "A", Data: "2.2.2.2"}, DNSRecord{Host: "b", Type: "A", Data: "8.8.8.8", TTL: 300}) {
		t.Fatal("update b failed")
	}
	if err := c.DeleteRecord(ctx, "example.com", DNSRecord{Host: "c", Type: "A", Data: "3.3.3.3"}); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteRecord(ctx, "example.com", DNSRecord{Host: "d", Type: "A", Data: "4.4.4.4"}); err != nil {
		t.Fatal(err)
	}
	if n := countCalls(calls, "GET", "/domains/1/dns"); n != 1 {
		t.Errorf("record list calls = %d, want 1", n)
	}
	if countCalls(calls, "PUT", "/domains/1/dns/1") != 1 || countCalls(calls, "PUT", "/domains/1/dns/2") != 1 ||
		countCalls(calls, "DELETE", "/domains/1/dns/3") != 1 || countCalls(calls, "DELETE", "/domains/1/dns/4") != 1 {
		t.Errorf("unexpected writes: %+v", calls)
	}
}

func TestWithoutRecordCacheListsZoneEveryTime(t *testing.T) {
	var calls []call
	c := newFakeClient([]DNSRecord{
		{ID: 3, Host: "c", Type: "A", Data: "3.3.3.3"},
		{ID: 4, Host: "d", Type: "A", Data: "4.4.4.4"},
	}, &calls)
	c.DeleteRecord(context.Background(), "example.com", DNSRecord{Host: "c", Type: "A", Data: "3.3.3.3"})
	c.DeleteRecord(context.Background(), "example.com", DNSRecord{Host: "d", Type: "A", Data: "4.4.4.4"})
	if n := countCalls(calls, "GET", "/domains/1/dns"); n != 2 {
		t.Errorf("record list calls = %d, want 2", n)
	}
}

func TestRecordCacheStaysConsistent(t *testing.T) {
	var calls []call
	c := newFakeClient([]DNSRecord{{ID: 3, Host: "c", Type: "A", Data: "3.3.3.3"}}, &calls)
	ctx := WithRecordCache(context.Background())

	if err := c.DeleteRecord(ctx, "example.com", DNSRecord{Host: "c", Type: "A", Data: "3.3.3.3"}); err != nil {
		t.Fatal(err)
	}
	// Deleted within this call: the cached list must no longer contain it, and
	// no new listing is made to find out.
	if err := c.DeleteRecord(ctx, "example.com", DNSRecord{Host: "c", Type: "A", Data: "3.3.3.3"}); err == nil {
		t.Error("second delete of the same record should not find it")
	}
	if n := countCalls(calls, "GET", "/domains/1/dns"); n != 1 {
		t.Errorf("record list calls = %d, want 1", n)
	}
}

func TestRecordCacheSeesCreatedRecord(t *testing.T) {
	var calls []call
	c := newFakeClient(nil, &calls)
	// Answer POST with the new record's id, as the real API does.
	base := c.http.Transport
	c.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == "POST" {
			calls = append(calls, call{r.Method, r.URL.Path, ""})
			return &http.Response{StatusCode: 201, Status: "201 Created", Body: io.NopCloser(strings.NewReader(`{"id":77}`))}, nil
		}
		return base.RoundTrip(r)
	})
	ctx := WithRecordCache(context.Background())

	// Prime the cache with an empty zone, then create and delete the record.
	if err := c.DeleteRecord(ctx, "example.com", DNSRecord{Host: "x", Type: "A", Data: "1.2.3.4"}); err == nil {
		t.Fatal("expected not found")
	}
	if !c.CreateRecord(ctx, "example.com", DNSRecord{Host: "x", Type: "A", Data: "1.2.3.4", TTL: 300}) {
		t.Fatal("create failed")
	}
	if err := c.DeleteRecord(ctx, "example.com", DNSRecord{Host: "x", Type: "A", Data: "1.2.3.4"}); err != nil {
		t.Fatal(err)
	}
	if countCalls(calls, "DELETE", "/domains/1/dns/77") != 1 {
		t.Errorf("expected delete of new record 77: %+v", calls)
	}
	if n := countCalls(calls, "GET", "/domains/1/dns"); n != 1 {
		t.Errorf("record list calls = %d, want 1", n)
	}
}

func TestRecordCacheInvalidatedWhenCreateReturnsNoID(t *testing.T) {
	var calls []call
	c := newFakeClient(nil, &calls)
	ctx := WithRecordCache(context.Background())
	c.DeleteRecord(ctx, "example.com", DNSRecord{Host: "x", Type: "A", Data: "1.2.3.4"}) // primes cache
	c.CreateRecord(ctx, "example.com", DNSRecord{Host: "x", Type: "A", Data: "1.2.3.4", TTL: 300})
	c.DeleteRecord(ctx, "example.com", DNSRecord{Host: "x", Type: "A", Data: "1.2.3.4"})
	if n := countCalls(calls, "GET", "/domains/1/dns"); n != 2 {
		t.Errorf("record list calls = %d, want 2 (relisted after create without id)", n)
	}
}
