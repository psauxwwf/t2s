// Command target is a tiny HTTP and DNS server used by the t2s e2e tests.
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
	"time"

	"github.com/miekg/dns"
)

const dohMediaType = "application/dns-message"

func main() {
	certFile := flag.String("cert", "", "TLS certificate file for DoT and DoH")
	keyFile := flag.String("key", "", "TLS private key file for DoT and DoH")
	flag.Parse()

	go serveDNS(":5353", "tcp", net.IPv4(203, 0, 113, 53).To4(), nil)
	go serveDNS(":5354", "tcp", net.IPv4(198, 51, 100, 54).To4(), nil)
	go serveDNS(":5355", "udp", net.IPv4(203, 0, 113, 55).To4(), nil)

	go serveEcho(":9090")

	if *certFile != "" || *keyFile != "" {
		if *certFile == "" || *keyFile == "" {
			fmt.Fprintln(os.Stderr, "-cert and -key must be set together")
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
		go serveDNS(":8853", "tcp-tls", net.IPv4(203, 0, 113, 85).To4(), tlsConfig)
		go serveDoH(":8443", net.IPv4(203, 0, 113, 44).To4(), tlsConfig)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			host = r.RemoteAddr
		}
		fmt.Fprintf(w, "ok %s\n", host)
	})
	if err := http.ListenAndServe(":8080", mux); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func serveEcho(addr string) {
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "echo listen %s: %v\n", addr, err)
		os.Exit(1)
	}
	for {
		conn, err := listener.Accept()
		if err != nil {
			continue
		}
		go func(conn net.Conn) {
			defer conn.Close()
			buf := make([]byte, 32*1024)
			for {
				n, readErr := conn.Read(buf)
				if n > 0 {
					if _, writeErr := conn.Write(buf[:n]); writeErr != nil {
						return
					}
				}
				if readErr != nil {
					return
				}
			}
		}(conn)
	}
}

func answer(msg *dns.Msg, answer net.IP) *dns.Msg {
	resp := new(dns.Msg)
	resp.SetReply(msg)
	for _, q := range msg.Question {
		if q.Qtype != dns.TypeA {
			continue
		}
		resp.Answer = append(resp.Answer, &dns.A{
			Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
			A:   answer,
		})
	}
	return resp
}

func serveDNS(addr, network string, answerIP net.IP, tlsConfig *tls.Config) {
	handler := dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
		_ = w.WriteMsg(answer(r, answerIP))
	})
	server := &dns.Server{Addr: addr, Net: network, TLSConfig: tlsConfig, Handler: handler}
	if err := server.ListenAndServe(); err != nil {
		fmt.Fprintf(os.Stderr, "dns %s %s: %v\n", network, addr, err)
		os.Exit(1)
	}
}

func serveDoH(addr string, answerIP net.IP, tlsConfig *tls.Config) {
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
		body, err := answer(req, answerIP).Pack()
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
		fmt.Fprintf(os.Stderr, "doh listen %s: %v\n", addr, err)
		os.Exit(1)
	}
	server := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		TLSConfig:         tlsConfig,
	}
	if err := server.ServeTLS(listener, "", ""); err != nil && err != http.ErrServerClosed {
		fmt.Fprintf(os.Stderr, "doh serve %s: %v\n", addr, err)
		os.Exit(1)
	}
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
