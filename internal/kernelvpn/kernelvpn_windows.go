package kernelvpn

import (
	"crypto/subtle"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// On Windows vpnhelper.exe, started through the UAC prompt, creates the Wintun
// adapter and runs the WireGuard device on it (helper_windows.go). The SOCKS5
// proxy and its sockets stay here, unelevated: binding a socket to an interface
// needs no rights.

// helperTimeout covers raising the tunnel, handshake included. The time spent
// answering the UAC prompt is not part of it.
const helperTimeout = 45 * time.Second

// Start asks an elevated vpnhelper to raise a tunnel from the .conf at path,
// then proxies through its interface. It blocks for as long as the UAC prompt
// takes to be answered.
func Start(path string) (*Tunnel, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("locating own executable: %w", err)
	}
	dir := filepath.Dir(exe)
	for _, name := range []string{"vpnhelper.exe", "wintun.dll"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			return nil, fmt.Errorf("%s not found next to %s", name, exe)
		}
	}
	// The helper starts elsewhere, and a missing file is better reported
	// before the prompt than after it.
	conf, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(conf); err != nil {
		return nil, err
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listening for helper: %w", err)
	}
	defer ln.Close()
	token := randomToken()

	if err := elevate(filepath.Join(dir, "vpnhelper.exe"), dir, ln.Addr().String(), token, conf); err != nil {
		return nil, err
	}

	control, report, err := awaitHelper(ln.(*net.TCPListener), token)
	if err != nil {
		return nil, err
	}
	if report.Error != "" {
		control.Close()
		return nil, errors.New(report.Error)
	}

	t, err := newTunnel(report.IfIndex, report.DNS, func() { control.Close() })
	if err != nil {
		control.Close()
		return nil, err
	}
	return t, nil
}

// elevate starts program as an administrator, without a window.
func elevate(program, dir string, args ...string) error {
	// ShellExecute may use COM, which is per thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED|windows.COINIT_DISABLE_OLE1DDE); err == nil {
		defer windows.CoUninitialize()
	}

	var p [4]*uint16
	for i, s := range []string{"runas", program, windows.ComposeCommandLine(args), dir} {
		u, err := windows.UTF16PtrFromString(s)
		if err != nil {
			return err
		}
		p[i] = u
	}
	err := windows.ShellExecute(windows.Handle(windows.GetForegroundWindow()), p[0], p[1], p[2], p[3], windows.SW_HIDE)
	if errors.Is(err, windows.ERROR_CANCELLED) {
		return errors.New("administrator authorization was cancelled")
	}
	if err != nil {
		return fmt.Errorf("starting vpnhelper: %w", err)
	}
	return nil
}

// awaitHelper returns the connection that presents token, and its report.
// Anything else that connects is dropped.
func awaitHelper(ln *net.TCPListener, token string) (net.Conn, helperReport, error) {
	deadline := time.Now().Add(helperTimeout)
	if err := ln.SetDeadline(deadline); err != nil {
		return nil, helperReport{}, err
	}
	for {
		c, err := ln.Accept()
		if err != nil {
			return nil, helperReport{}, fmt.Errorf("waiting for vpnhelper: %w", err)
		}
		c.SetReadDeadline(deadline)
		var r helperReport
		if err := json.NewDecoder(c).Decode(&r); err != nil ||
			subtle.ConstantTimeCompare([]byte(r.Token), []byte(token)) != 1 {
			c.Close()
			continue
		}
		c.SetReadDeadline(time.Time{})
		return c, r, nil
	}
}

// IP_UNICAST_IF and IPV6_UNICAST_IF, which x/sys/windows does not define.
const (
	ipUnicastIF   = 31
	ipv6UnicastIF = 31
)

// bindToInterface returns a net.Dialer.Control that pins every socket it opens
// to ifIndex, the Windows counterpart of macOS's IP_BOUND_IF.
func bindToInterface(ifIndex int) func(network, address string, c syscall.RawConn) error {
	return func(network, address string, c syscall.RawConn) error {
		var sockErr error
		err := c.Control(func(fd uintptr) {
			if strings.HasSuffix(network, "6") {
				sockErr = windows.SetsockoptInt(windows.Handle(fd), windows.IPPROTO_IPV6, ipv6UnicastIF, ifIndex)
				return
			}
			// The IPv4 option wants the index in network byte order; the IPv6
			// one takes it as it is.
			var be [4]byte
			binary.BigEndian.PutUint32(be[:], uint32(ifIndex))
			sockErr = windows.SetsockoptInt(windows.Handle(fd), windows.IPPROTO_IP, ipUnicastIF, int(*(*uint32)(unsafe.Pointer(&be[0]))))
		})
		if err != nil {
			return err
		}
		return sockErr
	}
}
