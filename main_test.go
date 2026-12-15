package main

import (
	"net/http"
	"testing"
	"time"
)

func TestParseCacheTTL(t *testing.T) {
	def := time.Hour
	tests := []struct {
		in      string
		want    time.Duration
		wantErr bool
	}{
		{"", def, false},
		{"  ", def, false},
		{"3600", time.Hour, false},
		{"60", time.Minute, false},
		{"0", 0, false},
		{"30m", 30 * time.Minute, false},
		{"1h", time.Hour, false},
		{"-5", 0, true},
		{"-5m", 0, true},
		{"soon", 0, true},
	}
	for _, tt := range tests {
		got, err := parseDuration(tt.in, def)
		if (err != nil) != tt.wantErr || got != tt.want {
			t.Errorf("%q: got (%v, %v), want (%v, err=%v)", tt.in, got, err, tt.want, tt.wantErr)
		}
	}
}

func TestNewServerTimeouts(t *testing.T) {
	s := newServer(":0", http.NotFoundHandler(), 5*time.Second, 7*time.Second)
	if s.ReadTimeout != 5*time.Second || s.ReadHeaderTimeout != 5*time.Second {
		t.Errorf("read timeouts = %v/%v, want 5s", s.ReadTimeout, s.ReadHeaderTimeout)
	}
	if s.WriteTimeout != 7*time.Second {
		t.Errorf("write timeout = %v, want 7s", s.WriteTimeout)
	}
	if s.IdleTimeout == 0 {
		t.Error("idle timeout not set")
	}
}
