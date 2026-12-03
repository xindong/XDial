//go:build windows

package main

import (
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func main() {
	var (
		flagPort          = flag.Int("port", 0, "local mixed proxy port (overrides saved setting)")
		flagDataDir       = flag.String("data-dir", "", "data directory (default: %LOCALAPPDATA%\\XDialWin)")
		flagProfile       = flag.String("profile", "", "import XDial profile JSON file on startup")
		flagScenario      = flag.String("scenario", "", "select scenario ID on startup")
		flagAutoConnect   = flag.Bool("auto-connect", false, "connect immediately on startup")
		flagSysProxy      = flag.Bool("system-proxy", false, "enable Windows system proxy after auto-connect")
		flagTUN           = flag.Bool("tun", false, "enable Wintun TUN mode on startup (requires Administrator)")
		flagNoAutoElevate = flag.Bool("no-auto-elevate", false, "do not trigger UAC elevation automatically on startup")
		flagReplace       = flag.Bool("replace-instance", false, "ask running XDial instance to exit and take over")
		flagOpenUI        = flag.Bool("open-ui", false, "open dashboard window on startup")
		flagNoTray        = flag.Bool("no-tray", false, "run without Windows system tray (headless/CLI mode)")
	)
	flag.Parse()

	dataDir := *flagDataDir
	if dataDir == "" {
		base := os.Getenv("LOCALAPPDATA")
		if base == "" {
			base = os.TempDir()
		}
		dataDir = filepath.Join(base, "XDialWin")
	}

	var mutexHandle windows.Handle
	if !*flagNoTray {
		if *flagReplace {
			requestPreviousInstanceQuit(dataDir)
		}
		var alreadyRunning bool
		attempts := 1
		if *flagReplace {
			attempts = 30
		}
		for i := 0; i < attempts; i++ {
			mutexHandle, alreadyRunning = acquireSingleInstanceMutex()
			if !alreadyRunning {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
		if alreadyRunning {
			// If a previous instance is running, open its dashboard URL if recorded.
			if raw, err := os.ReadFile(filepath.Join(dataDir, "dashboard.url")); err == nil && len(raw) > 0 {
				openDashboardWindow(string(raw))
			}
			return
		}
	}

	ctrl, err := NewAppController(dataDir, nil)
	if err != nil {
		if mutexHandle != 0 {
			_ = windows.CloseHandle(mutexHandle)
		}
		fmt.Fprintf(os.Stderr, "XDial init error: %v\n", err)
		os.Exit(1)
	}

	// If TUN mode is enabled (including default on fresh install for game split-routing),
	// automatically prompt UAC elevation once on startup so XdialTun works out of the box.
	// If the user cancels UAC, fall back gracefully to non-elevated proxy mode.
	if !*flagNoTray && !*flagNoAutoElevate && (*flagTUN || ctrl.Status().TUNMode) && !isProcessElevated() {
		elevArgs := []string{"--tun", "--no-auto-elevate", "--replace-instance"}
		if *flagOpenUI {
			elevArgs = append(elevArgs, "--open-ui")
		}
		if *flagAutoConnect {
			elevArgs = append(elevArgs, "--auto-connect")
		}
		if *flagSysProxy {
			elevArgs = append(elevArgs, "--system-proxy")
		}
		if *flagPort > 0 {
			elevArgs = append(elevArgs, fmt.Sprintf("--port=%d", *flagPort))
		}
		if *flagDataDir != "" {
			elevArgs = append(elevArgs, "--data-dir="+*flagDataDir)
		}
		if *flagProfile != "" {
			elevArgs = append(elevArgs, "--profile="+*flagProfile)
		}
		if *flagScenario != "" {
			elevArgs = append(elevArgs, "--scenario="+*flagScenario)
		}
		if mutexHandle != 0 {
			_ = windows.CloseHandle(mutexHandle)
			mutexHandle = 0
		}
		if err := relaunchElevated(elevArgs); err == nil {
			ctrl.Shutdown()
			return
		} else {
			ctrl.logf("WARN", "啟動時未取得管理員權限，暫以本地代理模式運行（可於面板再開啟 TUN）: %v", err)
			mutexHandle, _ = acquireSingleInstanceMutex()
		}
	}

	if mutexHandle != 0 {
		defer windows.CloseHandle(mutexHandle)
	}
	defer ctrl.Shutdown()

	if *flagPort > 0 {
		if err := ctrl.UpdateSettings(*flagPort, ctrl.Status().AutoSystemProxy); err != nil {
			ctrl.logf("WARN", "命令列 --port 無效: %v", err)
		}
	}
	if *flagProfile != "" {
		if err := ctrl.LoadProfileFromFile(*flagProfile); err != nil {
			fmt.Fprintf(os.Stderr, "load profile %s: %v\n", *flagProfile, err)
			os.Exit(1)
		}
	}
	if *flagScenario != "" {
		if err := ctrl.SelectScenario(*flagScenario); err != nil {
			fmt.Fprintf(os.Stderr, "select scenario %s: %v\n", *flagScenario, err)
			os.Exit(1)
		}
	}

	if *flagTUN && isProcessElevated() {
		ctrl.mu.Lock()
		ctrl.settings.TUNMode = true
		_ = ctrl.saveSettingsLocked()
		ctrl.mu.Unlock()
	}

	var tray *TrayApp
	quitCh := make(chan struct{}, 1)
	requestQuit := func() {
		select {
		case quitCh <- struct{}{}:
		default:
		}
		if tray != nil {
			tray.RequestQuit()
		}
	}
	ctrl.SetOnRequestQuit(requestQuit)

	dashboard, err := StartDashboardServer(ctrl, requestQuit)
	if err != nil {
		fmt.Fprintf(os.Stderr, "start dashboard error: %v\n", err)
		os.Exit(1)
	}
	defer dashboard.Close()

	dashboardURL := dashboard.URL()
	urlFile := filepath.Join(dataDir, "dashboard.url")
	_ = os.WriteFile(urlFile, []byte(dashboardURL), 0o600)
	defer os.Remove(urlFile)

	ctrl.logf("INFO", "控制面板已啟動: %s", dashboardURL)

	if *flagAutoConnect {
		if err := ctrl.Connect(); err != nil {
			ctrl.logf("ERROR", "自動連線失敗: %v", err)
			if *flagNoTray {
				fmt.Fprintf(os.Stderr, "connect error: %v\n", err)
				os.Exit(1)
			}
		} else if *flagSysProxy {
			if err := ctrl.SetSystemProxy(true); err != nil {
				ctrl.logf("WARN", "開啟系統代理失敗: %v", err)
			}
		}
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		requestQuit()
	}()

	if *flagNoTray {
		fmt.Printf("XDial Windows (headless)\n")
		fmt.Printf("Dashboard: %s\n", dashboardURL)
		if addr := ctrl.Status().ProxyAddr; addr != "" {
			fmt.Printf("Local Proxy (HTTP + SOCKS5): %s\n", addr)
		}
		<-quitCh
		return
	}

	tray = NewTrayApp(ctrl, dashboardURL)
	ctrl.SetOnChange(tray.NotifyRefresh)

	if *flagOpenUI {
		go openDashboardWindow(dashboardURL)
	}

	if err := tray.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "tray error: %v\n", err)
		os.Exit(1)
	}
}

func acquireSingleInstanceMutex() (windows.Handle, bool) {
	name, err := syscall.UTF16PtrFromString("Local\\XDialWinTrayMutex")
	if err != nil {
		return 0, false
	}
	h, err := windows.CreateMutex(nil, false, name)
	if err != nil {
		if err == windows.ERROR_ALREADY_EXISTS {
			if h != 0 {
				_ = windows.CloseHandle(h)
			}
			return 0, true
		}
		return 0, false
	}
	_ = unsafe.Pointer(name)
	return h, false
}

func requestPreviousInstanceQuit(dataDir string) {
	raw, err := os.ReadFile(filepath.Join(dataDir, "dashboard.url"))
	if err != nil {
		return
	}
	full := strings.TrimSpace(string(raw))
	idx := strings.Index(full, "?token=")
	if idx <= 0 {
		return
	}
	base := full[:idx]
	token := full[idx+len("?token="):]
	req, err := http.NewRequest(http.MethodPost, base+"api/quit", nil)
	if err != nil {
		return
	}
	req.Header.Set("X-XDial-Token", token)
	client := &http.Client{Timeout: 2 * time.Second}
	if resp, err := client.Do(req); err == nil {
		_ = resp.Body.Close()
	}
}
