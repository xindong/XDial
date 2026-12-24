package main

import (
	"errors"
	"fmt"
	"golang.org/x/sys/windows"
	"os"
	"runtime"
	"time"
	"unsafe"
)

var user32 = windows.NewLazySystemDLL("user32.dll")
var shell32 = windows.NewLazySystemDLL("shell32.dll")

const trayMessage = 0x8001

var tray struct {
	homeSession bool
	latencyDemo latencyJobs
	traffic     trafficMeter
	diagnostic  diagnostics
	trayView
	catalog                             catalog
	sample                              string
	previewLocked                       bool
	session                             traySession
	options                             trayOptions
	hwnd, idleIcon, onlineIcon, restart uintptr
	dpi                                 int32
	checking, menu, quitting, reopen    bool
	dismissed, lastPoll                 time.Time
}

func previewOnly() bool { return tray.options.dir == "" }
func trayLabels() (string, string) {
	if homeMode() {
		if title, hint, ok := recoveryLabels(); ok {
			return title, hint
		}
		if tray.phase == trayStarting {
			return "连接中", "正在建立 VPN 隧道"
		}
		if tray.phase == trayOnline && lineAlert != "" {
			// The band under the dial names the lines, as on the Mac.
			_, elapsed := tray.labels(time.Now())
			return "已连接 · 线路异常", elapsed
		}
		if livePending() {
			_, elapsed := tray.labels(time.Now())
			return "已连接 · 修改待应用", livePendingHint + " · " + elapsed
		}
		return tray.labels(time.Now())
	}
	if previewOnly() {
		if tray.phase == trayOnline {
			return "连接态预览", "未发起网络连接"
		}
		return "离线预览", "点按拨盘切换外观"
	}
	if !tray.options.target.IsValid() {
		return "仅管理配置", "点按拨盘设置出口"
	}
	if tray.phase == trayOnline && tray.checking {
		return "核对网络", "等待原出口恢复"
	}
	if tray.phase == trayStarting {
		switch {
		case tray.diagnostic.seen(startingTunnel):
			return "连接中", "正在建立单目标隧道"
		case tray.diagnostic.seen(uplinkVerified):
			return "连接中", "预检通过，请在本机登录"
		case tray.diagnostic.seen(workerStarted):
			return "连接中", "正在检查线路与出口"
		}
	}
	title, hint := tray.labels(time.Now())
	if tray.options.rules && tray.phase == trayOnline {
		title = "网段已启用"
	}
	return title, hint
}
func trayNotification() notifyIcon {
	n := notifyIcon{Wnd: windows.Handle(tray.hwnd), ID: 1, Flags: 7, Callback: trayMessage, Icon: windows.Handle(tray.idleIcon)}
	n.Size = uint32(unsafe.Sizeof(n))
	status, _ := trayLabels()
	online := tray.phase == trayOnline
	if d := loginWindow; d != nil && d.notice != noticeNone {
		status = d.notice.title(d.scoped)
		online = d.notice == noticeOnline
	}
	if online {
		n.Icon = windows.Handle(tray.onlineIcon)
	}
	status = uiText(status)
	text := "XDial " + panelVersion() + " · " + status
	if online && !loadStartup().HideTraffic {
		down, up := tray.traffic.rates(time.Now())
		text = "XDial · " + status + "\n↓ " + down + "  ↑ " + up
	}
	tip, _ := windows.UTF16FromString(text)
	if len(tip) > len(n.Tip) {
		tip = append(tip[:len(n.Tip)-1], 0)
	}
	copy(n.Tip[:], tip)
	return n
}
func notifyTray(op uintptr) bool {
	n := trayNotification()
	ok, _, _ := shell32.NewProc("Shell_NotifyIconW").Call(op, uintptr(unsafe.Pointer(&n)))
	return ok != 0
}
func refreshTray() {
	if tray.hwnd != 0 {
		notifyTray(1)
		user32.NewProc("InvalidateRect").Call(tray.hwnd, 0, 0)
	}
}
func visible() bool { v, _, _ := user32.NewProc("IsWindowVisible").Call(tray.hwnd); return v != 0 }
func showTray() {
	layoutPanel()
	user32.NewProc("ShowWindow").Call(tray.hwnd, 5)
	user32.NewProc("SetForegroundWindow").Call(tray.hwnd)
	user32.NewProc("InvalidateRect").Call(tray.hwnd, 0, 0)
}
func hideTray() { user32.NewProc("ShowWindow").Call(tray.hwnd, 0) }
func stopTray() {
	// An explicit stop also cancels a switch awaiting adapter cleanup.
	cancelObservation()
	wifi.pendingScene, wifi.confirming = "", ""
	wifi.resources = nil
	if tray.homeSession || recState().desired {
		recoveryStop()
		rec.stopped = ""
	}
	if !tray.homeSession && tray.phase == trayOnline && tray.session.proc != 0 {
		sampleTraffic()
	}
	if tray.session.stop != 0 && windows.SetEvent(tray.session.stop) == nil {
		tray.diagnostic.record(stopRequested, time.Now())
		tray.traffic.live = false
		tray.stopping()
		refreshTray()
	}
}
func exitTray() {
	if loginWindow != nil {
		tray.quitting = true
		loginWindow.requestClose()
		return
	}
	tray.latencyDemo = latencyJobs{}
	recoveryStop()
	if tray.session.proc != 0 || tray.phase == trayStarting {
		tray.quitting = true
		stopTray()
		return
	}
	user32.NewProc("DestroyWindow").Call(tray.hwnd)
}
func toggleConnection() {
	if homeMode() {
		homeDial()
		return
	}
	startOrStop(false)
}
func startOrStop(rules bool) {
	if rules && (previewOnly() || !tray.canStart()) {
		return
	}
	if tray.menu || formDraft != nil {
		return
	}
	if previewOnly() {
		if tray.phase == trayOnline {
			tray.phase = trayIdle
		} else {
			tray.phase = trayOnline
		}
		refreshTray()
		return
	}
	if tray.phase == trayOnline || tray.phase == trayStarting {
		stopTray()
		return
	}
	if !tray.canStart() || tray.quitting {
		return
	}
	if !tray.options.target.IsValid() {
		setupTray()
		return
	}
	current, err := catalogFor(tray.options.dir)
	if err != nil {
		showError(err)
		return
	}
	if current.revision != tray.catalog.revision {
		tray.catalog = current
		refreshTray()
		showError(errChanged)
		return
	}
	if !current.selected().usable() {
		showError(errors.New("当前场景没有可用且校验证书的 VPN 线路，请先检查场景与线路。"))
		return
	}
	if !tray.start() {
		return
	}
	tray.options.rules = rules
	tray.checking = false
	tray.traffic = trafficMeter{}
	tray.lastPoll = time.Time{}
	tray.diagnostic = diagnostics{}
	tray.diagnostic.record(requestLaunch, time.Now())
	refreshTray()
	if e := tray.session.launch(tray.hwnd, tray.options); e != nil {
		tray.session.close()
		tray.finish(tray.diagnostic.finish(uint32(trayExit(e)), time.Now()))
		if errors.Is(e, errScopedRules) || errors.Is(e, errChanged) {
			tray.detail = "请检查场景网段规则"
			showError(e)
		} else if !errors.Is(e, errCancelled) {
			tray.detail = "未能启动连接进程"
		}
		refreshTray()
		if tray.quitting {
			exitTray()
		}
		return
	}
	tray.diagnostic.record(workerStarted, time.Now())
	if tray.quitting {
		stopTray()
	}
}
func pollTray() {
	if tray.homeSession {
		pollHome()
		return
	}
	s := &tray.session
	if s.proc == 0 {
		return
	}
	r, e := windows.WaitForSingleObject(s.proc, 0)
	if e != nil {
		stopTray()
		return
	}
	before := tray.diagnostic.n
	s.observe(&tray.diagnostic, time.Now())
	if before != tray.diagnostic.n && tray.phase == trayStarting {
		refreshTray()
	}
	if r == windows.WAIT_OBJECT_0 {
		var code uint32
		if windows.GetExitCodeProcess(s.proc, &code) != nil || code > exitMoved {
			code = exitCleanup
		}
		s.close()
		tray.traffic.live = false
		tray.finish(tray.diagnostic.finish(code, time.Now()))
		refreshTray()
		if tray.quitting && tray.phase != trayUnverified {
			exitTray()
			return
		}
		tray.quitting = false
		showTray()
		return
	}
	if tray.phase == trayStarting {
		if r, e := windows.WaitForSingleObject(s.ready, 0); e == nil && r == windows.WAIT_OBJECT_0 {
			tray.ready(time.Now())
			refreshTray()
			showTray()
		}
	}
	if tray.phase == trayOnline && tray.checking != s.rechecking() {
		tray.checking = !tray.checking
		if tray.checking {
			tray.traffic.observe(time.Now(), trafficSample{})
		}
		refreshTray()
	}
	if tray.phase == trayOnline && !tray.checking && time.Since(tray.lastPoll) >= time.Second {
		tray.lastPoll = time.Now()
		sampleTraffic()
		if !loadStartup().HideTraffic {
			notifyTray(1)
		}
		if !visible() {
			return
		}
		user32.NewProc("InvalidateRect").Call(tray.hwnd, 0, 0)
	}
}

// The panel's ellipsis button matches the Mac panel: it only quits. The
// full command menu stays on the notification-area icon's right click.
func quitMenu() {
	if tray.menu || formDraft != nil {
		return
	}
	tray.menu = true
	defer func() { tray.menu = false }()
	menu, _, _ := user32.NewProc("CreatePopupMenu").Call()
	if menu == 0 {
		return
	}
	defer user32.NewProc("DestroyMenu").Call(menu)
	user32.NewProc("AppendMenuW").Call(menu, 0, 5, uintptr(unsafe.Pointer(wide(uiText("退出 XDial")))))
	var pt point
	user32.NewProc("GetCursorPos").Call(uintptr(unsafe.Pointer(&pt)))
	user32.NewProc("SetForegroundWindow").Call(tray.hwnd)
	choice, _, _ := user32.NewProc("TrackPopupMenu").Call(menu, 0x182, uintptr(pt.X), uintptr(pt.Y), 0, tray.hwnd, 0)
	tray.menu = false
	if choice == 5 {
		exitTray()
	}
}
func trayMenu() {
	if tray.menu || formDraft != nil {
		return
	}
	tray.menu = true
	defer func() { tray.menu = false }()
	menu, _, _ := user32.NewProc("CreatePopupMenu").Call()
	if menu == 0 {
		return
	}
	defer user32.NewProc("DestroyMenu").Call(menu)
	add := func(n uintptr, label string) {
		user32.NewProc("AppendMenuW").Call(menu, 0, n, uintptr(unsafe.Pointer(wide(uiText(label)))))
	}
	add(1, "打开 XDial")
	if previewOnly() {
		add(6, "切换预览")
	} else if tray.canStart() {
		if homeMode() {
			add(2, "连接 VPN")
		} else {
			add(2, "连接（单目标 VPN）")
		}
		if tray.options.target.IsValid() {
			add(19, "按场景网段连接（直连阻断）")
		}
	} else if tray.phase == trayOnline {
		add(3, "断开")
		if livePending() {
			add(25, "应用修改并重连")
		}
	} else if tray.phase == trayStarting {
		add(3, "取消连接")
	}
	if !tray.homeSession && recState().desired {
		add(24, "停止自动重连")
	}
	add(7, sceneMenuLabel(homeMode(), tray.trayView, tray.options.rules))
	add(23, "设置…　F10")
	add(17, "连接诊断…　F11")
	if !previewOnly() {
		add(18, "流量统计…")
	}
	if tray.homeSession && tray.phase == trayOnline {
		add(26, "连接详情…")
	}
	add(10, "当前场景详情")
	add(4, "刷新状态")
	add(5, "退出 XDial")
	var pt point
	user32.NewProc("GetCursorPos").Call(uintptr(unsafe.Pointer(&pt)))
	user32.NewProc("SetForegroundWindow").Call(tray.hwnd)
	choice, _, _ := user32.NewProc("TrackPopupMenu").Call(menu, 0x182, uintptr(pt.X), uintptr(pt.Y), 0, tray.hwnd, 0)
	tray.menu = false
	switch choice {
	case 23:
		showSettings()
	case 19:
		startOrStop(true)
	case 7:
		catalogMenu(false)
	case 18:
		showTraffic()
	case 17:
		showDiagnostics()
	case 26:
		showConnectionDetails()
	case 10:
		message("当前场景", tray.catalog.description(), 0x40)
	case 6:
		if previewOnly() {
			toggleConnection()
		}
	case 1:
		showTray()
	case 2:
		if tray.canStart() {
			toggleConnection()
		}
	case 3:
		stopTray()
	case 24:
		stopTray()
		refreshTray()
	case 25:
		applyLiveEdits()
	case 4:
		pollTray()
		reloadCatalog()
		refreshTray()
	case 5:
		exitTray()
	}
}
func trayProc(hwnd uintptr, message uint32, w, l uintptr) uintptr {
	switch message {
	case 0xf:
		title, hint := trayLabels()
		target, link := tray.options.target.String(), fmt.Sprintf("接口 %d · 手动登录，不保存", tray.options.uplink)
		if previewOnly() {
			target, link = "未指定", "仅预览，不读取配置"
		}
		drawPanel(hwnd, tray.trayView, title, hint, target, link)
		return 0
	case 0x14:
		return 1
	case 0x1a: // WM_SETTINGCHANGE: the Windows app mode can change at any time.
		themeSettingChanged(l)
		return 0
	case 0x218: // WM_POWERBROADCAST: automatic or user-initiated resume.
		if w == 18 || w == 7 {
			recoveryResume()
		}
		if (w == 18 || w == 7 || w == 6) && !previewOnly() && tray.session.proc != 0 && tray.phase == trayOnline {
			if windows.SetEvent(tray.session.resume) != nil {
				stopTray()
			} else {
				tray.traffic.observe(time.Now(), trafficSample{})
			}
		}
		return 1
	case 0x113:
		if w == 2 {
			if !visible() || !homeMode() {
				stopDialClock()
			} else {
				user32.NewProc("InvalidateRect").Call(hwnd, 0, 0)
			}
			return 0
		}
		pollTray()
		pollLatency()
		pollSubscriptions()
		pollWifi()
		pollRecovery()
		watchNetwork()
		pollUpdates()
		return 0
	case 0x10:
		hideTray()
		return 0
	case 2:
		notifyTray(2)
		user32.NewProc("PostQuitMessage").Call(0)
		return 0
	case 6:
		if w&0xffff == 0 && !tray.menu {
			tray.dismissed = time.Now()
			hideTray()
		}
		return 0
	case 0x104: // F10 normally arrives as WM_SYSKEYDOWN.
		if w == 0x79 && l&(1<<29) == 0 {
			if l&(1<<30) == 0 {
				showSettings()
			}
			return 0
		}
	case 0x100:
		if l&(1<<30) != 0 {
			return 0
		}
		switch w {
		case 27:
			hideTray()
		case 13, 32:
			toggleConnection()
		case 0x70:
			showAccount()
		case 0x71:
			catalogMenu(false)
		case 0x72:
			catalogMenu(true)
		case 0x79:
			showSettings()
		case 0x7a:
			showDiagnostics()
		case 0x78:
			automaticMenu()
		case 0x77:
			manualMenu()
		case 0x76:
			showScenarioPlan()
		case 0x74, 0x75:
			routingMenu(w == 0x74)
		case 0x73:
			setupTray()
		case 0x5d:
			trayMenu()
		}
		return 0
	case 0x20a:
		if homeMode() && home.expanded && len(tray.catalog.scenes) > 4 {
			n := len(tray.catalog.scenes)
			delta := 1
			if int16(w>>16) > 0 {
				delta = -1
			}
			home.offset = (home.offset + n + delta) % n
			refreshTray()
			return 0
		}
	case 0x215, 0x1f:
		if home.wheel.down {
			home.wheel.release()
			user32.NewProc("InvalidateRect").Call(hwnd, 0, 0)
		}
	case 0x201, 0x200, 0x202:
		if homeMode() {
			var bounds paintRect
			user32.NewProc("GetClientRect").Call(hwnd, uintptr(unsafe.Pointer(&bounds)))
			width := max(1, int(bounds.right))
			x, y := int(int16(l))*360/width, int(int16(l>>16))*360/width
			inside := (x-264)*(x-264)+(y-129)*(y-129) <= 62*62
			if message == 0x201 && inside && tray.phase != trayStarting && tray.phase != trayStopping {
				home.wheel.press(x, y)
				user32.NewProc("SetCapture").Call(hwnd)
			}
			if home.wheel.down {
				home.wheel.move(x, y)
				if message == 0x202 {
					click := home.wheel.release()
					user32.NewProc("ReleaseCapture").Call()
					if click && inside {
						homeClick(x, y)
					}
				}
				user32.NewProc("InvalidateRect").Call(hwnd, 0, 0)
				return 0
			}
			if message == 0x202 && (!inside || tray.phase == trayStarting || tray.phase == trayStopping) {
				homeClick(x, y)
			}
			return 0
		}
		if message != 0x202 {
			return 0
		}
		x, y := int(int16(l))*96/int(max(tray.dpi, 96)), int(int16(l>>16))*96/int(max(tray.dpi, 96))
		if x >= 16 && x < 344 && y >= 247 && y < 303 {
			catalogMenu(false)
		} else if x >= 16 && x < 344 && y >= 312 && y < 368 {
			catalogMenu(true)
		} else if accountHit(x, y) {
			showAccount()
		} else if x >= 16 && x < 344 && y >= 439 && y < 479 {
			if tray.phase == trayOnline && !previewOnly() {
				showTraffic()
			} else {
				setupTray()
			}
		} else if (x-264)*(x-264)+(y-129)*(y-129) <= 62*62 {
			toggleConnection()
		} else if x >= 271 && x < 307 && y >= 7 && y <= 43 {
			showSettings()
		} else if x >= 309 && x < 345 && y >= 7 && y <= 43 {
			quitMenu()
		}
		return 0
	case 0x205:
		trayMenu()
		return 0
	case reopenMessage:
		if w != 0 || l != 0 {
			return 0
		}
		return reopenPanel(hwnd, func() bool {
			showTray()
			return visible()
		})
	case trayMessage:
		if l == 0x405 && loginWindow == nil && updateBalloonClicked() { // NIN_BALLOONUSERCLICK
			return 0
		}
		if loginWindow != nil {
			switch l {
			case 0x202:
				loginWindow.recall()
			case 0x205, 0x7b:
				loginWindow.systemTrayMenu(pickForWindow)
			}
			return 0
		}
		if settingsWindow != nil {
			if l == 0x202 {
				if check := settingsWindow.check; check != nil && check.hwnd != 0 {
					foregroundDialog(check.hwnd)
				} else if !settingsWindow.busy {
					foregroundDialog(settingsWindow.hwnd)
				}
			}
			return 0
		}
		switch l {
		case 0x202:
			if visible() {
				hideTray()
			} else if time.Since(tray.dismissed) > 300*time.Millisecond {
				showTray()
			}
		case 0x205, 0x7b:
			trayMenu()
		}
		return 0
	}
	if tray.restart != 0 && uintptr(message) == tray.restart {
		notifyTray(0)
		return 0
	}
	v, _, _ := user32.NewProc("DefWindowProcW").Call(hwnd, uintptr(message), w, l)
	return v
}
func runTray(o trayOptions, selfCheck bool) error {
	if selfCheck && (!tray.previewLocked || o != (trayOptions{})) {
		return errPreflight
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer startUITheme()()
	// Self-check never enters the message loop or registers a tray icon.
	// Keep its hidden window independent of an existing interactive instance.
	mutex := trayMutexName
	if selfCheck {
		mutex += "-self-check"
	}
	var shortcut string
	if !selfCheck && (shortcutLaunch(trayBuild, len(os.Args)) || loginLaunch) {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		shortcut = shortcutClass(exe)
	}
	lock, e := windows.CreateMutex(nil, false, wide(mutex))
	if lock != 0 {
		defer windows.CloseHandle(lock)
	}
	if e != nil {
		if errors.Is(e, windows.ERROR_ALREADY_EXISTS) && loginLaunch {
			return errTrayInstance
		}
		if errors.Is(e, windows.ERROR_ALREADY_EXISTS) && shortcut != "" {
			return requestTrayPanel(shortcut)
		}
		return errTrayInstance
	}
	if p := user32.NewProc("SetThreadDpiAwarenessContext"); p.Find() == nil {
		p.Call(^uintptr(3))
	}
	tray.options = o
	if previewOnly() {
		tray.sample, e = sampleLibrary()
		if e == nil {
			tray.catalog, e = projectLibrary(tray.sample)
		}
	} else {
		tray.catalog, e = catalogFor(o.dir)
	}
	if e != nil {
		return errLibrary
	}
	if v, ok := runningVersion(); ok && employeeProfile != "" && installedHome() && !previewOnly() && !selfCheck {
		if root, err := editionDir(); err == nil {
			go func() {
				for attempt := 0; attempt < 5; attempt++ {
					if !cleanUpdateCache(root, v.build) {
						return
					}
					time.Sleep(time.Second)
				}
			}()
		}
	}
	tray.dpi = 96
	tray.restart, _, _ = user32.NewProc("RegisterWindowMessageW").Call(uintptr(unsafe.Pointer(wide("TaskbarCreated"))))
	tray.idleIcon = dialIcon(false)
	tray.onlineIcon = dialIcon(true)
	defer user32.NewProc("DestroyIcon").Call(tray.idleIcon)
	defer user32.NewProc("DestroyIcon").Call(tray.onlineIcon)
	if tray.idleIcon == 0 || tray.onlineIcon == 0 {
		return errors.New("tray icon unavailable")
	}
	class := wide("XDialWintunTray")
	if shortcut != "" {
		class = wide(shortcut)
	}
	cursor, _, _ := user32.NewProc("LoadCursorW").Call(0, 32512)
	proc := windows.NewCallback(trayProc)
	if selfCheck {
		proc = user32.NewProc("DefWindowProcW").Addr()
	}
	wc := wndClassEx{WndProc: proc, Cursor: windows.Handle(cursor), ClassName: class}
	wc.Size = uint32(unsafe.Sizeof(wc))
	if atom, _, err := user32.NewProc("RegisterClassExW").Call(uintptr(unsafe.Pointer(&wc))); atom == 0 {
		return err
	}
	h, _, err := user32.NewProc("CreateWindowExW").Call(0x80, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(wide("XDial "+panelVersion()))), 0x80000000, 0, 0, panelWidth, panelHeight, 0, 0, 0, 0)
	if h == 0 {
		return err
	}
	tray.hwnd = h
	defer tray.session.close()
	if selfCheck {
		err := checkPreviewWindow()
		if destroyed, _, _ := user32.NewProc("DestroyWindow").Call(h); destroyed == 0 {
			return errCleanup
		}
		tray.hwnd = 0
		return err
	}
	// At sign-in the shell can start after the Run entry. Wait for it briefly.
	for tries := 0; !notifyTray(0); tries++ {
		if !loginLaunch || tries >= 90 {
			return errors.New("notification area unavailable")
		}
		time.Sleep(time.Second)
	}
	if id, _, _ := user32.NewProc("SetTimer").Call(h, 1, 300, 0); id == 0 {
		notifyTray(2)
		return errors.New("tray monitor unavailable")
	}
	if !loginLaunch {
		showTray()
	}
	repairLoginEntry()
	startHome()
	tray.reopen = shortcut != ""
	defer func() { tray.reopen = false }()
	var m msg
	for {
		r, _, e := user32.NewProc("GetMessageW").Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) == -1 {
			return e
		}
		if r == 0 {
			return nil
		}
		user32.NewProc("TranslateMessage").Call(uintptr(unsafe.Pointer(&m)))
		user32.NewProc("DispatchMessageW").Call(uintptr(unsafe.Pointer(&m)))
	}
}
