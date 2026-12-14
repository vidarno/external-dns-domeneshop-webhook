package webhook

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vidarno/external-dns-domeneshop-webhook/internal/logging"
	domeneshopProvider "github.com/vidarno/external-dns-domeneshop-webhook/internal/provider"
)

func jsonLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if l == "" {
			continue
		}
		m := map[string]any{}
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("not JSON: %q", l)
		}
		out = append(out, m)
	}
	return out
}

func TestRequestLoggingAddsRequestScopedFields(t *testing.T) {
	var buf bytes.Buffer
	logger, _ := logging.New(&buf, "debug", "json")
	base := logging.WithContext(httptest.NewRequest("POST", "/adjustendpoints", nil).Context(), logger)

	wh := NewWithProvider(domeneshopProvider.NewProvider("t", "s"))
	h := WithRequestLogging(http.HandlerFunc(wh.AdjustEndpoints))

	req := httptest.NewRequest("POST", "/adjustendpoints", strings.NewReader(`[{"dnsName":"a.example.com","recordType":"A","targets":["1.2.3.4"],"recordTTL":30}]`)).WithContext(base)
	req.Header.Set("X-Request-Id", "req-123")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}

	lines := jsonLines(t, &buf)
	if len(lines) < 2 {
		t.Fatalf("expected provider and request lines, got %d: %s", len(lines), buf.String())
	}
	for _, l := range lines {
		if l["request_id"] != "req-123" || l["method"] != "POST" || l["path"] != "/adjustendpoints" {
			t.Errorf("missing request fields in %v", l)
		}
	}
	last := lines[len(lines)-1]
	if last["msg"] != "request handled" || last["status"] != float64(200) {
		t.Errorf("unexpected final line %v", last)
	}
	if !strings.Contains(buf.String(), "raised TTL") {
		t.Errorf("provider did not log through the request context: %s", buf.String())
	}
}

func TestRequestLoggingGeneratesIDAndRecordsStatus(t *testing.T) {
	var buf bytes.Buffer
	logger, _ := logging.New(&buf, "info", "json")
	h := WithRequestLogging(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	req := httptest.NewRequest("GET", "/x", nil)
	req = req.WithContext(logging.WithContext(req.Context(), logger))
	h.ServeHTTP(httptest.NewRecorder(), req)
	l := jsonLines(t, &buf)[0]
	if id, _ := l["request_id"].(string); len(id) != 16 || l["status"] != float64(http.StatusTeapot) {
		t.Errorf("unexpected line %v", l)
	}
}
