package kernelvpn

import "net/netip"

// helperReport is the one message vpnhelper sends, as JSON, over the connection
// it makes back to the app. The app keeps that connection open for as long as it
// wants the tunnel; the helper takes the tunnel down when it closes.
type helperReport struct {
	Token   string       `json:"token"` // as given on the helper's command line
	Error   string       `json:"error,omitempty"`
	IfIndex int          `json:"ifindex,omitempty"`
	DNS     []netip.Addr `json:"dns,omitempty"`
}
