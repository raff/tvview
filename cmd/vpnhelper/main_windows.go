// Command vpnhelper is tvview's privileged half of its VPN tunnels: the only
// part of the app that runs elevated.
//
// On Windows it creates a Wintun adapter and runs one WireGuard tunnel on it.
// An adapter cannot be handed to another process the way macOS hands over a
// utun descriptor, so the helper stays for as long as tvview holds its
// connection open, and exits when that closes. It never makes the adapter the
// system's route: only sockets bound to it use it. See internal/kernelvpn.
//
// tvview starts it through the UAC prompt, once for each region it connects to.
package main

import (
	"fmt"
	"os"

	"tvview/internal/kernelvpn"
)

func main() {
	if err := kernelvpn.RunHelper(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "vpnhelper:", err)
		os.Exit(1)
	}
}
