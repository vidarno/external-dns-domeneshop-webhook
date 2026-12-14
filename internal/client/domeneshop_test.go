package client

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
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
	recs, err := c.GetRecords(1)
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
	if !c.CreateRecord("example.com", DNSRecord{Host: "@", Type: "MX", Data: "mx.example.com", TTL: 3600, Priority: 0}) {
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
		{ID: 5, Host: "@", Type: "MX", Data: "mx.example.com", Priority: 10},
		{ID: 6, Host: "@", Type: "MX", Data: "mx.example.com", Priority: 20},
	}, &calls)
	err := c.DeleteRecord("example.com", DNSRecord{Host: "@", Type: "MX", Data: "mx.example.com", Priority: 20})
	if err != nil {
		t.Fatal(err)
	}
	if got := lastCall(t, calls); got.method != "DELETE" || got.path != "/domains/1/dns/6" {
		t.Errorf("unexpected call %+v", got)
	}
	// Domeneshop stores MX hosts with a trailing dot, external-dns does not send one
	calls = nil
	c = newFakeClient([]DNSRecord{{ID: 7, Host: "@", Type: "MX", Data: "mx.example.com.", Priority: 10}}, &calls)
	if err := c.DeleteRecord("example.com", DNSRecord{Host: "@", Type: "MX", Data: "mx.example.com", Priority: 10}); err != nil {
		t.Fatal(err)
	}
	if got := lastCall(t, calls); got.path != "/domains/1/dns/7" {
		t.Errorf("unexpected call %+v", got)
	}
	if err := c.DeleteRecord("example.com", DNSRecord{Host: "@", Type: "MX", Data: "mx.example.com", Priority: 30}); err == nil {
		t.Error("expected error for missing priority")
	}
}

func TestUpdateMXRecord(t *testing.T) {
	var calls []call
	c := newFakeClient([]DNSRecord{{ID: 5, Host: "@", Type: "MX", Data: "mx.example.com", Priority: 10}}, &calls)
	ok := c.UpdateRecord("example.com",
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
	c.CreateRecord("example.com", DNSRecord{Host: "www", Type: "A", Data: "1.2.3.4", TTL: 300})
	if strings.Contains(lastCall(t, calls).body, "priority") {
		t.Errorf("unexpected priority in %s", lastCall(t, calls).body)
	}
}
