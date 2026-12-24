package t2s

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"t2s/internal/config"
	"t2s/internal/dns"
	"t2s/internal/tun"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func writeFakeCommand(t *testing.T, name, body string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatalf("write fake %s: %v", name, err)
	}
	t.Setenv("PATH", dir)
	return dir
}

func TestGetIproParsesDefaultRoute(t *testing.T) {
	writeFakeCommand(t, "ip", `echo "default via 192.168.1.1 dev eth0 metric 100"`)

	ipro, err := getIpro(512, testLogger())
	if err != nil {
		t.Fatalf("getIpro() error = %v", err)
	}
	if ipro.defgate.address != "192.168.1.1" {
		t.Errorf("gateway address = %q, want 192.168.1.1", ipro.defgate.address)
	}
	if ipro.defgate.device != "eth0" {
		t.Errorf("gateway device = %q, want eth0", ipro.defgate.device)
	}
	if !ipro.metricExists {
		t.Error("metricExists = false, want true")
	}
	if ipro.metric != 50 {
		t.Errorf("metric = %d, want adjusted 50", ipro.metric)
	}
}

func TestGetIproWithoutMetric(t *testing.T) {
	writeFakeCommand(t, "ip", `echo "default via 10.0.0.1 dev wlan0"`)

	ipro, err := getIpro(512, testLogger())
	if err != nil {
		t.Fatalf("getIpro() error = %v", err)
	}
	if ipro.metricExists {
		t.Error("metricExists = true, want false")
	}
	if ipro.metric != 512 {
		t.Errorf("metric = %d, want 512", ipro.metric)
	}
}

func TestGetIproInvalidOutput(t *testing.T) {
	writeFakeCommand(t, "ip", `echo "default"`)

	if _, err := getIpro(512, testLogger()); err == nil {
		t.Fatal("getIpro() error = nil, want error for short route line")
	}
}

func TestGetIproAllowsOnLinkDefaultRoute(t *testing.T) {
	writeFakeCommand(t, "ip", `echo "default dev eth0"`)

	ipro, err := getIpro(512, testLogger())
	if err != nil {
		t.Fatalf("getIpro() error = %v", err)
	}
	if ipro.defgate.device != "eth0" || ipro.defgate.address != "" {
		t.Fatalf("gateway = %+v, want device eth0 without via", ipro.defgate)
	}
	if ipro.metric != 512 {
		t.Errorf("metric = %d, want 512", ipro.metric)
	}
}

func TestGetDefaultGatewayAllowsOnLinkRoute(t *testing.T) {
	g, err := getDefaultGateway(strings.Fields("default dev eth0"))
	if err != nil {
		t.Fatalf("getDefaultGateway() error = %v", err)
	}
	if g.device != "eth0" || g.address != "" {
		t.Fatalf("gateway = %+v, want device eth0 without via", g)
	}
	if got := strings.Join(g.endpointArgs(), " "); got != "dev eth0" {
		t.Fatalf("endpointArgs() = %q, want %q", got, "dev eth0")
	}
	if _, err := getDefaultGateway(strings.Fields("default via 10.0.0.1")); err == nil {
		t.Fatal("want error when gateway device is missing")
	}
}

func TestGatewayEndpointArgs(t *testing.T) {
	g := gateway{device: "eth0", address: "192.168.1.1"}
	if got := strings.Join(g.endpointArgs(), " "); got != "via 192.168.1.1 dev eth0" {
		t.Fatalf("endpointArgs() = %q", got)
	}
}

func TestGetMetricKeepsLargerExistingMetric(t *testing.T) {
	metric, exists := getMetric(strings.Fields("default via 10.0.0.1 dev eth0 metric 1000"), 512, testLogger())
	if !exists || metric != 512 {
		t.Fatalf("getMetric() = (%d, %v), want (512, true)", metric, exists)
	}
}

func TestGetMetricNeverReturnsZero(t *testing.T) {
	metric, exists := getMetric(strings.Fields("default via 10.0.0.1 dev eth0 metric 1"), 512, testLogger())
	if !exists || metric != 1 {
		t.Fatalf("getMetric() = (%d, %v), want (1, true)", metric, exists)
	}
}

func TestCustomRouteErrorIncludesRoute(t *testing.T) {
	writeFakeCommand(t, "ip", `echo "unexpected failure" >&2; exit 1`)
	route := "10.0.0.0/8 via 192.168.0.1 dev eth0"
	tunnel := &Tunnel{routes: []string{route}, logger: testLogger()}

	err := tunnel.customRouteFunc("add")
	if err == nil {
		t.Fatal("customRouteFunc() error = nil, want error")
	}
	if !strings.Contains(err.Error(), route) {
		t.Fatalf("error = %q, want route %q", err, route)
	}
	if !strings.Contains(err.Error(), "unexpected failure") {
		t.Fatalf("error = %q, want command output", err)
	}
}

func TestCustomRouteDeleteIgnoresMissingRoute(t *testing.T) {
	writeFakeCommand(t, "ip", `echo "$*" >> "$LOG_FILE"
echo "RTNETLINK answers: No such process" >&2
exit 2`)
	logPath := filepath.Join(t.TempDir(), "ip.log")
	t.Setenv("LOG_FILE", logPath)
	tunnel := &Tunnel{
		routes: []string{"10.0.0.0/8 via 192.168.0.1 dev eth0"},
		logger: testLogger(),
	}

	if err := tunnel.customRouteFunc("del"); err != nil {
		t.Fatalf("customRouteFunc(del) error = %v", err)
	}
	logged, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read command log: %v", err)
	}
	if !strings.Contains(string(logged), "ro del 10.0.0.0/8 via 192.168.0.1 dev eth0") {
		t.Fatalf("logged command = %q", logged)
	}
}

type fakeBackend struct {
	device  string
	host    string
	route   tun.Route
	stopN   int
	stopErr error
}

func (f *fakeBackend) Run(context.Context) <-chan error { return make(chan error) }
func (f *fakeBackend) Stop() error                      { f.stopN++; return f.stopErr }
func (f *fakeBackend) Device() string                   { return f.device }
func (f *fakeBackend) Host() string                     { return f.host }
func (f *fakeBackend) Route() tun.Route {
	if f.route.Address == "" {
		return tun.Route{Address: "100.64.255.2/32"}
	}
	return f.route
}

func TestShutdownCleansRoutesAfterTunStopTimeout(t *testing.T) {
	writeFakeCommand(t, "ip", `echo "$*" >> "$LOG_FILE"`)
	logPath := filepath.Join(t.TempDir(), "ip.log")
	t.Setenv("LOG_FILE", logPath)
	svc, err := dns.New(config.DNS{Listen: "127.0.0.1"}, testLogger())
	if err != nil {
		t.Fatalf("dns.New() error = %v", err)
	}
	backend := &fakeBackend{device: "tun0", stopErr: context.DeadlineExceeded}
	tunnel := &Tunnel{
		tun:     backend,
		dns:     svc,
		ipro:    &ipro{metric: 512},
		exclude: []string{"10.0.0.0/8"},
		logger:  testLogger(),
	}

	if err := tunnel.shutdown(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shutdown() = %v, want deadline exceeded", err)
	}
	logged, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read command log: %v", err)
	}
	for _, want := range []string{
		"ro del 10.0.0.0/8",
		"ro del default dev tun0 proto static metric 512",
	} {
		if !strings.Contains(string(logged), want+"\n") {
			t.Errorf("command log = %q, want line %q", logged, want)
		}
	}
}

func TestSetDefaultRouteUsesBackendRoute(t *testing.T) {
	tests := []struct {
		name  string
		route tun.Route
		want  []string
	}{
		{
			name:  "tun2socks default",
			route: tun.Route{Address: "100.64.255.2/32"},
			want: []string{
				"link set tun0 up",
				"addr add 100.64.255.2/32 dev tun0",
				"route add default dev tun0 proto static metric 512",
			},
		},
		{
			name: "point-to-point",
			route: tun.Route{
				Address: "100.64.255.1/32",
				Peer:    "100.64.255.2/32",
				Gateway: "100.64.255.2",
			},
			want: []string{
				"link set tun0 up",
				"addr add 100.64.255.1/32 peer 100.64.255.2/32 dev tun0",
				"route add default via 100.64.255.2 dev tun0 proto static metric 512",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			writeFakeCommand(t, "ip", `echo "$*" >> "$LOG_FILE"`)
			logPath := filepath.Join(t.TempDir(), "ip.log")
			t.Setenv("LOG_FILE", logPath)
			tunnel := &Tunnel{
				tun:    &fakeBackend{device: "tun0", route: tt.route},
				ipro:   &ipro{metricExists: true, metric: 512},
				logger: testLogger(),
			}
			if err := tunnel.setDefaultRoute(); err != nil {
				t.Fatalf("setDefaultRoute() error = %v", err)
			}
			logged, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatalf("read command log: %v", err)
			}
			for _, line := range tt.want {
				if !strings.Contains(string(logged), line+"\n") {
					t.Errorf("command log = %q, want line %q", logged, line)
				}
			}
		})
	}
}

func TestDeleteRoutesJoinsAllErrors(t *testing.T) {
	writeFakeCommand(t, "ip", `echo "boom" >&2; exit 1`)
	svc, err := dns.New(config.DNS{Listen: "127.0.0.1"}, testLogger())
	if err != nil {
		t.Fatalf("dns.New() error = %v", err)
	}
	tunnel := &Tunnel{
		tun:     &fakeBackend{device: "tun0", host: "203.0.113.5"},
		dns:     svc,
		exclude: []string{"10.0.0.0/8", "172.16.0.0/12"},
		logger:  testLogger(),
	}

	err = tunnel.deleteRoutes()
	if err == nil {
		t.Fatal("deleteRoutes() error = nil, want error")
	}
	msg := err.Error()
	for _, want := range []string{"10.0.0.0/8", "172.16.0.0/12", "203.0.113.5"} {
		if !strings.Contains(msg, want) {
			t.Errorf("deleteRoutes() error = %q, want substring %q", msg, want)
		}
	}
}
