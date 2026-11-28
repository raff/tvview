package main

import (
	"bufio"
	"io"
	"net"
	"testing"
	"time"
)

// greeter is a stand-in upstream: it says its name, then echoes.
func greeter(t *testing.T, name string) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				io.WriteString(c, name+"\n")
				io.Copy(c, c)
			}()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func dialSwitch(t *testing.T, s *proxySwitch) (net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("tcp", s.front.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(5 * time.Second))
	return c, bufio.NewReader(c)
}

func newTestSwitch(t *testing.T) *proxySwitch {
	t.Helper()
	s, err := newProxySwitch()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func TestProxySwitchRoutesAndCutsOldConnections(t *testing.T) {
	s := newTestSwitch(t)
	it, uk := greeter(t, "it"), greeter(t, "uk")

	if s.waitUsed(0) {
		t.Error("used before any connection")
	}

	s.route(it)
	_, old := dialSwitch(t, s)
	if got, err := old.ReadString('\n'); got != "it\n" {
		t.Fatalf("first route: %q, %v", got, err)
	}
	if !s.waitUsed(time.Second) {
		t.Error("not used after a connection")
	}

	s.route(uk)
	if _, err := old.ReadString('\n'); err == nil {
		t.Error("connection over the old route survived the switch")
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Error("connection over the old route was left open")
	}
	_, r := dialSwitch(t, s)
	if got, err := r.ReadString('\n'); got != "uk\n" {
		t.Errorf("second route: %q, %v", got, err)
	}
}

// With no region, the switch is a SOCKS5 server of its own, and going back to
// that after a region cuts the region's connections.
func TestProxySwitchDirect(t *testing.T) {
	s := newTestSwitch(t)
	s.route(greeter(t, "it"))
	s.route(0)
	target := greeter(t, "direct")

	c, r := dialSwitch(t, s)
	c.Write([]byte{5, 1, 0}) // SOCKS5, one method, no authentication
	hello := make([]byte, 2)
	if _, err := io.ReadFull(r, hello); err != nil || hello[0] != 5 || hello[1] != 0 {
		t.Fatalf("greeting reply %v, %v", hello, err)
	}
	c.Write([]byte{5, 1, 0, 1, 127, 0, 0, 1, byte(target >> 8), byte(target)}) // CONNECT
	reply := make([]byte, 10)
	if _, err := io.ReadFull(r, reply); err != nil || reply[1] != 0 {
		t.Fatalf("connect reply %v, %v", reply, err)
	}
	if got, err := r.ReadString('\n'); got != "direct\n" {
		t.Errorf("through the direct route: %q, %v", got, err)
	}
}
