//go:build darwin || windows

package main

import "tvview/internal/kernelvpn"

// The kernel-interface tunnel itself (vpnhelper, the interface, the
// interface-bound SOCKS5 proxy) lives in internal/kernelvpn, shared with the
// Swift app's library; this is the Go app's view of it.

// raiseKernelTunnel indirects kernelvpn.Start so tests can substitute a fake.
var raiseKernelTunnel = func(path string) (*regionTunnelKernel, error) {
	kt, err := kernelvpn.Start(path)
	if err != nil {
		return nil, err
	}
	return &regionTunnelKernel{kt: kt, port: kt.Port}, nil
}
