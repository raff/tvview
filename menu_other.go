//go:build !darwin

package main

// installMenuBar is a no-op off macOS. Windows and Linux do not route keyboard
// shortcuts through an application menu: WebView2 and WebKitGTK handle
// clipboard keys themselves, and the window manager handles closing.
func installMenuBar(*app) error { return nil }

// watch and resetWebView are no-ops off macOS: they end WKWebView's web process,
// which the other platforms' web views do not expose.
func (*app) watch()               {}
func (*app) resetWebView()        {}
func (*app) killWebProcess() bool { return false }

// refreshChannelsMenu is a no-op off macOS, for the same reason.
func refreshChannelsMenu(*app) {}

// setUserAgent is a no-op off macOS. WebView2 and WebKitGTK both have a knob
// for this, but go-webview does not expose the underlying widget on those
// platforms the way NSWindow's view tree lets us find the WKWebView.
func (*app) setUserAgent(string) bool { return false }

// blackBackground is a no-op off macOS, for the same reason as setUserAgent.
func (*app) blackBackground() {}

// hostWebView is a no-op off macOS. The contentView problem it solves is
// specific to how WebKit takes an element fullscreen on the Mac.
func (*app) hostWebView() bool { return false }
