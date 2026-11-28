package main

import (
	"io"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/things-go/go-socks5"
)

// proxySwitch is a local SOCKS5 endpoint whose route can change while its
// address stays the same, for a web view that can only be given a proxy once
// (vpn_proxy_windows.go). It copies bytes to another SOCKS5 server on this
// machine — a region's tunnel, or its own direct one — and never reads them.
type proxySwitch struct {
	front  net.Listener
	direct net.Listener

	used     chan struct{} // closed on the first connection
	usedOnce sync.Once

	mu       sync.Mutex
	upstream int // port of the tunnel's SOCKS5 server; 0 means direct
	gen      int // counts route changes
	conns    map[net.Conn]struct{}
}

func newProxySwitch() (*proxySwitch, error) {
	direct, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	front, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		direct.Close()
		return nil, err
	}
	s := &proxySwitch{front: front, direct: direct, used: make(chan struct{}), conns: map[net.Conn]struct{}{}}
	go socks5.NewServer().Serve(direct)
	go s.serve()
	return s, nil
}

func (s *proxySwitch) port() int { return s.front.Addr().(*net.TCPAddr).Port }

// waitUsed reports whether anything has connected, waiting up to d for it.
func (s *proxySwitch) waitUsed(d time.Duration) bool {
	select {
	case <-s.used:
		return true
	case <-time.After(d):
		return false
	}
}

// route sends connections to the SOCKS5 server on port, or directly when port
// is 0. Open connections are cut: a browser reuses them, and would carry on
// over the old route.
func (s *proxySwitch) route(port int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if port == s.upstream {
		return
	}
	s.upstream = port
	s.gen++
	for c := range s.conns {
		c.Close()
	}
	clear(s.conns)
}

func (s *proxySwitch) serve() {
	for {
		c, err := s.front.Accept()
		if err != nil {
			return
		}
		s.usedOnce.Do(func() { close(s.used) })
		go s.forward(c)
	}
}

func (s *proxySwitch) forward(client net.Conn) {
	defer client.Close()

	s.mu.Lock()
	port, gen := s.upstream, s.gen
	s.conns[client] = struct{}{}
	s.mu.Unlock()
	defer s.forget(client)

	if port == 0 {
		port = s.direct.Addr().(*net.TCPAddr).Port
	}
	server, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return
	}
	defer server.Close()

	s.mu.Lock()
	stale := gen != s.gen
	if !stale {
		s.conns[server] = struct{}{}
	}
	s.mu.Unlock()
	if stale {
		return
	}
	defer s.forget(server)

	var wg sync.WaitGroup
	pipe := func(dst, src net.Conn) {
		defer wg.Done()
		if _, err := io.Copy(dst, src); err != nil {
			dst.Close()
			src.Close()
			return
		}
		// src finished sending; the other direction may still have data.
		if t, ok := dst.(*net.TCPConn); ok {
			t.CloseWrite()
		}
	}
	wg.Add(2)
	go pipe(server, client)
	go pipe(client, server)
	wg.Wait()
}

func (s *proxySwitch) forget(c net.Conn) {
	s.mu.Lock()
	delete(s.conns, c)
	s.mu.Unlock()
}

func (s *proxySwitch) Close() {
	s.front.Close()
	s.direct.Close()
	s.route(-1)
}
