package net_test

import (
	"fmt"

	netutil "t2s/pkg/net"
)

func ExampleGetDomain() {
	fmt.Println(netutil.GetDomain("https://chisel.example.com:443"))
	fmt.Println(netutil.GetDomain("udp://1.1.1.1:53"))
	// Output:
	// chisel.example.com
	// 1.1.1.1
}

func ExampleToIP() {
	fmt.Println(netutil.ToIP("1.1.1.1:53"))
	fmt.Println(netutil.ToIP("1.1.1.1"))
	// Output:
	// 1.1.1.1
	// 1.1.1.1
}
