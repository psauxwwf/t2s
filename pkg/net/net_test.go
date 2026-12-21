package net

import (
	"strings"
	"testing"
)

func TestGetDomain(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"1.3.3.7", "1.3.3.7"},
		{"1.3.3.7:1080", "1.3.3.7"},
		{"https://chisel.domain.xyz", "chisel.domain.xyz"},
		{"https://1.1.1.1/dns-query", "1.1.1.1"},
		{"udp://8.8.8.8:53", "8.8.8.8"},
		{"socks5h://user:pass@1.3.3.7:1080", "1.3.3.7"},
		{"example.com", "example.com"},
		{"http://", ""},
		{"://", ""},
		{"", ""},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			if got := GetDomain(tt.input); got != tt.want {
				t.Fatalf("GetDomain(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestToIP(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"1.1.1.1:53", "1.1.1.1"},
		{"1.1.1.1", "1.1.1.1"},
		{"[2001:db8::1]:53", "2001:db8::1"},
		{"2001:db8::1", "2001:db8::1"},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			if got := ToIP(tt.input); got != tt.want {
				t.Fatalf("ToIP(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestResolveIPLiteral(t *testing.T) {
	got, err := ResolveIP("192.0.2.1")
	if err != nil {
		t.Fatalf("ResolveIP() error = %v", err)
	}
	if got != "192.0.2.1" {
		t.Fatalf("ResolveIP() = %q, want 192.0.2.1", got)
	}
}

func TestResolveHostLiteralURL(t *testing.T) {
	got, err := ResolveHost("udp://192.0.2.10:53")
	if err != nil {
		t.Fatalf("ResolveHost() error = %v", err)
	}
	if got != "192.0.2.10" {
		t.Fatalf("ResolveHost() = %q, want 192.0.2.10", got)
	}
}

func TestResolveHostInvalid(t *testing.T) {
	if _, err := ResolveHost("://"); err == nil {
		t.Fatal("ResolveHost(\"://\") error = nil, want error")
	}
	if _, err := ResolveHost(" "); err == nil || !strings.Contains(err.Error(), "cannot determine host") {
		t.Fatalf("ResolveHost(\" \") error = %v, want cannot determine host", err)
	}
}

func TestRandomPort(t *testing.T) {
	port, err := RandomPort()
	if err != nil {
		t.Fatalf("RandomPort() error = %v", err)
	}
	if port <= 0 || port > 65535 {
		t.Fatalf("RandomPort() = %d, want 1..65535", port)
	}
}
