//go:build (darwin && !ios) || windows

// Package kernelvpn raises a WireGuard tunnel on a real kernel interface (utun
// on macOS, a Wintun adapter on Windows) and exposes it as a local SOCKS5 proxy
// whose sockets are bound to that interface. Shared by the Go app
// (vpn_kernel.go) and the Swift app's library (swift/vpn/export). Not for iOS,
// which has no vpnhelper and no way to elevate.
//
// Why a real interface rather than wireproxy's userspace netstack: some CDN
// edges (confirmed against the BBC iPlayer asset CDN) silently drop connections
// from gVisor's userspace TCP stack while accepting the identical request from
// the kernel's own, over the identical tunnel and exit IP. Creating an
// interface needs elevated rights, which the app deliberately does not run
// with, so that part is vpnhelper's (cmd/vpnhelper).
//
// The app's sockets are pinned to the interface (bindToInterface) instead of
// adding a system route, which is what keeps the tunnel to the app's own
// traffic.
package kernelvpn

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"net/netip"
	"os"

	"github.com/things-go/go-socks5"
)

// tunnelResolver answers SOCKS5 hostname lookups by querying the WireGuard
// tunnel's own DNS server (from the .conf's DNS= line) over a socket bound
// to the tunnel interface — the system resolver has no route to it, since
// it's only reachable through the tunnel.
type tunnelResolver struct {
	resolver *net.Resolver
}

func newTunnelResolver(ifIndex int, dnsServers []netip.Addr) (*tunnelResolver, error) {
	if len(dnsServers) == 0 {
		return nil, fmt.Errorf("wireguard config has no DNS server to resolve through")
	}
	server := net.JoinHostPort(dnsServers[0].String(), "53")
	dial := bindToInterface(ifIndex)

	return &tunnelResolver{resolver: &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			d := &net.Dialer{Control: dial}
			return d.DialContext(ctx, network, server)
		},
	}}, nil
}

// Resolve implements socks5.NameResolver.
func (r *tunnelResolver) Resolve(ctx context.Context, name string) (context.Context, net.IP, error) {
	ips, err := r.resolver.LookupIP(ctx, "ip", name)
	if err != nil {
		return ctx, nil, err
	}
	// IPv4 first: a tunnel often has no IPv6 address, and then an IPv6 answer
	// cannot be dialled.
	for _, ip := range ips {
		if ip.To4() != nil {
			return ctx, ip, nil
		}
	}
	return ctx, ips[0], nil
}

// Tunnel is a running WireGuard tunnel, exposed as a local SOCKS5 proxy on Port.
type Tunnel struct {
	Port  int
	ln    net.Listener
	close func() // releases the WireGuard device and its interface
}

// newTunnel puts the proxy in front of the interface ifIndex. close releases
// that interface; if newTunnel fails, running it is left to the caller.
func newTunnel(ifIndex int, dnsServers []netip.Addr, close func()) (*Tunnel, error) {
	resolver, err := newTunnelResolver(ifIndex, dnsServers)
	if err != nil {
		return nil, err
	}
	ln, port, err := spawnSocks5Kernel(ifIndex, resolver)
	if err != nil {
		return nil, fmt.Errorf("starting socks5 proxy: %w", err)
	}
	return &Tunnel{Port: port, ln: ln, close: close}, nil
}

// Close stops the proxy and the WireGuard device, which releases the interface.
func (t *Tunnel) Close() {
	t.ln.Close()
	t.close()
}

// spawnSocks5Kernel serves a local SOCKS5 proxy that dials out through a real
// kernel socket pinned to the tunnel interface (bindToInterface).
func spawnSocks5Kernel(ifIndex int, resolver socks5.NameResolver) (net.Listener, int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, 0, err
	}

	dialer := &net.Dialer{Control: bindToInterface(ifIndex)}
	server := socks5.NewServer(
		socks5.WithDial(dialer.DialContext),
		socks5.WithResolver(resolver),
		socks5.WithAuthMethods([]socks5.Authenticator{socks5.NoAuthAuthenticator{}}),
	)
	go func() {
		if err := server.Serve(ln); err != nil {
			fmt.Fprintln(os.Stderr, "tvview: kernel-tunnel socks5 server exited:", err)
		}
	}()

	return ln, ln.Addr().(*net.TCPAddr).Port, nil
}

// randomToken makes the helper socket path unpredictable; it sits in a
// world-readable temp directory only for the few seconds a tunnel takes to
// raise.
func randomToken() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
