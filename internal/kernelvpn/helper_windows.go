package kernelvpn

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"path/filepath"
	"strings"
	"time"

	"github.com/windtf/wireproxy"
	"golang.org/x/sys/windows"
	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun"
	"golang.zx2c4.com/wireguard/windows/tunnel/winipcfg"
)

// This is vpnhelper's side, which runs elevated. It is adapted from vpnproxy's
// tunnel_windows.go.

const (
	handshakeTimeout = 15 * time.Second

	// adapterMetric is deliberately huge. The adapter has a default route, and
	// with the automatic metric a fast virtual adapter can outrank Ethernet and
	// Wi-Fi, which would send the whole machine through the tunnel. A socket
	// bound to the adapter only considers its routes, whatever the metric.
	adapterMetric = 9000
)

// RunHelper is vpnhelper's whole job. args are the app's address, the token to
// answer with, and the .conf. It returns once the app closes the connection.
func RunHelper(args []string) error {
	if len(args) != 3 {
		return errors.New("usage: vpnhelper <address> <token> <wireguard.conf>")
	}
	addr, token, path := args[0], args[1], args[2]
	if host, _, err := net.SplitHostPort(addr); err != nil || host != "127.0.0.1" {
		return fmt.Errorf("not a loopback address: %q", addr)
	}
	control, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		return fmt.Errorf("connecting to tvview: %w", err)
	}
	defer control.Close()

	report := helperReport{Token: token}
	dev, ifIndex, dns, err := raiseWintun(path)
	if err != nil {
		report.Error = err.Error()
		return errors.Join(err, json.NewEncoder(control).Encode(report))
	}
	defer dev.Close()

	report.IfIndex, report.DNS = ifIndex, dns
	if err := json.NewEncoder(control).Encode(report); err != nil {
		return err
	}

	// Nothing is ever sent this way: this returns when the app closes the
	// connection, or dies.
	io.Copy(io.Discard, control)
	return nil
}

// raiseWintun creates and configures an adapter for the .conf at path, and
// returns once a WireGuard peer has answered on it.
func raiseWintun(path string) (*device.Device, int, []netip.Addr, error) {
	conf, err := wireproxy.ParseConfig(path)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	setting, err := wireproxy.CreateIPCRequest(conf.Device)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("building wireguard config: %w", err)
	}

	// One adapter per region, named after its file: two can be up at once.
	name := "TVView-" + strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	tunDev, err := tun.CreateTUN(name, setting.MTU)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("creating wintun adapter: %w", err)
	}
	native, ok := tunDev.(*tun.NativeTun)
	if !ok {
		tunDev.Close()
		return nil, 0, nil, fmt.Errorf("unexpected tun.Device implementation %T", tunDev)
	}
	luid := winipcfg.LUID(native.LUID())

	if err := configureInterface(luid, setting.MTU, setting.DeviceAddr); err != nil {
		tunDev.Close()
		return nil, 0, nil, err
	}
	row, err := luid.Interface()
	if err != nil {
		tunDev.Close()
		return nil, 0, nil, fmt.Errorf("looking up wintun adapter: %w", err)
	}
	ifIndex := int(row.InterfaceIndex)

	dev := device.NewDevice(tunDev, conn.NewDefaultBind(), device.NewLogger(device.LogLevelError, ""))
	if err := dev.IpcSet(setting.IpcRequest); err != nil {
		dev.Close()
		return nil, 0, nil, fmt.Errorf("configuring wireguard device: %w", err)
	}
	if err := dev.Up(); err != nil {
		dev.Close()
		return nil, 0, nil, fmt.Errorf("bringing wireguard device up: %w", err)
	}
	if err := waitForHandshake(dev, ifIndex, setting.DNS); err != nil {
		dev.Close()
		return nil, 0, nil, err
	}
	return dev, ifIndex, setting.DNS, nil
}

// configureInterface gives the adapter its addresses, MTU, metric and a default
// route of its own.
func configureInterface(luid winipcfg.LUID, mtu int, addrs []netip.Addr) error {
	var prefixes []netip.Prefix
	var hasV4, hasV6 bool
	for _, a := range addrs {
		if a.Is4() {
			hasV4 = true
		} else {
			hasV6 = true
		}
		prefixes = append(prefixes, netip.PrefixFrom(a, a.BitLen()))
	}
	if err := luid.SetIPAddresses(prefixes); err != nil {
		return fmt.Errorf("setting wintun adapter addresses: %w", err)
	}

	setUp := func(family winipcfg.AddressFamily, unspecified netip.Addr) error {
		// The metric goes first, so that the route is never preferred.
		iface, err := luid.IPInterface(family)
		if err != nil {
			return fmt.Errorf("looking up wintun adapter interface: %w", err)
		}
		iface.NLMTU = uint32(mtu)
		iface.UseAutomaticMetric = false
		iface.Metric = adapterMetric
		if err := iface.Set(); err != nil {
			return fmt.Errorf("setting wintun adapter mtu and metric: %w", err)
		}
		if err := luid.AddRoute(netip.PrefixFrom(unspecified, 0), unspecified, 0); err != nil {
			return fmt.Errorf("adding the adapter's default route: %w", err)
		}
		return nil
	}
	if hasV4 {
		if err := setUp(windows.AF_INET, netip.IPv4Unspecified()); err != nil {
			return err
		}
	}
	if hasV6 {
		if err := setUp(windows.AF_INET6, netip.IPv6Unspecified()); err != nil {
			return err
		}
	}
	return nil
}

// waitForHandshake turns a wrong endpoint, blocked UDP or bad keys into an error
// now, rather than a channel that never loads. WireGuard only shakes hands when
// it has something to send, so each round sends a byte to the tunnel's DNS
// server.
func waitForHandshake(dev *device.Device, ifIndex int, dns []netip.Addr) error {
	dialer := &net.Dialer{Control: bindToInterface(ifIndex), Timeout: time.Second}
	deadline := time.Now().Add(handshakeTimeout)
	for {
		if len(dns) > 0 {
			if c, err := dialer.Dial("udp", net.JoinHostPort(dns[0].String(), "53")); err == nil {
				c.Write([]byte{0})
				c.Close()
			}
		}
		status, err := dev.IpcGet()
		if err != nil {
			return fmt.Errorf("querying wireguard device status: %w", err)
		}
		if shookHands(status) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("no wireguard handshake within %s: check that the .conf's Endpoint is reachable and outbound UDP to it is not blocked", handshakeTimeout)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// shookHands reports whether any peer in the device's UAPI status has completed
// a handshake.
func shookHands(status string) bool {
	for _, line := range strings.Split(status, "\n") {
		if v, ok := strings.CutPrefix(line, "last_handshake_time_sec="); ok && v != "0" {
			return true
		}
	}
	return false
}
