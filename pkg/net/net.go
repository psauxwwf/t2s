// Package net provides small network helpers used by configuration and routing.
package net

import (
	"fmt"
	"net"
	"net/url"
	"strings"
)

// RandomPort returns a free TCP port bound on the loopback interface. The
// listener is closed before the port is returned, so the port is not reserved.
func RandomPort() (int, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("listen random port: %w", err)
	}
	defer listener.Close()

	addr, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		return 0, fmt.Errorf("unexpected listener address type %T", listener.Addr())
	}
	return addr.Port, nil
}

// ResolveHost resolves the host from link (a URL or bare host[:port]) to an IP
// address. An error is returned when the host cannot be determined or resolved.
func ResolveHost(link string) (string, error) {
	hostname := GetDomain(link)
	if hostname == "" {
		return "", fmt.Errorf("cannot determine host from %q", link)
	}
	return ResolveIP(hostname)
}

// ResolveIP returns hostname unchanged when it is already an IP address,
// otherwise it resolves the first address returned by the system resolver.
func ResolveIP(hostname string) (string, error) {
	if net.ParseIP(hostname) != nil {
		return hostname, nil
	}

	ips, err := net.LookupIP(hostname)
	if err != nil {
		return "", fmt.Errorf("lookup %s: %w", hostname, err)
	}
	if len(ips) == 0 {
		return "", fmt.Errorf("lookup %s: no addresses", hostname)
	}
	return ips[0].String(), nil
}

// GetDomain returns the host part of a URL or bare host[:port] string. It
// returns an empty string when the input has no host.
func GetDomain(link string) string {
	link = strings.TrimSpace(link)
	if link == "" {
		return ""
	}
	if ip := net.ParseIP(link); ip != nil {
		return ip.String()
	}

	if strings.Contains(link, "://") {
		u, err := url.Parse(link)
		if err != nil {
			return ""
		}
		return u.Hostname()
	}

	if h, _, err := net.SplitHostPort(link); err == nil {
		return strings.Trim(h, "[]")
	}
	return link
}

// ToIP strips a port from address when present and returns the host part. It
// returns address unchanged when it cannot be split.
func ToIP(address string) string {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return address
	}
	return host
}
