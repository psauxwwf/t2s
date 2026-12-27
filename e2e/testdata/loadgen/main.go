// Command loadgen drives concurrent TCP echo traffic through the t2s tunnel and
// reports aggregate throughput as JSON.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

type result struct {
	ReadBytes  uint64  `json:"read_bytes"`
	WriteBytes uint64  `json:"write_bytes"`
	Seconds    float64 `json:"seconds"`
	MiBPerSec  float64 `json:"mib_per_sec"`
}

func main() {
	addr := flag.String("addr", "", "TCP echo server address")
	conns := flag.Int("conns", 32, "number of concurrent connections")
	duration := flag.Duration("duration", 10*time.Second, "load duration")
	chunk := flag.Int("chunk", 32*1024, "write chunk size in bytes")
	flag.Parse()

	if *addr == "" {
		fmt.Fprintln(os.Stderr, "-addr is required")
		os.Exit(2)
	}
	if *conns < 1 || *duration <= 0 || *chunk < 1 {
		fmt.Fprintln(os.Stderr, "-conns, -duration, and -chunk must be positive")
		os.Exit(2)
	}

	connections := make([]net.Conn, 0, *conns)
	for range *conns {
		conn, err := net.DialTimeout("tcp", *addr, 10*time.Second)
		if err != nil {
			for _, open := range connections {
				_ = open.Close()
			}
			fmt.Fprintf(os.Stderr, "dial %s: %v\n", *addr, err)
			os.Exit(1)
		}
		if tcp, ok := conn.(*net.TCPConn); ok {
			_ = tcp.SetNoDelay(true)
		}
		connections = append(connections, conn)
	}

	payload := make([]byte, *chunk)
	var readBytes, writeBytes atomic.Uint64
	var wg sync.WaitGroup
	start := time.Now()
	for _, conn := range connections {
		wg.Add(2)
		go func(conn net.Conn) {
			defer wg.Done()
			buf := make([]byte, 32*1024)
			for {
				n, err := conn.Read(buf)
				if n > 0 {
					readBytes.Add(uint64(n))
				}
				if err != nil {
					return
				}
			}
		}(conn)
		go func(conn net.Conn) {
			defer wg.Done()
			for {
				n, err := conn.Write(payload)
				if n > 0 {
					writeBytes.Add(uint64(n))
				}
				if err != nil {
					return
				}
			}
		}(conn)
	}

	time.Sleep(*duration)
	seconds := time.Since(start).Seconds()
	for _, conn := range connections {
		_ = conn.SetDeadline(time.Now())
		_ = conn.Close()
	}
	wg.Wait()

	read := readBytes.Load()
	res := result{
		ReadBytes:  read,
		WriteBytes: writeBytes.Load(),
		Seconds:    seconds,
		MiBPerSec:  float64(read) / (1024 * 1024) / seconds,
	}
	if err := json.NewEncoder(os.Stdout).Encode(res); err != nil {
		fmt.Fprintf(os.Stderr, "encode result: %v\n", err)
		os.Exit(1)
	}
}
