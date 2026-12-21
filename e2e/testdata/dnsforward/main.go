// Command dnsforward is a small DoT/DoH-to-UDP forwarder used to test the
// DNSTT DoT and DoH resolver transports.
package main

import (
	"crypto/tls"
	"encoding/base64"
	"flag"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"
)

const dohMediaType = "application/dns-message"

func main() {
	upstream := flag.String("upstream", "", "UDP DNS upstream address")
	certFile := flag.String("cert", "", "TLS certificate file")
	keyFile := flag.String("key", "", "TLS private key file")
	dotAddr := flag.String("dot", ":8853", "DoT listen address")
	dohAddr := flag.String("doh", ":8443", "DoH listen address")
	flag.Parse()

	if *upstream == "" || *certFile == "" || *keyFile == "" {
		fmt.Fprintln(os.Stderr, "-upstream, -cert, and -key are required")
		os.Exit(2)
	}

	cert, err := tls.LoadX509KeyPair(*certFile, *keyFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load TLS certificate: %v\n", err)
		os.Exit(1)
	}
	tlsConfig := &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	}

	go serveDoT(*dotAddr, *upstream, tlsConfig)
	if err := serveDoH(*dohAddr, *upstream, tlsConfig); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func exchange(req *dns.Msg, upstream string) (*dns.Msg, error) {
	client := &dns.Client{Net: "udp", Timeout: 5 * time.Second}
	resp, _, err := client.Exchange(req, upstream)
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, fmt.Errorf("empty DNS response")
	}
	return resp, nil
}

func forward(w dns.ResponseWriter, r *dns.Msg, upstream string) {
	resp, err := exchange(r, upstream)
	if err != nil {
		fmt.Fprintf(os.Stderr, "forward error: %v\n", err)
		failed := new(dns.Msg)
		failed.SetRcode(r, dns.RcodeServerFailure)
		_ = w.WriteMsg(failed)
		return
	}
	if err := w.WriteMsg(resp); err != nil {
		fmt.Fprintf(os.Stderr, "write error: %v\n", err)
	}
}

type lockedResponseWriter struct {
	dns.ResponseWriter
	mu *sync.Mutex
}

func (w lockedResponseWriter) WriteMsg(msg *dns.Msg) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.ResponseWriter.WriteMsg(msg)
}

func serveDoT(addr, upstream string, tlsConfig *tls.Config) {
	// dnstt holds responses for up to a second while waiting for downstream
	// packets, so handle pipelined DoT queries concurrently.
	var writeMu sync.Mutex
	server := &dns.Server{
		Addr:      addr,
		Net:       "tcp-tls",
		TLSConfig: tlsConfig,
		Handler: dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
			go forward(lockedResponseWriter{w, &writeMu}, r, upstream)
		}),
	}
	if err := server.ListenAndServe(); err != nil {
		fmt.Fprintf(os.Stderr, "dot listen %s: %v\n", addr, err)
		os.Exit(1)
	}
}

func serveDoH(addr, upstream string, tlsConfig *tls.Config) error {
	mux := http.NewServeMux()
	mux.HandleFunc("/dns-query", func(w http.ResponseWriter, r *http.Request) {
		payload, ok := readDoHPayload(w, r)
		if !ok {
			return
		}
		req := new(dns.Msg)
		if err := req.Unpack(payload); err != nil {
			http.Error(w, "invalid dns message", http.StatusBadRequest)
			return
		}
		resp, err := exchange(req, upstream)
		if err != nil {
			fmt.Fprintf(os.Stderr, "doh forward error: %v\n", err)
			http.Error(w, "dns exchange failed", http.StatusBadGateway)
			return
		}
		body, err := resp.Pack()
		if err != nil {
			http.Error(w, "pack dns response", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", dohMediaType)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	})

	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("doh listen %s: %w", addr, err)
	}
	server := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		TLSConfig:         tlsConfig,
	}
	err = server.ServeTLS(listener, "", "")
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}

func readDoHPayload(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	switch r.Method {
	case http.MethodGet:
		raw := r.URL.Query().Get("dns")
		if raw == "" {
			http.Error(w, "missing dns query parameter", http.StatusBadRequest)
			return nil, false
		}
		payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(raw, "="))
		if err != nil {
			http.Error(w, "invalid dns query parameter", http.StatusBadRequest)
			return nil, false
		}
		return payload, true
	case http.MethodPost:
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != dohMediaType {
			http.Error(w, "unsupported content type", http.StatusUnsupportedMediaType)
			return nil, false
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 65536))
		if err != nil {
			http.Error(w, "read request body", http.StatusBadRequest)
			return nil, false
		}
		return body, true
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return nil, false
	}
}
