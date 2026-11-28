//go:build darwin && !ios

package kernelvpn

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/windtf/wireproxy"
	"golang.org/x/sys/unix"
	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun"
)

// On macOS vpnhelper creates and configures the utun(4) interface, hands the
// open device back over a Unix socket via SCM_RIGHTS, and exits; the WireGuard
// device runs here, unprivileged. See cmd/vpnhelper for the other end.

// helperPath finds vpnhelper next to our own executable — bundled into
// Contents/MacOS alongside the main binary by the Makefile.
func helperPath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locating own executable: %w", err)
	}
	p := filepath.Join(filepath.Dir(exe), "vpnhelper")
	if _, err := os.Stat(p); err != nil {
		return "", fmt.Errorf("vpnhelper not found next to %s: %w", exe, err)
	}
	return p, nil
}

// raiseKernelInterface asks vpnhelper to create and configure a real utun
// device with addrs and mtu, elevating it via runHelper (passwordless sudo
// when set up, a one-time macOS admin prompt otherwise). It returns the
// device wrapped for wireguard-go and its kernel interface index, without
// ever having run any of tvview's own code as root.
func raiseKernelInterface(addrs []netip.Addr, mtu int) (tun.Device, int, error) {
	help, err := helperPath()
	if err != nil {
		return nil, 0, err
	}

	sockPath := filepath.Join(os.TempDir(), fmt.Sprintf("tvview-vpn-%d-%s.sock", os.Getpid(), randomToken()))
	os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, 0, fmt.Errorf("listening for helper: %w", err)
	}
	defer os.Remove(sockPath)
	defer ln.Close()

	args := append([]string{help, sockPath, fmt.Sprint(mtu)}, addrStrings(addrs)...)
	fdConn, err := runHelper(ln.(*net.UnixListener), args)
	if err != nil {
		return nil, 0, err
	}
	uc := fdConn.(*net.UnixConn)
	defer uc.Close()

	nameBuf := make([]byte, 64)
	oob := make([]byte, 64)
	n, oobn, _, _, err := uc.ReadMsgUnix(nameBuf, oob)
	if err != nil {
		return nil, 0, fmt.Errorf("reading interface from vpnhelper: %w", err)
	}
	name := string(nameBuf[:n])

	scms, err := unix.ParseSocketControlMessage(oob[:oobn])
	if err != nil || len(scms) == 0 {
		return nil, 0, fmt.Errorf("no descriptor from vpnhelper: %w", err)
	}
	fds, err := unix.ParseUnixRights(&scms[0])
	if err != nil || len(fds) == 0 {
		return nil, 0, fmt.Errorf("no descriptor from vpnhelper: %w", err)
	}

	// vpnhelper has handed off the fd and is exiting; nothing further of
	// tvview's ever ran privileged.

	tunFile := os.NewFile(uintptr(fds[0]), name)
	tunDev, err := tun.CreateTUNFromFile(tunFile, 0) // address+MTU already set by vpnhelper
	if err != nil {
		return nil, 0, fmt.Errorf("wrapping interface from vpnhelper: %w", err)
	}

	iface, err := net.InterfaceByName(name)
	if err != nil {
		tunDev.Close()
		return nil, 0, fmt.Errorf("looking up %s: %w", name, err)
	}

	return tunDev, iface.Index, nil
}

// runHelper runs vpnhelper (args[0], with its own arguments following) as
// root and returns the connection it makes back to ln, over which it hands
// off the tun device's fd (see the file-level doc comment above).
//
// It tries `sudo -n` first — passwordless once
// scripts/install-vpn-helper.sh's NOPASSWD sudoers.d rule for this exact
// vpnhelper path is installed (or while sudo's own short-lived credential
// cache is still warm) — and falls back to the interactive macOS
// admin-password prompt (osascript) otherwise, exactly as before this rule
// existed. `sudo -n` fails in well under a second, without ever touching a
// terminal or showing a GUI prompt, when neither applies, so there's no
// double-prompt or delay in the fallback case.
func runHelper(ln *net.UnixListener, args []string) (net.Conn, error) {
	sudoOK, err := trySudoNonInteractive(args)
	if err != nil {
		return nil, err
	}
	if sudoOK {
		if err := ln.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
			return nil, err
		}
		fdConn, err := ln.Accept()
		if err != nil {
			return nil, fmt.Errorf("waiting for vpnhelper: %w", err)
		}
		return fdConn, nil
	}

	cmd := exec.Command("osascript", "-e", "do shell script "+shellQuoteArgs(args)+" with administrator privileges")
	var stderr bytes.Buffer
	cmd.Stderr = io.MultiWriter(os.Stderr, &stderr)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting vpnhelper: %w", err)
	}

	// Generous: this deadline covers however long the user takes to notice
	// and answer macOS's admin-password dialog, not just vpnhelper's own
	// (near-instant) work once authorized. Set before the goroutine below, which
	// may shorten it.
	if err := ln.SetDeadline(time.Now().Add(5 * time.Minute)); err != nil {
		return nil, err
	}

	// osascript exits with an error when the user cancels the dialog (or the
	// command fails to run), and vpnhelper then never calls back. Without this,
	// Accept below would sit out its whole deadline; waking it makes a cancel
	// fail at once.
	waited := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		if err != nil {
			ln.SetDeadline(time.Now())
		}
		waited <- err
	}()

	fdConn, err := ln.Accept()
	if err != nil {
		select {
		case werr := <-waited:
			if werr != nil {
				return nil, fmt.Errorf("administrator authorization was cancelled or failed: %s", strings.TrimSpace(stderr.String()))
			}
		case <-time.After(500 * time.Millisecond):
		}
		return nil, fmt.Errorf("waiting for vpnhelper: %w", err)
	}
	<-waited
	return fdConn, nil
}

// trySudoNonInteractive runs vpnhelper (args[0]) as root via `sudo -n` and
// blocks until it exits — safe to block on rather than racing it against
// ln.Accept, since vpnhelper dials the caller's already-listening socket and
// exits right after handing off its fd, without waiting for that socket's
// Accept to have run yet (the connection just sits in the kernel's listen
// backlog until then).
//
// ok is true only when vpnhelper actually ran as root; it's false, with a
// nil error, specifically when sudo couldn't authenticate non-interactively
// (no sudoers rule installed yet, or its credential cache lapsed) — the one
// case runHelper should fall back to the interactive prompt for. Any other
// failure (e.g. vpnhelper itself hit an ifconfig error) is returned as an
// error instead, so a real problem isn't masked by a pointless second
// prompt.
func trySudoNonInteractive(args []string) (ok bool, err error) {
	var stderr bytes.Buffer
	cmd := exec.Command("sudo", append([]string{"-n"}, args...)...)
	cmd.Stderr = &stderr
	if err := cmd.Run(); err == nil {
		return true, nil
	} else if strings.Contains(strings.ToLower(stderr.String()), "password is required") {
		return false, nil
	} else {
		return false, fmt.Errorf("running vpnhelper: %w: %s", err, stderr.String())
	}
}

func addrStrings(addrs []netip.Addr) []string {
	out := make([]string, len(addrs))
	for i, a := range addrs {
		out[i] = a.String()
	}
	return out
}

// shellQuoteArgs renders args as a single-quoted, space-joined string safe
// to splice into an AppleScript `do shell script "..."` command. Every
// argument here is either our own executable path or a value tvview itself
// parsed from a local wireguard .conf (never user-typed free text at
// runtime), but this is cheap insurance regardless.
func shellQuoteArgs(args []string) string {
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	// The whole thing is itself one AppleScript string literal.
	return `"` + strings.ReplaceAll(strings.Join(quoted, " "), `"`, `\"`) + `"`
}

// Start parses path, raises a real kernel interface for it via vpnhelper, and
// brings up a WireGuard device against that interface. Config parsing and the
// wire-format IPC request are wireproxy's own code (ParseConfig/
// CreateIPCRequest) — only the interface underneath differs from
// wireproxy.StartWireguard, which always uses its own netstack.
//
// It blocks for as long as the macOS admin prompt takes to be answered.
func Start(path string) (*Tunnel, error) {
	conf, err := wireproxy.ParseConfig(path)
	if err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	setting, err := wireproxy.CreateIPCRequest(conf.Device)
	if err != nil {
		return nil, err
	}

	kernTun, ifIndex, err := raiseKernelInterface(setting.DeviceAddr, setting.MTU)
	if err != nil {
		return nil, fmt.Errorf("raising kernel interface: %w", err)
	}

	dev := device.NewDevice(kernTun, conn.NewDefaultBind(), device.NewLogger(device.LogLevelError, ""))
	if err := dev.IpcSet(setting.IpcRequest); err != nil {
		dev.Close()
		return nil, fmt.Errorf("configuring wireguard device: %w", err)
	}
	if err := dev.Up(); err != nil {
		dev.Close()
		return nil, fmt.Errorf("bringing wireguard device up: %w", err)
	}

	t, err := newTunnel(ifIndex, setting.DNS, dev.Close)
	if err != nil {
		dev.Close()
		return nil, err
	}
	return t, nil
}

// bindToInterface returns a net.Dialer.Control that pins every socket it
// opens to ifIndex via IP_BOUND_IF/IPV6_BOUND_IF, instead of letting the
// kernel's normal routing table pick an interface. This is what scopes
// tvview's own connections to the tunnel without adding any system route —
// nothing else on the machine, including a concurrently-connected VPN, is
// affected.
func bindToInterface(ifIndex int) func(network, address string, c syscall.RawConn) error {
	return func(network, address string, c syscall.RawConn) error {
		var sockErr error
		err := c.Control(func(fd uintptr) {
			switch {
			case strings.Contains(network, "6"):
				sockErr = unix.SetsockoptInt(int(fd), unix.IPPROTO_IPV6, unix.IPV6_BOUND_IF, ifIndex)
			default:
				sockErr = unix.SetsockoptInt(int(fd), unix.IPPROTO_IP, unix.IP_BOUND_IF, ifIndex)
			}
		})
		if err != nil {
			return err
		}
		return sockErr
	}
}
