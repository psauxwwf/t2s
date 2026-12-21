// Command dnsprobe queries a DNS server over UDP, TCP, DoT, or DoH and prints
// the returned A records. It is used by the t2s e2e tests.
package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/miekg/dns"
)

func main() {
	proto := flag.String("proto", "udp", "DNS transport: udp, tcp, dot, or doh")
	addr := flag.String("addr", "", "DNS server host:port")
	name := flag.String("name", "", "name to resolve")
	caFile := flag.String("ca", "", "CA certificate file for TLS verification")
	sni := flag.String("sni", "", "TLS server name / DoH Host")
	path := flag.String("path", "/dns-query", "DoH path")
	method := flag.String("method", "POST", "DoH method: GET or POST")
	flag.Parse()

	if *addr == "" || *name == "" {
		fmt.Fprintln(os.Stderr, "-addr and -name are required")
		os.Exit(2)
	}

	req := new(dns.Msg)
	req.SetQuestion(dns.Fqdn(*name), dns.TypeA)

	var resp *dns.Msg
	var err error
	switch *proto {
	case "udp", "tcp":
		client := &dns.Client{Net: *proto, Timeout: 5 * time.Second}
		resp, _, err = client.Exchange(req, *addr)
	case "dot":
		tlsConfig, tlsErr := makeTLSConfig(*caFile, *sni)
		if tlsErr != nil {
			fail(tlsErr)
		}
		client := &dns.Client{Net: "tcp-tls", Timeout: 5 * time.Second, TLSConfig: tlsConfig}
		resp, _, err = client.Exchange(req, *addr)
	case "doh":
		resp, err = queryDoH(req, *addr, *path, *method, *caFile, *sni)
	default:
		fail(fmt.Errorf("unsupported proto %q", *proto))
	}
	if err != nil {
		fail(err)
	}
	if resp == nil {
		fail(fmt.Errorf("empty DNS response"))
	}

	printed := false
	for _, rr := range resp.Answer {
		if a, ok := rr.(*dns.A); ok {
			fmt.Println(a.A)
			printed = true
		}
	}
	if !printed {
		fail(fmt.Errorf("no A records in response: %s", resp.String()))
	}
}

func makeTLSConfig(caFile, sni string) (*tls.Config, error) {
	tlsConfig := &tls.Config{
		ServerName: sni,
		MinVersion: tls.VersionTLS12,
	}
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("read CA: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("parse CA %s", caFile)
		}
		tlsConfig.RootCAs = pool
	}
	return tlsConfig, nil
}

func queryDoH(req *dns.Msg, addr, path, method, caFile, sni string) (*dns.Msg, error) {
	payload, err := req.Pack()
	if err != nil {
		return nil, fmt.Errorf("pack DNS query: %w", err)
	}
	url := "https://" + addr + path
	var body io.Reader
	switch method {
	case http.MethodGet:
		url += "?dns=" + base64.RawURLEncoding.EncodeToString(payload)
	case http.MethodPost:
		body = bytes.NewReader(payload)
	default:
		return nil, fmt.Errorf("unsupported DoH method %q", method)
	}
	httpReq, err := http.NewRequest(method, url, body)
	if err != nil {
		return nil, fmt.Errorf("create DoH request: %w", err)
	}
	httpReq.Header.Set("Accept", "application/dns-message")
	if method == http.MethodPost {
		httpReq.Header.Set("Content-Type", "application/dns-message")
	}
	if sni != "" {
		httpReq.Host = sni
	}
	tlsConfig, err := makeTLSConfig(caFile, sni)
	if err != nil {
		return nil, err
	}
	transport := &http.Transport{TLSClientConfig: tlsConfig, Proxy: nil}
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	httpResp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("DoH request: %w", err)
	}
	defer httpResp.Body.Close()
	if httpResp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(httpResp.Body, 512))
		return nil, fmt.Errorf("DoH status %s", httpResp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(httpResp.Body, 65536))
	if err != nil {
		return nil, fmt.Errorf("read DoH response: %w", err)
	}
	resp := new(dns.Msg)
	if err := resp.Unpack(data); err != nil {
		return nil, fmt.Errorf("unpack DoH response: %w", err)
	}
	return resp, nil
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
