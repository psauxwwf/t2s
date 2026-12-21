// Command ssserver is a minimal TCP Shadowsocks server used to test legacy
// cipher methods that the third-party test server images do not support.
package main

import (
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"

	"github.com/xjasonlyu/tun2socks/v2/transport/shadowsocks/core"
	"github.com/xjasonlyu/tun2socks/v2/transport/socks5"
)

func main() {
	listen := flag.String("listen", ":8388", "TCP listen address")
	method := flag.String("method", "", "Shadowsocks method")
	password := flag.String("password", "", "Shadowsocks password")
	flag.Parse()

	if *method == "" {
		fmt.Fprintln(os.Stderr, "-method is required")
		os.Exit(2)
	}
	cipher, err := core.PickCipher(*method, nil, *password)
	if err != nil {
		log.Fatalf("pick cipher: %v", err)
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatalf("listen %s: %v", *listen, err)
	}
	log.Printf("listening on %s with %s", *listen, *method)
	for {
		conn, err := ln.Accept()
		if err != nil {
			log.Fatalf("accept: %v", err)
		}
		go handle(conn, cipher)
	}
}

func handle(conn net.Conn, cipher core.Cipher) {
	defer conn.Close()
	stream := cipher.StreamConn(conn)
	addr, err := socks5.ReadAddr(stream, make([]byte, 512))
	if err != nil {
		log.Printf("read address: %v", err)
		return
	}
	target, err := net.Dial("tcp", addr.String())
	if err != nil {
		log.Printf("dial %s: %v", addr.String(), err)
		return
	}
	defer target.Close()

	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(target, stream)
		if tc, ok := target.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
		close(done)
	}()
	_, _ = io.Copy(stream, target)
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.CloseWrite()
	}
	<-done
}
