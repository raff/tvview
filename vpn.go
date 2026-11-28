package main

import (
	"fmt"
	"net"
	"os"
	"sync"
)

// vpnManager owns one WireGuard tunnel per region, each on its own real
// kernel interface (utun on macOS, a Wintun adapter on Windows) exposed as a
// local SOCKS5 proxy, and points the web view at whichever one is current
// (vpn_proxy_darwin.go, vpn_proxy_windows.go). No system-wide routing, no
// wg-quick, and tvview's own process never runs with elevated rights: raising
// the interface is the job of vpnhelper (cmd/vpnhelper). On macOS it hands
// back an open device and exits; on Windows, where an adapter cannot be handed
// over, it stays and runs the tunnel until tvview lets go of it. See README,
// "Watching from another country".
//
// A tunnel is started lazily on first use and then left running until the
// process exits; Ensure never tears one down on a channel switch. The old
// command-runner backend's Down/auto_disconnect existed only because a
// system-wide tunnel outliving its channel quietly routed unrelated
// traffic through another country. That risk is gone once nothing but this
// one data store is ever proxied, so there's nothing left to protect
// against by tearing a tunnel down early — leaving Italy's and the UK's
// both resident costs an occasional WireGuard keepalive each, not system
// state.
type vpnManager struct {
	tunnels map[string]string // region -> wireguard .conf path, from VPNConfig.Tunnels
	pending map[string]string // region -> where its not-yet-present .conf is expected

	mu      sync.Mutex // held throughout Ensure and Close
	started map[string]*regionTunnelKernel

	// current has a lock of its own: the UI thread reads it, and must not wait
	// behind a tunnel that is waiting for the administrator prompt. It is
	// written only with mu held too.
	curMu   sync.Mutex
	current string
}

// webViewProxySetter/webViewProxyClearer indirect the platform's
// setWebViewProxy/clearWebViewProxy so tests can substitute a stub: the real
// ones need a web view, which a bare `go test` binary never creates.
var (
	webViewProxySetter  = setWebViewProxy
	webViewProxyClearer = clearWebViewProxy
)

func newVPNManager(cfg *VPNConfig) *vpnManager {
	if cfg == nil {
		return nil
	}
	return &vpnManager{tunnels: cfg.Tunnels, pending: cfg.Pending, started: map[string]*regionTunnelKernel{}}
}

// Current is the region the web view proxy is pointed at, or "" for none.
func (m *vpnManager) Current() string {
	m.curMu.Lock()
	defer m.curMu.Unlock()
	return m.current
}

func (m *vpnManager) setCurrent(region string) {
	m.curMu.Lock()
	defer m.curMu.Unlock()
	m.current = region
}

// Ensure makes region the one the web view proxy points at, starting its
// tunnel on first use. An empty region clears the proxy without touching
// any tunnel — there's nothing to tear down, see the type comment.
func (m *vpnManager) Ensure(region string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.current == region {
		return nil
	}

	if region == "" {
		if err := webViewProxyClearer(); err != nil {
			return err
		}
		m.setCurrent("")
		return nil
	}

	rt, err := m.tunnelFor(region)
	if err != nil {
		return err
	}
	if err := webViewProxySetter(rt.port); err != nil {
		return err
	}
	m.setCurrent(region)
	return nil
}

// tunnelFor returns region's tunnel, starting it on first use. Called with
// mu held. The actual work — parsing the .conf, raising a real kernel
// interface for it via vpnhelper, and standing up a local SOCKS5 proxy
// scoped to that interface — lives in internal/kernelvpn.
func (m *vpnManager) tunnelFor(region string) (*regionTunnelKernel, error) {
	if rt, ok := m.started[region]; ok {
		return rt, nil
	}

	path, ok := m.tunnels[region]
	if !ok {
		if want, wait := m.pending[region]; wait {
			return nil, fmt.Errorf("no WireGuard file for %s yet: add %s", region, want)
		}
		return nil, fmt.Errorf("no wireguard config for region %q", region)
	}

	rt, err := raiseKernelTunnel(path)
	if err != nil {
		return nil, fmt.Errorf("starting wireguard for %s: %w", region, err)
	}

	m.started[region] = rt
	return rt, nil
}

// Close tears down every tunnel that was ever started and clears the
// web view proxy. Called once, at shutdown.
func (m *vpnManager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()

	for region, rt := range m.started {
		rt.Close()
		delete(m.started, region)
	}
	if m.current != "" {
		if err := webViewProxyClearer(); err != nil {
			fmt.Fprintln(os.Stderr, "tvview: clearing web view proxy on quit:", err)
		}
		m.setCurrent("")
	}
}

// regionTunnelKernel is a running tunnel as vpnManager holds it. kt is the real
// thing; tests build one with only ln and port set, since a `go test` run has
// neither the admin prompt nor a WireGuard peer to raise a real one.
type regionTunnelKernel struct {
	kt   interface{ Close() }
	ln   net.Listener
	port int
}

func (rt *regionTunnelKernel) Close() {
	if rt.kt != nil {
		rt.kt.Close()
	}
	if rt.ln != nil {
		rt.ln.Close()
	}
}
