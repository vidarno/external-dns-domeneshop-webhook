package main

import (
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
		got, err := parseCacheTTL(tt.in, def)
		if (err != nil) != tt.wantErr || got != tt.want {
			t.Errorf("%q: got (%v, %v), want (%v, err=%v)", tt.in, got, err, tt.want, tt.wantErr)
		}
	}
}
