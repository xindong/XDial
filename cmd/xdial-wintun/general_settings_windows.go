package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func generalSnapshot() generalState {
	st := generalState{
		managed:      installedHome(),
		serviceReady: brokerPID() != 0,
		login:        loginEnabled(),
		prefs:        loadStartup(),
		wifiDenied:   wifi.denied,
		wifiRead:     wifi.last.name != "",
		wifiChecking: wifi.pending != nil && wifi.last.name == "" && !wifi.denied,
		version:      settingsVersion(),

		updates: currentUpdateRow(),
	}
	if rev := runningRevision(); rev != "unknown" {
		st.revision = rev[:7]
	}
	if tray.homeSession && tray.phase == trayOnline {
		st.connected = true
		st.sessionSOCKS = home.facts.socksPort
		st.socksListening, st.socksKnown = socksShareListening(st.sessionSOCKS)
	}
	return st
}

// generalAct runs one click on a 通用 row. Toggles save at once, like the
// Mac window; rows that change the system always ask first.
func generalAct(r generalRow) {
	if r.disabled || r.note || previewOnly() || tray.previewLocked {
		return
	}
	prefs := loadStartup()
	save := func() {
		if saveStartup(prefs) != nil {
			showError(errChanged)
		}
	}
	switch r.key {
	case keyLogin:
		if setLoginEnabled(!r.on) != nil {
			showError(errors.New("无法修改当前用户的启动项。"))
		}
	case keyAutoConnect:
		prefs.AutoConnect = !r.on
		save()
	case keyNotifyDrop:
		prefs.NotifyDisconnect = !r.on
		save()
	case keyNotifyScene:
		prefs.NotifyScenario = !r.on
		save()
	case keyNotifyNetwork:
		prefs.NotifyNetwork = !r.on
		save()
	case keySOCKSShare:
		prefs.SOCKSShare = !r.on
		save()
	case keySOCKSPort:
		editSOCKSPort(prefs)
	case keyTraffic:
		prefs.HideTraffic = r.on
		save()
		refreshTray()
	case keyAppearance:
		chooseAppearance()
	case keyLanguage:
		chooseLanguage()
	case keyIngress:
		pickForWindow(dialogOwner(), []menuItem{{title: "接管系统", checked: true}, {title: "仅 SOCKS5（Windows 版暂未提供）", disabled: true}})
	case keyLocation:
		openLocationSettings()
	case keyInstall:
		showInstallStatus()
	case keyUpdates:
		updateAct()
	case keyUninstall:
		if message("卸载 XDial", tr("将打开 Windows「已安装的应用」。在列表中找到「XDial」并选择卸载，卸载需要管理员确认。\n\n卸载会移除网卡服务和程序文件。配置库和已保存的账号默认保留；如需一并删除，请先退出托盘，再在卸载向导中勾选「删除所有数据（配置和已保存的账号）」。",
			"Windows Installed apps will open. Find “XDial” in the list and choose Uninstall; Windows asks for administrator approval.\n\nUninstalling removes the adapter service and program files. The configuration library and saved accounts are kept by default; to delete them too, quit the tray first, then select “删除所有数据（配置和已保存的账号）” in the uninstall wizard."), 0x124) {
			shell32.NewProc("ShellExecuteW").Call(0, uintptr(unsafe.Pointer(wide("open"))), uintptr(unsafe.Pointer(wide("ms-settings:appsfeatures"))), 0, 0, 1)
		}
	}
}

// editSOCKSPort asks for a new local SOCKS5 port. Like the Mac it accepts
// 1024–65535; the running session keeps its port until the next connection.
func editSOCKSPort(prefs startupPrefs) {
	fields := []formField{{Label: "SOCKS5 端口（1024–65535）", Value: strconv.Itoa(prefs.socksPort())}}
	for editForm(dialogOwner(), "本机 SOCKS5 端口", "只监听 127.0.0.1，下次连接时生效。", fields) {
		port, ok := parseSOCKSPort(fields[0].Value)
		if !ok {
			showError(errors.New("端口需在 1024–65535 之间"))
			continue
		}
		prefs.SOCKSPort = port
		if saveStartup(prefs) != nil {
			showError(errChanged)
		}
		return
	}
}

func showInstallStatus() {
	kind := "便携版：未安装网卡服务，每次连接都需要管理员授权。"
	if installedHome() {
		kind = "XDial"
		if brokerPID() != 0 {
			kind += " · 服务运行中"
		} else {
			kind += " · 服务未运行"
		}
	}
	exe, _ := os.Executable()
	dir, _ := editionDir()
	maintain := "修复或升级：先在 Windows「已安装的应用」中卸载当前版本，再运行新的安装器。"
	if installedHome() {
		maintain = "升级或修复：直接运行同版别的安装器。它会退出托盘、替换程序并重启网卡服务，保留账号、配置和服务绑定的用户。"
	}
	message("安装与维护", fmt.Sprintf("%s\n%s\n\n程序：%s\n配置：%s\n\n%s", diagnosticVersion(), kind, exe, dir, maintain), 0x40)
}

// Windows shows a tray balloon as a system notification. Each kind is off
// until the user turns it on under 启动与连接.
func notifyUser(on bool, title, body string) {
	if !on || tray.hwnd == 0 || tray.quitting {
		return
	}
	updates.balloon = false // a later balloon replaces the update notice
	n := trayNotification()
	n.Flags |= 0x10 // NIF_INFO
	n.InfoFlags = 1 // NIIF_INFO
	t, _ := windows.UTF16FromString(uiText(title))
	b, _ := windows.UTF16FromString(uiText(body))
	copy(n.InfoTitle[:len(n.InfoTitle)-1], t)
	copy(n.Info[:len(n.Info)-1], b)
	shell32.NewProc("Shell_NotifyIconW").Call(1, uintptr(unsafe.Pointer(&n)))
}

func sceneTitle(id string) string {
	for _, sc := range tray.catalog.scenes {
		if sc.id == id {
			return sc.name
		}
	}
	return ""
}

var networkWatch struct {
	last string
	next time.Time
}

// Compare the physical path every few seconds. Only a change between two
// usable networks is announced; losing the network is shown in the panel.
func watchNetwork() {
	now := time.Now()
	if now.Before(networkWatch.next) || tray.quitting {
		return
	}
	networkWatch.next = now.Add(3 * time.Second)
	id := underlayID()
	if id == "" {
		return
	}
	prev := networkWatch.last
	networkWatch.last = id
	if prev == "" || prev == id {
		return
	}
	// Wake the Wi-Fi survey immediately after a physical network change. The
	// Mac path reevaluates on the network event instead of waiting for the
	// regular survey interval, including while a tunnel is already online.
	if tray.catalog.automatic {
		cancelObservation()
		wifi.last = wifiReading{}
		wifi.until = time.Time{}
		wifi.next = time.Time{}
	}
	body := "已切换到新的网络"
	if wifi.last.name != "" {
		body = "当前 Wi-Fi：" + wifi.last.name
	}
	notifyUser(loadStartup().NotifyNetwork, "网络已变化", body)
}
