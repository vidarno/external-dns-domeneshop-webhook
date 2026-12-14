package logging

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
)

func TestNewLevelsAndFormats(t *testing.T) {
	var buf bytes.Buffer
	l, err := New(&buf, "warn", "json")
	if err != nil {
		t.Fatal(err)
	}
	l.Info("hidden")
	l.Warn("shown", "k", "v")
	out := buf.String()
	if strings.Contains(out, "hidden") || !strings.Contains(out, `"msg":"shown"`) || !strings.Contains(out, `"k":"v"`) {
		t.Errorf("unexpected output %q", out)
	}
	if _, err := New(&buf, "loud", ""); err == nil {
		t.Error("expected error for invalid level")
	}
	if _, err := New(&buf, "", "xml"); err == nil {
		t.Error("expected error for invalid format")
	}
	if _, err := New(&buf, "", ""); err != nil {
		t.Errorf("defaults should be valid: %v", err)
	}
}

func TestContextLogger(t *testing.T) {
	if FromContext(context.Background()) != slog.Default() {
		t.Error("expected default logger without one in context")
	}
	var buf bytes.Buffer
	l, _ := New(&buf, "debug", "text")
	l = l.With("request_id", "abc")
	FromContext(WithContext(context.Background(), l)).Debug("hello")
	if !strings.Contains(buf.String(), "request_id=abc") {
		t.Errorf("request id missing: %q", buf.String())
	}
}
