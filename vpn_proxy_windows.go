//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

// WebView2 takes its proxy as a Chromium command line switch, read once when
// the web view is created, and go-webview offers no way to pass one. So the
// switch goes in through the environment variable WebView2 reads for extra
// browser arguments, and names a proxy that lives as long as the app does:
// proxySwitch (proxyswitch.go), which forwards to the current region's tunnel,
// or straight out when there is none. Only this app's web view is affected.

const (
	browserArgsEnv = "WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS"

	// probeHost never resolves (RFC 6761). Asking for it is only a way to make
	// the web view open a connection to its proxy.
	probeHost = "tvview-proxy-check.invalid"

	// proxyWait is how long setWebViewProxy waits for that connection.
	proxyWait = 15 * time.Second
)

var webViewSwitch *proxySwitch

// prepareWebViewProxy must run before webview.New. Without a vpn block there is
// no proxy at all, and the web view connects the way it always would.
func prepareWebViewProxy(cfg *VPNConfig) error {
	if cfg == nil {
		return nil
	}
	s, err := newProxySwitch()
	if err != nil {
		return fmt.Errorf("starting the web view proxy: %w", err)
	}
	// The second switch keeps WebRTC from sending UDP around the proxy.
	args := fmt.Sprintf("--proxy-server=socks5://127.0.0.1:%d "+
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp", s.port())
	args = strings.TrimSpace(os.Getenv(browserArgsEnv) + " " + args)
	if err := os.Setenv(browserArgsEnv, args); err != nil {
		return fmt.Errorf("setting %s: %w", browserArgsEnv, err)
	}
	webViewSwitch = s
	return nil
}

// proxyProbeScript runs in every page. On the blank one shown while the first
// tunnel comes up there is otherwise nothing to fetch.
func proxyProbeScript(cfg *VPNConfig) string {
	if cfg == nil {
		return ""
	}
	return `if (location.href === "about:blank") new Image().src = "http://` + probeHost + `/";`
}

// setWebViewProxy routes the web view through the SOCKS5 proxy at
// 127.0.0.1:port. It refuses unless the web view has actually been seen using
// our proxy: a runtime that ignored the browser arguments would otherwise load
// the channel directly, while the window claimed a VPN.
func setWebViewProxy(port int) error {
	if webViewSwitch == nil {
		return errors.New("the web view has no proxy; restart the app")
	}
	if !webViewSwitch.waitUsed(proxyWait) {
		return fmt.Errorf("WebView2 is not using the app's proxy (it may ignore %s), so the VPN cannot be applied", browserArgsEnv)
	}
	webViewSwitch.route(port)
	return nil
}

// clearWebViewProxy returns the web view to connecting directly.
func clearWebViewProxy() error {
	if webViewSwitch != nil {
		webViewSwitch.route(0)
	}
	return nil
}
