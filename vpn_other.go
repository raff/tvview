//go:build !darwin && !windows

package main

import "errors"

var errNoVPN = errors.New("VPN channels are only supported on macOS and Windows")

var raiseKernelTunnel = func(string) (*regionTunnelKernel, error) { return nil, errNoVPN }

func prepareWebViewProxy(*VPNConfig) error { return nil }
func proxyProbeScript(*VPNConfig) string   { return "" }
func setWebViewProxy(int) error            { return errNoVPN }
func clearWebViewProxy() error             { return nil }
