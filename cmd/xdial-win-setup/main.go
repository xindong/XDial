//go:build windows

package main

import (
	"bytes"
	"compress/gzip"
	"embed"
	"encoding/base64"
	"encoding/binary"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

//go:embed payload/*
var embeddedPayload embed.FS

var appVersion = "0.9.13-win1"

const (
	uninstallRegPath = `Software\Microsoft\Windows\CurrentVersion\Uninstall\XDialWin`
	runRegPath       = `Software\Microsoft\Windows\CurrentVersion\Run`
	runRegValueName  = "XDialWin"

	mbOK        = 0x00000000
	mbOKCancel  = 0x00000001
	mbYesNo     = 0x00000004
	mbIconError = 0x00000010
	mbIconQuest = 0x00000020
	mbIconInfo  = 0x00000040
	idOK        = 1
	idYes       = 6
)

var (
	modUser32          = windows.NewLazySystemDLL("user32.dll")
	procMessageBoxW    = modUser32.NewProc("MessageBoxW")
	modShell32         = windows.NewLazySystemDLL("shell32.dll")
	procSHChangeNotify = modShell32.NewProc("SHChangeNotify")
)

func main() {
	var (
		flagUninstall  = flag.Bool("uninstall", false, "uninstall XDial for Windows")
		flagSilent     = flag.Bool("silent", false, "non-interactive mode (no MessageBox prompts)")
		flagInstallDir = flag.String("install-dir", "", "custom installation directory")
		flagAutoStart  = flag.Bool("autostart", false, "enable launch on Windows sign-in in silent mode")
		flagNoLaunch   = flag.Bool("no-launch", false, "do not launch XDial after installation")
		flagNoReg      = flag.Bool("no-registry", false, "skip Windows registry and shortcuts (for isolated testing)")
		flagPurgeData  = flag.Bool("purge-data", false, "also delete %LOCALAPPDATA%\\XDialWin when uninstalling in silent mode")
	)
	flag.Parse()

	installDir := strings.TrimSpace(*flagInstallDir)
	if installDir == "" {
		base := os.Getenv("LOCALAPPDATA")
		if base == "" {
			base = os.TempDir()
		}
		installDir = filepath.Join(base, "Programs", "XDial")
	}

	if *flagUninstall {
		if err := runUninstall(installDir, *flagSilent, *flagNoReg, *flagPurgeData); err != nil {
			showError(*flagSilent, "XDial 卸載失敗", err.Error())
			os.Exit(1)
		}
		return
	}

	if err := runInstall(installDir, *flagSilent, *flagAutoStart, *flagNoLaunch, *flagNoReg); err != nil {
		showError(*flagSilent, "XDial 安裝失敗", err.Error())
		os.Exit(1)
	}
}

func runInstall(installDir string, silent, autoStart, noLaunch, noReg bool) error {
	if !silent {
		msg := fmt.Sprintf(
			"即將安裝 XDial for Windows (%s)\n\n"+
				"安裝位置：%s\n"+
				"• 無需系統管理員權限\n"+
				"• 自動建立桌面與「開始」選單捷徑\n"+
				"• 支援從 Windows「應用程式與功能」一鍵卸載\n\n"+
				"點擊「確定」開始安裝。",
			appVersion, installDir,
		)
		if messageBox("安裝 XDial for Windows", msg, mbOKCancel|mbIconInfo) != idOK {
			return nil
		}
	}

	// Stop any running XDial.exe gracefully so system proxy is restored and exe can be replaced.
	stopRunningXDial()

	if err := os.MkdirAll(installDir, 0o755); err != nil {
		return fmt.Errorf("建立安裝目錄失敗: %w", err)
	}

	targetExe := filepath.Join(installDir, "XDial.exe")
	if err := extractGzipPayload("payload/XDial.exe.gz", targetExe); err != nil {
		return fmt.Errorf("解壓縮 XDial.exe 失敗: %w", err)
	}

	// Copy bundled or side-by-side company template profile (default-profile.json) if present.
	targetTpl := filepath.Join(installDir, "default-profile.json")
	if tplBytes, err := embeddedPayload.ReadFile("payload/default-profile.json"); err == nil && len(bytes.TrimSpace(tplBytes)) > 0 {
		_ = os.WriteFile(targetTpl, tplBytes, 0o644)
	} else if selfExe, err := os.Executable(); err == nil {
		sideTpl := filepath.Join(filepath.Dir(selfExe), "default-profile.json")
		if raw, err := os.ReadFile(sideTpl); err == nil && len(bytes.TrimSpace(raw)) > 0 {
			_ = os.WriteFile(targetTpl, raw, 0o644)
		}
	}

	// Install self as Uninstaller so Windows Apps & Features can cleanly uninstall.
	uninstallerPath := filepath.Join(installDir, "XDial-Uninstall.exe")
	if selfExe, err := os.Executable(); err == nil {
		if !samePath(selfExe, uninstallerPath) {
			if err := copyFileAtomic(selfExe, uninstallerPath); err != nil {
				return fmt.Errorf("寫入卸載程式失敗: %w", err)
			}
		}
	}

	if !noReg {
		wantAutoStart := autoStart
		if !silent {
			wantAutoStart = messageBox(
				"開機自動啟動",
				"是否設定 Windows 登入時自動啟動 XDial（靜默駐留系統托盤）？",
				mbYesNo|mbIconQuest,
			) == idYes
		}
		if err := setAutoStart(targetExe, wantAutoStart); err != nil {
			return fmt.Errorf("設定開機自動啟動失敗: %w", err)
		}
		if err := registerUninstallEntry(installDir, targetExe, uninstallerPath); err != nil {
			return fmt.Errorf("註冊 Windows 應用程式資訊失敗: %w", err)
		}
		if err := createShortcuts(targetExe, uninstallerPath); err != nil {
			return fmt.Errorf("建立桌面與開始選單捷徑失敗: %w", err)
		}
	}

	if !noLaunch {
		cmd := exec.Command(targetExe, "--open-ui")
		cmd.Dir = installDir
		_ = cmd.Start()
	}

	if !silent {
		messageBox(
			"XDial 安裝完成",
			fmt.Sprintf("XDial for Windows (%s) 已成功安裝！\n\n已自動啟動 XDial 並預設開啟 TUN 模式（供遊戲與公司內網分流）。\n若 Windows 跳出系統管理員權限視窗，請按「是」，接著在控制面板填入自己的公司 AD 帳密即可一鍵連線。", appVersion),
			mbOK|mbIconInfo,
		)
	}
	return nil
}

func runUninstall(installDir string, silent, noReg, purgeData bool) error {
	if !silent {
		if messageBox(
			"卸載 XDial for Windows",
			fmt.Sprintf("確定要從此電腦移除 XDial for Windows 嗎？\n\n安裝目錄：%s", installDir),
			mbOKCancel|mbIconQuest,
		) != idOK {
			return nil
		}
	}

	stopRunningXDial()

	if !noReg {
		_ = setAutoStart("", false)
		_ = registry.DeleteKey(registry.CURRENT_USER, uninstallRegPath)
		removeShortcuts()
	}

	wantPurge := purgeData
	dataDir := userDataDir()
	if !silent && dataDir != "" {
		if _, err := os.Stat(dataDir); err == nil {
			wantPurge = messageBox(
				"移除個人配置與帳密？",
				fmt.Sprintf("是否一併刪除個人 VPN 配置與日誌？\n(%s)\n\n選擇「否」可保留配置供日後重新安裝使用。", dataDir),
				mbYesNo|mbIconQuest,
			) == idYes
		}
	}
	if wantPurge && dataDir != "" {
		_ = os.RemoveAll(dataDir)
	}

	_ = os.Remove(filepath.Join(installDir, "XDial.exe"))
	_ = os.Remove(filepath.Join(installDir, "default-profile.json"))

	// Schedule removal of installDir (including running XDial-Uninstall.exe) right after process exit.
	if selfExe, err := os.Executable(); err == nil && strings.HasPrefix(strings.ToLower(selfExe), strings.ToLower(installDir)) {
		scheduleDirCleanup(installDir)
	} else {
		_ = os.RemoveAll(installDir)
	}

	if !silent {
		messageBox("卸載完成", "XDial for Windows 已完成移除。", mbOK|mbIconInfo)
	}
	return nil
}

func extractGzipPayload(embedPath, dstPath string) error {
	f, err := embeddedPayload.Open(embedPath)
	if err != nil {
		return err
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()

	tmpPath := dstPath + ".tmp"
	out, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, gz); err != nil {
		_ = out.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return replaceFileWithRetry(tmpPath, dstPath)
}

func replaceFileWithRetry(tmpPath, dstPath string) error {
	var lastErr error
	for i := 0; i < 24; i++ {
		_ = os.Remove(dstPath)
		if err := os.Rename(tmpPath, dstPath); err == nil {
			return nil
		} else {
			lastErr = err
		}
		time.Sleep(250 * time.Millisecond)
	}
	_ = os.Remove(tmpPath)
	return lastErr
}

func copyFileAtomic(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return replaceFileWithRetry(tmp, dst)
}

func stopRunningXDial() {
	// 1. Try graceful HTTP /api/quit so Windows System Proxy and Wintun are restored cleanly
	// (works even when the running XDial.exe is elevated for TUN mode).
	dataDir := userDataDir()
	if dataDir != "" {
		urlFile := filepath.Join(dataDir, "dashboard.url")
		if raw, err := os.ReadFile(urlFile); err == nil {
			full := strings.TrimSpace(string(raw))
			if idx := strings.Index(full, "?token="); idx > 0 {
				base := full[:idx]
				token := full[idx+len("?token="):]
				req, err := http.NewRequest(http.MethodPost, base+"api/quit", nil)
				if err == nil {
					req.Header.Set("X-XDial-Token", token)
					client := &http.Client{Timeout: 3 * time.Second}
					if resp, err := client.Do(req); err == nil {
						_ = resp.Body.Close()
						for i := 0; i < 24; i++ {
							time.Sleep(250 * time.Millisecond)
							if _, statErr := os.Stat(urlFile); os.IsNotExist(statErr) {
								time.Sleep(400 * time.Millisecond)
								break
							}
						}
					}
				}
			}
		}
	}
	// 2. Fallback: ensure non-elevated XDial.exe is terminated so binary replacement succeeds.
	cmd := exec.Command("taskkill.exe", "/F", "/IM", "XDial.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	_ = cmd.Run()
	time.Sleep(400 * time.Millisecond)
}

func setAutoStart(targetExe string, enable bool) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runRegPath, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if !enable {
		err := k.DeleteValue(runRegValueName)
		if err == registry.ErrNotExist {
			return nil
		}
		return err
	}
	return k.SetStringValue(runRegValueName, fmt.Sprintf(`"%s"`, targetExe))
}

func registerUninstallEntry(installDir, targetExe, uninstallerPath string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, uninstallRegPath, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()

	var sizeKB uint32 = 50000
	if fi, err := os.Stat(targetExe); err == nil {
		sizeKB = uint32(fi.Size() / 1024)
	}

	_ = k.SetStringValue("DisplayName", "XDial for Windows")
	_ = k.SetStringValue("DisplayVersion", appVersion)
	_ = k.SetStringValue("Publisher", "XDial")
	_ = k.SetStringValue("InstallLocation", installDir)
	_ = k.SetStringValue("DisplayIcon", targetExe+",0")
	_ = k.SetStringValue("UninstallString", fmt.Sprintf(`"%s" --uninstall`, uninstallerPath))
	_ = k.SetDWordValue("EstimatedSize", sizeKB)
	_ = k.SetDWordValue("NoModify", 1)
	_ = k.SetDWordValue("NoRepair", 1)
	return nil
}

func windowsDesktopDir() string {
	if p, err := windows.KnownFolderPath(windows.FOLDERID_Desktop, 0); err == nil && strings.TrimSpace(p) != "" {
		return p
	}
	return filepath.Join(os.Getenv("USERPROFILE"), "Desktop")
}

func windowsStartMenuProgramsDir() string {
	if p, err := windows.KnownFolderPath(windows.FOLDERID_Programs, 0); err == nil && strings.TrimSpace(p) != "" {
		return p
	}
	return filepath.Join(os.Getenv("APPDATA"), "Microsoft", "Windows", "Start Menu", "Programs")
}

func encodePowerShellUTF16LE(script string) string {
	u16 := utf16.Encode([]rune(script))
	buf := make([]byte, len(u16)*2)
	for i, v := range u16 {
		binary.LittleEndian.PutUint16(buf[i*2:], v)
	}
	return base64.StdEncoding.EncodeToString(buf)
}

func notifyShellIconRefresh() {
	const (
		shcneAssocChanged = 0x08000000
		shcnfIDList       = 0x0000
	)
	_, _, _ = procSHChangeNotify.Call(shcneAssocChanged, shcnfIDList, 0, 0)
}

func createShortcuts(targetExe, uninstallerPath string) error {
	desktopDir := windowsDesktopDir()
	startMenuDir := filepath.Join(windowsStartMenuProgramsDir(), "XDial")
	_ = os.MkdirAll(desktopDir, 0o755)
	_ = os.MkdirAll(startMenuDir, 0o755)

	// Clean up stale shortcut in legacy %USERPROFILE%\Desktop if Desktop is redirected (e.g. OneDrive).
	legacyDesktop := filepath.Join(os.Getenv("USERPROFILE"), "Desktop")
	if legacyDesktop != "" && !samePath(legacyDesktop, desktopDir) {
		_ = os.Remove(filepath.Join(legacyDesktop, "XDial.lnk"))
	}

	script := fmt.Sprintf(`
$ErrorActionPreference = 'Stop'
$ws = New-Object -ComObject WScript.Shell
$s1 = $ws.CreateShortcut('%s')
$s1.TargetPath = '%s'
$s1.Arguments = '--open-ui'
$s1.WorkingDirectory = '%s'
$s1.IconLocation = '%s,0'
$s1.Description = 'XDial for Windows'
$s1.Save()

$s2 = $ws.CreateShortcut('%s')
$s2.TargetPath = '%s'
$s2.Arguments = '--open-ui'
$s2.WorkingDirectory = '%s'
$s2.IconLocation = '%s,0'
$s2.Description = 'XDial for Windows'
$s2.Save()

$s3 = $ws.CreateShortcut('%s')
$s3.TargetPath = '%s'
$s3.Arguments = '--uninstall'
$s3.WorkingDirectory = '%s'
$s3.IconLocation = '%s,0'
$s3.Description = '卸載 XDial for Windows'
$s3.Save()
`,
		escapePS(filepath.Join(desktopDir, "XDial.lnk")),
		escapePS(targetExe),
		escapePS(filepath.Dir(targetExe)),
		escapePS(targetExe),
		escapePS(filepath.Join(startMenuDir, "XDial.lnk")),
		escapePS(targetExe),
		escapePS(filepath.Dir(targetExe)),
		escapePS(targetExe),
		escapePS(filepath.Join(startMenuDir, "卸載 XDial.lnk")),
		escapePS(uninstallerPath),
		escapePS(filepath.Dir(uninstallerPath)),
		escapePS(uninstallerPath),
	)

	cmd := exec.Command("powershell.exe", "-NoProfile", "-WindowStyle", "Hidden", "-EncodedCommand", encodePowerShellUTF16LE(script))
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	notifyShellIconRefresh()
	return nil
}

func removeShortcuts() {
	desktopLnk := filepath.Join(windowsDesktopDir(), "XDial.lnk")
	legacyDesktopLnk := filepath.Join(os.Getenv("USERPROFILE"), "Desktop", "XDial.lnk")
	startMenuDir := filepath.Join(windowsStartMenuProgramsDir(), "XDial")
	_ = os.Remove(desktopLnk)
	_ = os.Remove(legacyDesktopLnk)
	_ = os.RemoveAll(startMenuDir)
	notifyShellIconRefresh()
}

func scheduleDirCleanup(dir string) {
	cmd := exec.Command("cmd.exe", "/C", fmt.Sprintf(`ping -n 3 127.0.0.1 >nul & rmdir /S /Q "%s"`, dir))
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	_ = cmd.Start()
}

func userDataDir() string {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		return ""
	}
	return filepath.Join(base, "XDialWin")
}

func samePath(a, b string) bool {
	ca, _ := filepath.Abs(a)
	cb, _ := filepath.Abs(b)
	return strings.EqualFold(ca, cb)
}

func escapePS(s string) string {
	return strings.ReplaceAll(s, "'", "''")
}

func messageBox(title, body string, flags uint32) int {
	tPtr, _ := syscall.UTF16PtrFromString(title)
	bPtr, _ := syscall.UTF16PtrFromString(body)
	r, _, _ := procMessageBoxW.Call(
		0,
		uintptr(unsafe.Pointer(bPtr)),
		uintptr(unsafe.Pointer(tPtr)),
		uintptr(flags),
	)
	return int(r)
}

func showError(silent bool, title, body string) {
	if silent {
		fmt.Fprintf(os.Stderr, "%s: %s\n", title, body)
		return
	}
	messageBox(title, body, mbOK|mbIconError)
}
