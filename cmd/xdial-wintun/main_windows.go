//go:build windows

package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/kafeifei/xdial/core/config"
	"github.com/kafeifei/xdial/core/libbox"
	"github.com/kafeifei/xdial/core/windowsdesktop"
	"github.com/sagernet/sing-box/option"
	tun "github.com/sagernet/sing-tun"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/term"
)

// Set only on the separately packaged GUI build.
var trayBuild string

func main() {
	if err := run(); err != nil {
		if shortcutLaunch(trayBuild, len(os.Args)) || loginLaunch {
			message("XDial", trayLaunchHint(err), 0x30)
		} else {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(trayExit(err))
	}
}

func run() error {
	if trayBuild == "1" && len(os.Args) >= 2 {
		switch os.Args[1] {
		case "-install-adapter", "-remove-adapter":
			// The uninstaller adds -delete-data when its option is checked.
			if len(os.Args) == 3 && os.Args[1] == "-remove-adapter" && os.Args[2] == "-delete-data" {
				os.Exit(brokerRemoveWithData())
			}
			if len(os.Args) != 2 {
				return errLease
			}
			return brokerInstall(os.Args[1] == "-remove-adapter")
		case "-remove-user-data":
			// Run by the per-user uninstaller as the user.
			if len(os.Args) != 2 {
				os.Exit(1)
			}
			os.Exit(removeOwnData())
		case "-apply-update":
			os.Exit(applyUpdate(os.Args[2:]))
		case "-upgrade-adapter":
			// Run by the service installer from its staged payload.
			if len(os.Args) != 3 {
				os.Exit(upgradeRefused)
			}
			os.Exit(upgradeAdapter(os.Args[2]))
		case "-adapter-service":
			if len(os.Args) != 3 || !installedHome() {
				return errLease
			}
			return svc.Run(brokerName(), adapterService{sid: os.Args[2]})
		case "-login":
			// Started by the per-user Run entry. Stay hidden, never prompt,
			// and quietly yield to an instance that is already running.
			if len(os.Args) != 2 || !installedHome() {
				return nil
			}
			loginLaunch = true
			dir, e := prepareHome()
			if e != nil {
				return e
			}
			if e = runTray(trayOptions{dir: dir}, false); errors.Is(e, errTrayInstance) {
				return nil
			}
			return e
		case "-managed-home-worker":
			if len(os.Args) != 3 || !installedHome() {
				return errLease
			}
			return runSystemWorker(os.Args[2], true)
		}
	}
	// Read-only check of the bundled policy. Never open the user library or vault.
	if len(os.Args) == 2 && os.Args[1] == "-scene-check" {
		if trayBuild != "1" || employeeProfile == "" {
			return errCancelled
		}
		lib, e := initialLibrary(employeeProfile)
		if e != nil {
			return errLibrary
		}
		c, e := projectLibrary(lib)
		if e != nil {
			return errLibrary
		}
		p, e := c.policy(lib)
		if e != nil {
			return errLibrary
		}
		c.autoConsent = true
		r := observeNetwork(context.Background(), c, p, wifiReading{}, time.Time{})
		result, e := p.pick(r.name, r.country)
		if e != nil || result.ID == "" {
			return errors.New("scene unavailable")
		}
		for i, sc := range c.scenes {
			if sc.id == result.ID {
				fmt.Printf("scenario=%d reason=%s region=%s wifi_unavailable=%t\n", i+1, result.Reason, r.country, r.unavailable)
				return nil
			}
		}
		return errChanged
	}
	if len(os.Args) == 3 && (os.Args[1] == "-system-worker" || os.Args[1] == "-system-line-worker") {
		if trayBuild != "1" || !windows.GetCurrentProcessToken().IsElevated() {
			return errCancelled
		}
		return runSystemWorker(os.Args[2], os.Args[1] == "-system-line-worker")
	}
	if trayBuild != "1" && len(os.Args) == 2 && os.Args[1] == "-version" {
		fmt.Println("XDial Wintun CLI", runningRevision())
		return nil
	}
	// Only the exact standalone GUI invocation can enter this mode. All
	// combinations with other flags are rejected by the normal flag parser.
	if len(os.Args) == 2 && os.Args[1] == "-tray-self-check" {
		if trayBuild != "1" {
			return errors.New("self-check requires the GUI")
		}
		tray.previewLocked = true
		return runTray(trayOptions{}, true)
	}
	dir := flag.String("configuration", "", "directory of an existing user-protected XDial library")
	route := flag.String("route", "", "one private IPv4 destination CIDR")
	connect := flag.Bool("connect", false, "activate Wintun until Ctrl+C (requires elevation)")
	readiness := flag.Bool("readiness", false, "report saved credential availability and elevation offline")
	once := flag.Bool("verify-once", false, "with -connect, test one /32 for five seconds")
	prompt := flag.Bool("prompt", false, "enter both fields in the local console for one verification")
	uplink := flag.Uint("uplink", 0, "IPv4 interface index for verification or TLS probe")
	probe := flag.Bool("probe-uplink", false, "verify selected IPv4 source and gateway TLS without login")
	preview := flag.Bool("tray-preview", false, "offline dial preview without configuration or network access")
	panel := flag.Bool("tray", false, "open the unprivileged experimental tray for one /32 and uplink")
	rules := flag.Bool("tray-rules", false, "internal single-host network rules")
	worker := flag.String("tray-worker", "", "internal single-session tray handoff")
	flag.Parse()
	child := *worker != ""
	if *rules && !child {
		return errScopedRules
	}
	if *preview || shortcutLaunch(trayBuild, len(os.Args)) {
		if flag.NArg() != 0 || flag.NFlag() > 1 {
			return errors.New("preview requires no additional flags")
		}
		tray.previewLocked = *preview
		if !*preview {
			dir, e := prepareHome()
			if e != nil {
				return e
			}
			return runTray(trayOptions{dir: dir}, false)
		}
		return runTray(trayOptions{}, false)
	}
	if trayBuild == "1" && !*panel && !child {
		return errors.New("use -tray or -tray-preview")
	}

	if *panel || child {
		if *panel && child || *connect || *readiness || *once || *probe || *prompt || *uplink == 0 || *uplink > 0xffffff || !filepath.IsAbs(*dir) || strings.HasPrefix(*dir, `\`) {
			return errors.New("tray requires a local absolute configuration directory, private /32 and uplink only")
		}
	} else if (*prompt && !*once) || (*probe && (*connect || *readiness)) || (*uplink > 0 && !*once && !*probe) || ((*prompt || *probe) && *uplink == 0) || *uplink > 0xffffff {
		return errors.New("invalid uplink or prompt mode")
	}
	if *readiness && *connect || *once && !*connect {
		return errors.New("invalid verification mode")
	}
	if *dir == "" || flag.NArg() != 0 {
		return errors.New("invalid arguments, see -help")
	}
	target, err := netip.ParsePrefix(*route)
	if err != nil {
		return errors.New("invalid destination prefix")
	}
	var session traySession
	if *panel || child {
		if target.Bits() != 32 || checkRoute(target, netip.IPv4Unspecified(), nil) != nil {
			return errors.New("tray requires one private IPv4 /32")
		}
		if *panel {
			return runTray(trayOptions{*dir, target, *uplink, false}, false)
		}
		if !windows.GetCurrentProcessToken().IsElevated() {
			return errCancelled
		}
		defer session.close()
		if err = session.attach(*worker); err != nil {
			return err
		}
		*connect = true
	}
	store, err := windowsdesktop.Load(*dir, windowsdesktop.DPAPIKeys{Dir: *dir})
	if err != nil {
		return errors.New("cannot open protected XDial library")
	}
	if child {
		lib, e := store.Text()
		if e != nil {
			return errLibrary
		}
		c, e := projectLibrary(lib)
		if e != nil || !c.selected().usable() {
			return errLibrary
		}
		key := c.signalID(*worker)
		if *rules {
			key, e = c.librarySignal(*worker, lib, target)
			if e != nil {
				return e
			}
		}
		if e = session.openSignals(key); e != nil {
			return errChanged
		}
	}
	raw, err := store.Runtime()
	if err != nil {
		return errors.New("cannot load active profile")
	}
	profile, err := config.ParseProfile([]byte(raw))
	if err != nil {
		return errors.New("invalid active profile")
	}
	line := profile.ActiveVPNLine()
	if line == nil || line.AllowInsecure || !line.Enabled {
		return errors.New("active scenario needs a certificate-verifying VPN line")
	}
	host, err := gatewayHost(line.VPNServer)
	if err != nil {
		return err
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return errors.New("cannot enumerate local networks")
	}
	var local []netip.Prefix
	for _, a := range addrs {
		if p, e := netip.ParsePrefix(a.String()); e == nil && p.Addr().Is4() {
			local = append(local, p)
		}
	}
	if err = checkRoute(target, netip.IPv4Unspecified(), local); err != nil {
		return err
	}
	name := "XDial-" + rand.Text()[:10]
	var cfg string
	if *rules {
		cfg, err = scopedRules(profile, target, name)
	} else {
		cfg, err = packetConfig(target, name)
	}
	if err != nil {
		return errors.New("packet plan unavailable")
	}
	saved := strings.TrimSpace(line.VPNUsername) != "" && line.VPNPassword != ""
	if *readiness {
		fmt.Printf("plan_ok credentials_present=%t elevated=%t\n", saved, windows.GetCurrentProcessToken().IsElevated())
		return nil
	}
	if !*connect && !*probe {
		fmt.Println("plan_ok (offline, no authentication or adapter)")
		return nil
	}
	if *once || *probe || child {
		if target.Bits() != 32 {
			return errors.New("verification requires one /32")
		}
		if *prompt {
			if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
				return errors.New("interactive console required")
			}
			line.VPNUsername, line.VPNPassword = "", ""
		}
		if child {
			line.VPNUsername, line.VPNPassword = "", ""
		}
		if !child && !*probe && !*prompt && !saved {
			return errors.New("saved credentials unavailable")
		}
		if !routeAvailable(target) {
			if child {
				return errRoute
			}
			return errors.New("verification route unavailable")
		}
	}
	if !*probe && !windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("Wintun requires an elevated console")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	lookup, stop := context.WithTimeout(ctx, 8*time.Second)
	ips, err := net.DefaultResolver.LookupNetIP(lookup, "ip4", host)
	stop()
	if err != nil || len(ips) == 0 {
		return errors.New("gateway resolution failed")
	}
	gateway := ips[0].Unmap()
	if !gateway.IsGlobalUnicast() {
		return errors.New("invalid gateway address")
	}
	if err = checkRoute(target, gateway, local); err != nil {
		return err
	}
	idx := uint32(*uplink)
	if idx == 0 && windows.GetBestInterfaceEx(&windows.SockaddrInet4{Addr: gateway.As4()}, &idx) != nil {
		return errors.New("gateway route unavailable")
	}
	nic, err := net.InterfaceByIndex(int(idx))
	if err != nil || nic.Flags&net.FlagUp == 0 {
		return errors.New("underlay unavailable")
	}
	readPath := gatewayPath(gateway, uint32(*uplink))
	var original networkPath
	if !*once && !*probe {
		original = readPath()
		if !original.valid() {
			return errPreflight
		}
	}
	var control func(int) error
	if *uplink != 0 {
		control, err = probeUplink(ctx, nic, host, line.VPNServer, gateway)
		if err != nil {
			if child {
				return errPreflight
			}
			return err
		}
		fmt.Println("uplink_source_and_tls_verified")
		if *probe {
			return nil
		}
	}
	if child {
		if session.stopped() {
			return errCancelled
		}
		if windows.SetEvent(session.verified) != nil {
			return errCancelled
		}
		line.VPNUsername, line.VPNPassword, err = promptLocal(line.VPNServer, session.stopped)
		if err != nil {
			return err
		}
		if session.stopped() {
			return errCancelled
		}
	} else if line.VPNUsername == "" || line.VPNPassword == "" {
		if !term.IsTerminal(int(os.Stdin.Fd())) {
			return errors.New("interactive console required")
		}
		fmt.Printf("Sign in to %s (input hidden)\n", host)
		for _, field := range []struct {
			label string
			value *string
		}{{"Username", &line.VPNUsername}, {"Password", &line.VPNPassword}} {
			if *field.value != "" {
				continue
			}
			fmt.Print(field.label + ": ")
			buf, e := term.ReadPassword(int(os.Stdin.Fd()))
			fmt.Println()
			if e != nil || len(buf) == 0 {
				clear(buf)
				return errors.New("input cancelled")
			}
			*field.value = string(buf)
			clear(buf)
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if (*once || child) && !routeAvailable(target) {
		if child {
			return errRoute
		}
		return errors.New("verification route unavailable")
	}
	if !*once {
		if current := readPath(); !current.valid() || current != original {
			return errPreflight
		}
	}
	client := newClientControlled(target, name, control)
	client.SetDefaultInterface(nic.Name, nic.Index)
	if child && (session.stopped() || windows.SetEvent(session.starting) != nil) {
		return errCancelled
	}
	if err = client.StartResolved(line.VPNServer, gateway.String(), line.VPNUsername, line.VPNPassword, cfg); err != nil {
		if child {
			if e := session.cleanup(client, name, target); e != nil {
				return e
			}
			return errors.New("connection failed")
		}
		if client.Stop() != nil {
			return errors.New("connection failed and cleanup failed")
		}
		return errors.New("connection failed during " + client.StartupStage())
	}
	if child {
		return session.supervise(ctx, client, name, target, original, readPath)
	}
	if *once {
		return verifyAndStop(ctx, client, name, target)
	}
	fmt.Println("VPN and Wintun started. Press Ctrl+C to disconnect.")
	result := watchConnection(ctx, client.ForegroundSessionClosed(), name, target, original, readPath, nil)
	if client.Stop() != nil {
		return errors.New("cleanup failed")
	}
	if result != nil {
		return result
	}
	fmt.Println("disconnected")
	return nil
}

func gatewayHost(server string) (string, error) {
	host := server
	if strings.Contains(server, ":") {
		var err error
		host, _, err = net.SplitHostPort(server)
		if err != nil {
			return "", errors.New("invalid gateway endpoint")
		}
	}
	if host == "" || strings.ContainsAny(host, "/\\@\r\n\t ?#") {
		return "", errors.New("invalid gateway host")
	}
	return host, nil
}

func newClientControlled(target netip.Prefix, name string, control func(int) error) *libbox.Libbox {
	return libbox.NewWintunForegroundWithControl(nil, func(o *tun.Options, _ option.TunPlatformOptions) (tun.Tun, error) {
		if err := validateAdapter(o, target, name); err != nil {
			return nil, err
		}
		routes, err := o.BuildAutoRouteRanges(false)
		if err != nil || len(routes) != 1 || routes[0] != target {
			return nil, errors.New("unexpected Windows route expansion")
		}
		return tun.New(*o)
	}, control)
}
