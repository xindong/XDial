//go:build windows

package main

import (
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	wmDestroy       = 0x0002
	wmClose         = 0x0010
	wmEndSession    = 0x0016
	wmCommand       = 0x0111
	wmLButtonUp     = 0x0202
	wmLButtonDblClk = 0x0203
	wmRButtonUp     = 0x0205
	wmUser          = 0x0400
	wmTrayCallback  = wmUser + 1
	wmTrayRefresh   = wmUser + 2
	wmTrayQuit      = wmUser + 3

	nimAdd     = 0x00000000
	nimModify  = 0x00000001
	nimDelete  = 0x00000002
	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004

	mfString       = 0x00000000
	mfGrayed       = 0x00000001
	mfDisabled     = 0x00000002
	mfChecked      = 0x00000008
	mfPopup        = 0x00000010
	mfSeparator    = 0x00000800
	tpmLeftAlign   = 0x0000
	tpmBottomAlign = 0x0020
	tpmRightButton = 0x0002
	tpmReturnCmd   = 0x0100

	cfUnicodeText = 13
	gmemMoveable  = 0x0002

	menuIDOpenUI        = 1001
	menuIDToggleConnect = 1002
	menuIDToggleSysPrx  = 1003
	menuIDCopyEnv       = 1004
	menuIDOpenDataDir   = 1005
	menuIDQuit          = 1006
	menuIDToggleTUN     = 1007
	menuIDScenarioBase  = 2000
)

var (
	modUser32   = windows.NewLazySystemDLL("user32.dll")
	modShell32  = windows.NewLazySystemDLL("shell32.dll")
	modKernel32 = windows.NewLazySystemDLL("kernel32.dll")
	modGdi32    = windows.NewLazySystemDLL("gdi32.dll")

	procRegisterClassExW    = modUser32.NewProc("RegisterClassExW")
	procCreateWindowExW     = modUser32.NewProc("CreateWindowExW")
	procDefWindowProcW      = modUser32.NewProc("DefWindowProcW")
	procDestroyWindow       = modUser32.NewProc("DestroyWindow")
	procGetMessageW         = modUser32.NewProc("GetMessageW")
	procTranslateMessage    = modUser32.NewProc("TranslateMessage")
	procDispatchMessageW    = modUser32.NewProc("DispatchMessageW")
	procPostMessageW        = modUser32.NewProc("PostMessageW")
	procPostQuitMessage     = modUser32.NewProc("PostQuitMessage")
	procSetForegroundWindow = modUser32.NewProc("SetForegroundWindow")
	procCreatePopupMenu     = modUser32.NewProc("CreatePopupMenu")
	procAppendMenuW         = modUser32.NewProc("AppendMenuW")
	procTrackPopupMenu      = modUser32.NewProc("TrackPopupMenu")
	procDestroyMenu         = modUser32.NewProc("DestroyMenu")
	procGetCursorPos        = modUser32.NewProc("GetCursorPos")
	procGetSystemMetrics    = modUser32.NewProc("GetSystemMetrics")
	procCreateIconIndirect  = modUser32.NewProc("CreateIconIndirect")
	procDestroyIcon         = modUser32.NewProc("DestroyIcon")
	procRegisterWindowMsgW  = modUser32.NewProc("RegisterWindowMessageW")
	procOpenClipboard       = modUser32.NewProc("OpenClipboard")
	procEmptyClipboard      = modUser32.NewProc("EmptyClipboard")
	procSetClipboardData    = modUser32.NewProc("SetClipboardData")
	procCloseClipboard      = modUser32.NewProc("CloseClipboard")

	procShellNotifyIconW = modShell32.NewProc("Shell_NotifyIconW")

	procGetModuleHandleW = modKernel32.NewProc("GetModuleHandleW")
	procGlobalAlloc      = modKernel32.NewProc("GlobalAlloc")
	procGlobalLock       = modKernel32.NewProc("GlobalLock")
	procGlobalUnlock     = modKernel32.NewProc("GlobalUnlock")
	procRtlMoveMemory    = modKernel32.NewProc("RtlMoveMemory")

	procCreateDIBSection = modGdi32.NewProc("CreateDIBSection")
	procCreateBitmap     = modGdi32.NewProc("CreateBitmap")
	procDeleteObject     = modGdi32.NewProc("DeleteObject")
)

type wndClassExW struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   windows.Handle
	Icon       windows.Handle
	Cursor     windows.Handle
	Background windows.Handle
	MenuName   *uint16
	ClassName  *uint16
	IconSm     windows.Handle
}

type point struct {
	X int32
	Y int32
}

type msg struct {
	HWnd    windows.HWND
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
}

type guid struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

type notifyIconDataW struct {
	CbSize           uint32
	HWnd             windows.HWND
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            windows.Handle
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UVersion         uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         guid
	HBalloonIcon     windows.Handle
}

type bitmapInfoHeader struct {
	BiSize          uint32
	BiWidth         int32
	BiHeight        int32
	BiPlanes        uint16
	BiBitCount      uint16
	BiCompression   uint32
	BiSizeImage     uint32
	BiXPelsPerMeter int32
	BiYPelsPerMeter int32
	BiClrUsed       uint32
	BiClrImportant  uint32
}

type iconInfo struct {
	FIcon    int32
	XHotspot uint32
	YHotspot uint32
	HbmMask  windows.Handle
	HbmColor windows.Handle
}

type TrayApp struct {
	ctrl         *AppController
	dashboardURL string

	mu               sync.Mutex
	hwnd             windows.HWND
	taskbarCreatedID uint32
	iconDisconnected windows.Handle
	iconConnecting   windows.Handle
	iconConnected    windows.Handle
	iconError        windows.Handle
	scenarioMenuIDs  map[uint32]string
	lastOpenUI       time.Time
}

var (
	activeTrayMu sync.Mutex
	activeTray   *TrayApp
)

func NewTrayApp(ctrl *AppController, dashboardURL string) *TrayApp {
	return &TrayApp{
		ctrl:            ctrl,
		dashboardURL:    dashboardURL,
		scenarioMenuIDs: map[uint32]string{},
	}
}

func (t *TrayApp) NotifyRefresh() {
	t.mu.Lock()
	hwnd := t.hwnd
	t.mu.Unlock()
	if hwnd != 0 {
		_, _, _ = procPostMessageW.Call(uintptr(hwnd), wmTrayRefresh, 0, 0)
	}
}

func (t *TrayApp) RequestQuit() {
	t.mu.Lock()
	hwnd := t.hwnd
	t.mu.Unlock()
	if hwnd != 0 {
		_, _, _ = procPostMessageW.Call(uintptr(hwnd), wmTrayQuit, 0, 0)
	}
}

func (t *TrayApp) Run() error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	activeTrayMu.Lock()
	activeTray = t
	activeTrayMu.Unlock()
	defer func() {
		activeTrayMu.Lock()
		if activeTray == t {
			activeTray = nil
		}
		activeTrayMu.Unlock()
	}()

	iconSize := trayIconPixelSize()
	t.iconDisconnected = createRotaryTrayIcon(trayIconDisconnected, iconSize)
	t.iconConnecting = createRotaryTrayIcon(trayIconConnecting, iconSize)
	t.iconConnected = createRotaryTrayIcon(trayIconConnected, iconSize)
	t.iconError = createRotaryTrayIcon(trayIconError, iconSize)
	defer func() {
		for _, ic := range []windows.Handle{t.iconDisconnected, t.iconConnecting, t.iconConnected, t.iconError} {
			if ic != 0 {
				_, _, _ = procDestroyIcon.Call(uintptr(ic))
			}
		}
	}()

	hInstRet, _, _ := procGetModuleHandleW.Call(0)
	hInst := windows.Handle(hInstRet)

	className, _ := syscall.UTF16PtrFromString("XDialWinTrayClass")
	windowName, _ := syscall.UTF16PtrFromString("XDial")
	tbMsgName, _ := syscall.UTF16PtrFromString("TaskbarCreated")
	tbID, _, _ := procRegisterWindowMsgW.Call(uintptr(unsafe.Pointer(tbMsgName)))
	t.taskbarCreatedID = uint32(tbID)

	wc := wndClassExW{
		Size:      uint32(unsafe.Sizeof(wndClassExW{})),
		WndProc:   syscall.NewCallback(trayWndProc),
		Instance:  hInst,
		ClassName: className,
	}
	if r, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		return fmt.Errorf("RegisterClassExW: %w", err)
	}

	hwndRet, _, err := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(windowName)),
		0,
		0, 0, 0, 0,
		0, 0, uintptr(hInst), 0,
	)
	if hwndRet == 0 {
		return fmt.Errorf("CreateWindowExW: %w", err)
	}
	t.mu.Lock()
	t.hwnd = windows.HWND(hwndRet)
	t.mu.Unlock()

	t.addOrUpdateIcon(nimAdd)
	defer t.removeIcon()

	var m msg
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
	return nil
}

func trayWndProc(hwnd windows.HWND, message uint32, wParam, lParam uintptr) uintptr {
	activeTrayMu.Lock()
	t := activeTray
	activeTrayMu.Unlock()

	if t != nil {
		if t.taskbarCreatedID != 0 && message == t.taskbarCreatedID {
			t.addOrUpdateIcon(nimAdd)
			return 0
		}
		switch message {
		case wmTrayCallback:
			switch uint32(lParam) {
			case wmLButtonUp:
				t.mu.Lock()
				allow := time.Since(t.lastOpenUI) > 800*time.Millisecond
				if allow {
					t.lastOpenUI = time.Now()
				}
				t.mu.Unlock()
				if allow {
					go openDashboardWindow(t.dashboardURL)
				}
			case wmRButtonUp:
				t.showContextMenu(hwnd)
			}
			return 0
		case wmTrayRefresh:
			t.addOrUpdateIcon(nimModify)
			return 0
		case wmTrayQuit, wmClose, wmEndSession:
			t.ctrl.Shutdown()
			_, _, _ = procDestroyWindow.Call(uintptr(hwnd))
			return 0
		case wmDestroy:
			_, _, _ = procPostQuitMessage.Call(0)
			return 0
		}
	}
	r, _, _ := procDefWindowProcW.Call(uintptr(hwnd), uintptr(message), wParam, lParam)
	return r
}

func (t *TrayApp) addOrUpdateIcon(action uint32) {
	t.mu.Lock()
	hwnd := t.hwnd
	t.mu.Unlock()
	if hwnd == 0 {
		return
	}

	snap := t.ctrl.Status()
	icon := t.iconDisconnected
	stateText := "未連線"
	switch snap.State {
	case StateConnected:
		icon = t.iconConnected
		stateText = "已連線"
	case StateConnecting:
		icon = t.iconConnecting
		stateText = "連線中..."
	case StateSwitching:
		icon = t.iconConnecting
		stateText = "切換中..."
	case StateError:
		icon = t.iconError
		stateText = "錯誤"
	}

	tip := fmt.Sprintf("XDial · %s", stateText)
	if snap.ScenarioName != "" {
		tip += fmt.Sprintf(" [%s]", snap.ScenarioName)
	}
	if snap.ProxyAddr != "" {
		tip += fmt.Sprintf("\n代理: %s", snap.ProxyAddr)
	}
	if snap.TUNActive {
		tip += "\nTUN 模式: 已開啟 (XDialTun)"
	}
	if snap.SystemProxy {
		tip += "\n系統代理: 已開啟"
	}

	var nid notifyIconDataW
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	nid.HWnd = hwnd
	nid.UID = 1
	nid.UFlags = nifMessage | nifIcon | nifTip
	nid.UCallbackMessage = wmTrayCallback
	nid.HIcon = icon
	copyUTF16(nid.SzTip[:], tip)

	_, _, _ = procShellNotifyIconW.Call(uintptr(action), uintptr(unsafe.Pointer(&nid)))
}

func (t *TrayApp) removeIcon() {
	t.mu.Lock()
	hwnd := t.hwnd
	t.mu.Unlock()
	if hwnd == 0 {
		return
	}
	var nid notifyIconDataW
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	nid.HWnd = hwnd
	nid.UID = 1
	_, _, _ = procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
}

func (t *TrayApp) showContextMenu(hwnd windows.HWND) {
	snap := t.ctrl.Status()

	hMenuRet, _, _ := procCreatePopupMenu.Call()
	if hMenuRet == 0 {
		return
	}
	hMenu := windows.Handle(hMenuRet)
	defer procDestroyMenu.Call(uintptr(hMenu))

	statusLine := "XDial · 未連線"
	switch snap.State {
	case StateConnected:
		statusLine = fmt.Sprintf("XDial · 已連線 (%s)", snap.ProxyAddr)
	case StateConnecting:
		statusLine = "XDial · 連線中..."
	case StateSwitching:
		statusLine = "XDial · 切換場景中..."
	case StateError:
		statusLine = "XDial · 連線錯誤（請開啟面板查看）"
	}
	appendMenuItem(hMenu, mfString|mfGrayed|mfDisabled, 0, statusLine)
	appendMenuItem(hMenu, mfSeparator, 0, "")

	appendMenuItem(hMenu, mfString, menuIDOpenUI, "開啟控制面板")
	if snap.State == StateConnected || snap.State == StateConnecting || snap.State == StateSwitching {
		appendMenuItem(hMenu, mfString, menuIDToggleConnect, "斷開連線")
	} else {
		appendMenuItem(hMenu, mfString, menuIDToggleConnect, "連線")
	}

	// Scenarios submenu
	if len(snap.Scenarios) > 0 {
		subRet, _, _ := procCreatePopupMenu.Call()
		if subRet != 0 {
			hSub := windows.Handle(subRet)
			t.scenarioMenuIDs = map[uint32]string{}
			for idx, sc := range snap.Scenarios {
				id := uint32(menuIDScenarioBase + idx)
				t.scenarioMenuIDs[id] = sc.ID
				flags := uint32(mfString)
				if sc.ID == snap.ActiveScenario {
					flags |= mfChecked
				}
				appendMenuItem(hSub, flags, uintptr(id), sc.Name)
			}
			appendMenuItem(hMenu, mfPopup|mfString, uintptr(hSub), "切換場景")
		}
	}

	appendMenuItem(hMenu, mfSeparator, 0, "")
	tunFlags := uint32(mfString)
	if snap.TUNActive || (snap.TUNMode && snap.IsAdmin) {
		tunFlags |= mfChecked
	}
	tunLabel := "TUN 模式（遊戲 / 全機接管）"
	if !snap.IsAdmin && !snap.TUNActive {
		tunLabel = "TUN 模式（需系統管理員提權）"
	}
	appendMenuItem(hMenu, tunFlags, menuIDToggleTUN, tunLabel)
	sysProxyFlags := uint32(mfString)
	if snap.SystemProxy {
		sysProxyFlags |= mfChecked
	}
	if snap.State != StateConnected {
		sysProxyFlags |= mfGrayed | mfDisabled
	}
	sysLabel := "系統代理"
	if snap.ProxyAddr != "" {
		sysLabel = fmt.Sprintf("系統代理 (%s)", snap.ProxyAddr)
	}
	appendMenuItem(hMenu, sysProxyFlags, menuIDToggleSysPrx, sysLabel)
	appendMenuItem(hMenu, mfString, menuIDCopyEnv, "複製終端機代理環境變數")
	appendMenuItem(hMenu, mfString, menuIDOpenDataDir, "開啟設定與日誌資料夾")
	appendMenuItem(hMenu, mfSeparator, 0, "")
	appendMenuItem(hMenu, mfString, menuIDQuit, "退出 XDial")

	var pt point
	_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	_, _, _ = procSetForegroundWindow.Call(uintptr(hwnd))

	cmdRet, _, _ := procTrackPopupMenu.Call(
		uintptr(hMenu),
		tpmLeftAlign|tpmBottomAlign|tpmRightButton|tpmReturnCmd,
		uintptr(pt.X),
		uintptr(pt.Y),
		0,
		uintptr(hwnd),
		0,
	)
	cmdID := uint32(cmdRet)
	if cmdID == 0 {
		return
	}

	switch {
	case cmdID == menuIDOpenUI:
		go openDashboardWindow(t.dashboardURL)
	case cmdID == menuIDToggleConnect:
		if snap.State == StateConnected || snap.State == StateConnecting || snap.State == StateSwitching {
			go func() { _ = t.ctrl.Disconnect() }()
		} else {
			go func() {
				if err := t.ctrl.Connect(); err != nil && strings.Contains(err.Error(), "尚未輸入公司 AD") {
					openDashboardWindow(t.dashboardURL)
				}
			}()
		}
	case cmdID == menuIDToggleSysPrx:
		want := !snap.SystemProxy
		go func() { _ = t.ctrl.SetSystemProxy(want) }()
	case cmdID == menuIDToggleTUN:
		want := !(snap.TUNActive || (snap.TUNMode && snap.IsAdmin))
		go func() { _, _ = t.ctrl.SetTUNMode(want) }()
	case cmdID == menuIDCopyEnv:
		addr := snap.ProxyAddr
		if addr == "" {
			addr = fmt.Sprintf("127.0.0.1:%d", snap.ListenPort)
		}
		text := fmt.Sprintf("$env:HTTP_PROXY=\"http://%s\"; $env:HTTPS_PROXY=\"http://%s\"; $env:ALL_PROXY=\"socks5://%s\"", addr, addr, addr)
		_ = setClipboardText(text)
		t.ctrl.logf("INFO", "已複製 PowerShell 代理命令至剪貼簿")
	case cmdID == menuIDOpenDataDir:
		go func() {
			_ = exec.Command("explorer.exe", t.ctrl.DataDir()).Start()
		}()
	case cmdID == menuIDQuit:
		t.RequestQuit()
	case cmdID >= menuIDScenarioBase:
		if scID, ok := t.scenarioMenuIDs[cmdID]; ok {
			go func() { _ = t.ctrl.SelectScenario(scID) }()
		}
	}
}

func appendMenuItem(menu windows.Handle, flags uint32, id uintptr, label string) {
	var ptr uintptr
	if label != "" {
		u16, _ := syscall.UTF16PtrFromString(label)
		ptr = uintptr(unsafe.Pointer(u16))
	}
	_, _, _ = procAppendMenuW.Call(uintptr(menu), uintptr(flags), id, ptr)
}

func copyUTF16(dst []uint16, s string) {
	u16, err := syscall.UTF16FromString(s)
	if err != nil {
		return
	}
	if len(u16) > len(dst) {
		u16 = u16[:len(dst)]
		u16[len(u16)-1] = 0
	}
	copy(dst, u16)
}

func setClipboardText(text string) error {
	u16, err := syscall.UTF16FromString(text)
	if err != nil {
		return err
	}
	r, _, _ := procOpenClipboard.Call(0)
	if r == 0 {
		return fmt.Errorf("OpenClipboard failed")
	}
	defer procCloseClipboard.Call()
	_, _, _ = procEmptyClipboard.Call()

	byteLen := uintptr(len(u16) * 2)
	hMem, _, _ := procGlobalAlloc.Call(gmemMoveable, byteLen)
	if hMem == 0 {
		return fmt.Errorf("GlobalAlloc failed")
	}
	ptr, _, _ := procGlobalLock.Call(hMem)
	if ptr == 0 {
		return fmt.Errorf("GlobalLock failed")
	}
	_, _, _ = procRtlMoveMemory.Call(ptr, uintptr(unsafe.Pointer(&u16[0])), byteLen)
	_, _, _ = procGlobalUnlock.Call(hMem)
	_, _, _ = procSetClipboardData.Call(cfUnicodeText, hMem)
	return nil
}

// openDashboardWindow prefers Edge/Chrome app-mode for a clean native-like window,
// falling back to the default system browser.
func openDashboardWindow(targetURL string) {
	candidates := []string{
		filepath.Join(os.Getenv("ProgramFiles(x86)"), "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(os.Getenv("ProgramFiles"), "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(os.Getenv("ProgramFiles"), "Google", "Chrome", "Application", "chrome.exe"),
		filepath.Join(os.Getenv("LocalAppData"), "Google", "Chrome", "Application", "chrome.exe"),
	}
	for _, bin := range candidates {
		if bin == "" {
			continue
		}
		if _, err := os.Stat(bin); err == nil {
			cmd := exec.Command(bin, "--app="+targetURL, "--window-size=980,720")
			if err := cmd.Start(); err == nil {
				return
			}
		}
	}
	_ = exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", targetURL).Start()
}

type trayIconKind int

const (
	trayIconDisconnected trayIconKind = iota
	trayIconConnecting
	trayIconConnected
	trayIconError
)

type rgbaColor struct {
	r, g, b, a float64
}

func lerpColor(c1, c2 rgbaColor, t float64) rgbaColor {
	if t < 0 {
		t = 0
	} else if t > 1 {
		t = 1
	}
	return rgbaColor{
		r: c1.r*(1-t) + c2.r*t,
		g: c1.g*(1-t) + c2.g*t,
		b: c1.b*(1-t) + c2.b*t,
		a: c1.a*(1-t) + c2.a*t,
	}
}

func blendOver(dst, src rgbaColor) rgbaColor {
	sa := src.a
	if sa <= 0 {
		return dst
	}
	if sa >= 1 {
		return src
	}
	da := dst.a * (1 - sa)
	outA := sa + da
	if outA <= 0 {
		return rgbaColor{}
	}
	return rgbaColor{
		r: (src.r*sa + dst.r*da) / outA,
		g: (src.g*sa + dst.g*da) / outA,
		b: (src.b*sa + dst.b*da) / outA,
		a: outA,
	}
}

func sdRoundedBox(px, py, bx, by, r float64) float64 {
	qx := math.Abs(px) - bx + r
	qy := math.Abs(py) - by + r
	return math.Hypot(math.Max(qx, 0), math.Max(qy, 0)) + math.Min(math.Max(qx, qy), 0) - r
}

func sdSegment(px, py, ax, ay, bx, by float64) float64 {
	pax, pay := px-ax, py-ay
	bax, bay := bx-ax, by-ay
	denom := bax*bax + bay*bay
	h := 0.0
	if denom > 0 {
		h = math.Max(0, math.Min(1, (pax*bax+pay*bay)/denom))
	}
	return math.Hypot(pax-bax*h, pay-bay*h)
}

func trayIconPixelSize() int {
	const smCxSmIcon = 49
	r, _, _ := procGetSystemMetrics.Call(smCxSmIcon)
	sz := int(r)
	if sz < 16 {
		sz = 32
	}
	if sz > 64 {
		sz = 64
	}
	return sz
}

// sampleRotaryTrayPixel renders the XDial squircle + 6-hole rotary dial
// in normalized [-1, +1] space for high-contrast visibility on dark and light taskbars.
func sampleRotaryTrayPixel(kind trayIconKind, nx, ny float64) rgbaColor {
	const (
		discR   = 6.6
		holeOrb = 4.65
		stopDeg = 47.5
		stopIn  = 3.43
		stopOut = 6.30
	)
	holeAnglesDeg := [6]float64{299.69, 256.94, 214.19, 171.44, 128.69, 85.94}

	var topCol, botCol, inkCol, badgeBg, badgeDot rgbaColor
	solidDisc := false
	hasBadge := false

	switch kind {
	case trayIconConnected:
		topCol = rgbaColor{0x16, 0xC7, 0x84, 1}
		botCol = rgbaColor{0x04, 0x78, 0x57, 1}
		inkCol = rgbaColor{0x04, 0x62, 0x47, 1}
		badgeBg = rgbaColor{0x03, 0x4D, 0x38, 1}
		badgeDot = rgbaColor{0x6E, 0xF7, 0xB8, 1}
		solidDisc = true
		hasBadge = true
	case trayIconConnecting:
		topCol = rgbaColor{0xFB, 0xBF, 0x24, 1}
		botCol = rgbaColor{0xD9, 0x77, 0x06, 1}
		inkCol = rgbaColor{0x92, 0x40, 0x0E, 1}
		badgeBg = rgbaColor{0x78, 0x35, 0x0F, 1}
		badgeDot = rgbaColor{0xFE, 0xF0, 0x8A, 1}
		solidDisc = true
		hasBadge = true
	case trayIconError:
		topCol = rgbaColor{0xF8, 0x71, 0x71, 1}
		botCol = rgbaColor{0xB9, 0x1C, 0x1C, 1}
		inkCol = rgbaColor{0xFF, 0xFF, 0xFF, 1}
	default: // trayIconDisconnected
		topCol = rgbaColor{0x3F, 0x86, 0xB4, 1}
		botCol = rgbaColor{0x1E, 0x4E, 0x72, 1}
		inkCol = rgbaColor{0xF8, 0xFA, 0xFC, 1}
	}

	out := rgbaColor{}

	// 1. Rounded-square tile
	dTile := sdRoundedBox(nx, ny, 0.90, 0.90, 0.38)
	if dTile <= 0 {
		t := (ny + 0.90) / 1.80
		out = lerpColor(topCol, botCol, t)
		if dTile > -0.075 {
			if ny < 0 {
				out = blendOver(out, rgbaColor{255, 255, 255, 0.22})
			} else {
				out = blendOver(out, rgbaColor{0, 0, 0, 0.16})
			}
		}
	}

	// 2. 6-hole XDial rotary dial centered inside the tile
	shift := 0.0
	if hasBadge {
		shift = -0.05
	}
	scale := 0.65 / discR
	gx := (nx - shift) / scale
	gy := (ny - shift) / scale
	gDist := math.Hypot(gx, gy)

	if kind == trayIconError {
		if gDist <= discR && gDist >= discR-1.35 {
			out = blendOver(out, rgbaColor{255, 255, 255, 1})
		}
		if sdSegment(gx, gy, 0, -3.2, 0, 0.65) <= 0.95 {
			out = blendOver(out, rgbaColor{255, 255, 255, 1})
		}
		if math.Hypot(gx, gy-2.85) <= 1.05 {
			out = blendOver(out, rgbaColor{255, 255, 255, 1})
		}
	} else {
		stopRad := stopDeg * math.Pi / 180.0
		sx1, sy1 := math.Cos(stopRad)*stopIn, math.Sin(stopRad)*stopIn
		sx2, sy2 := math.Cos(stopRad)*stopOut, math.Sin(stopRad)*stopOut

		if solidDisc {
			if gDist <= discR {
				inPunch := false
				for _, deg := range holeAnglesDeg {
					rad := deg * math.Pi / 180.0
					hx, hy := math.Cos(rad)*holeOrb, math.Sin(rad)*holeOrb
					if math.Hypot(gx-hx, gy-hy) <= 1.24 {
						inPunch = true
						break
					}
				}
				if !inPunch && gDist <= 1.55 {
					inPunch = true
				}
				if !inPunch && sdSegment(gx, gy, sx1, sy1, sx2, sy2) <= 0.68 {
					inPunch = true
				}
				if inPunch {
					out = blendOver(out, inkCol)
				} else {
					out = blendOver(out, rgbaColor{255, 255, 255, 1})
				}
			}
		} else {
			inGlyph := gDist <= discR && gDist >= discR-1.25
			if !inGlyph {
				for _, deg := range holeAnglesDeg {
					rad := deg * math.Pi / 180.0
					hx, hy := math.Cos(rad)*holeOrb, math.Sin(rad)*holeOrb
					if math.Hypot(gx-hx, gy-hy) <= 1.15 {
						inGlyph = true
						break
					}
				}
			}
			if !inGlyph && gDist <= 1.25 {
				inGlyph = true
			}
			if !inGlyph && sdSegment(gx, gy, sx1, sy1, sx2, sy2) <= 0.62 {
				inGlyph = true
			}
			if inGlyph {
				out = blendOver(out, inkCol)
			}
		}
	}

	// 3. Bottom-right live status dot (Connected / Connecting)
	if hasBadge {
		bd := math.Hypot(nx-0.64, ny-0.64)
		if bd <= 0.35 {
			out = blendOver(out, badgeBg)
		}
		if bd <= 0.24 {
			out = blendOver(out, badgeDot)
		}
	}

	return out
}

// createRotaryTrayIcon renders a 4x4 supersampled 32-bit ARGB HICON for the Windows system tray.
func createRotaryTrayIcon(kind trayIconKind, size int) windows.Handle {
	if size < 16 {
		size = 32
	}
	bi := bitmapInfoHeader{
		BiSize:        uint32(unsafe.Sizeof(bitmapInfoHeader{})),
		BiWidth:       int32(size),
		BiHeight:      -int32(size), // top-down DIB
		BiPlanes:      1,
		BiBitCount:    32,
		BiCompression: 0, // BI_RGB
	}
	var bits unsafe.Pointer
	hColorRet, _, _ := procCreateDIBSection.Call(
		0,
		uintptr(unsafe.Pointer(&bi)),
		0,
		uintptr(unsafe.Pointer(&bits)),
		0,
		0,
	)
	if hColorRet == 0 || bits == nil {
		return 0
	}
	hColor := windows.Handle(hColorRet)
	defer procDeleteObject.Call(uintptr(hColor))

	pixels := unsafe.Slice((*byte)(bits), size*size*4)
	const ss = 4
	const invSamples = 1.0 / float64(ss*ss)
	fSize := float64(size)

	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			var accR, accG, accB, accA float64
			for sy := 0; sy < ss; sy++ {
				ny := ((float64(y)+(float64(sy)+0.5)/float64(ss))/fSize)*2.0 - 1.0
				for sx := 0; sx < ss; sx++ {
					nx := ((float64(x)+(float64(sx)+0.5)/float64(ss))/fSize)*2.0 - 1.0
					c := sampleRotaryTrayPixel(kind, nx, ny)
					accR += c.r * c.a
					accG += c.g * c.a
					accB += c.b * c.a
					accA += c.a
				}
			}
			a := accA * invSamples
			var r, g, b float64
			if a > 0 {
				r = (accR * invSamples) / a
				g = (accG * invSamples) / a
				b = (accB * invSamples) / a
			}
			idx := (y*size + x) * 4
			pixels[idx+0] = byte(math.Max(0, math.Min(255, math.Round(b))))
			pixels[idx+1] = byte(math.Max(0, math.Min(255, math.Round(g))))
			pixels[idx+2] = byte(math.Max(0, math.Min(255, math.Round(r))))
			pixels[idx+3] = byte(math.Max(0, math.Min(255, math.Round(a*255.0))))
		}
	}

	// 1bpp AND mask must be WORD-aligned per scanline.
	maskStride := ((size + 15) / 16) * 2
	maskBytes := make([]byte, maskStride*size)
	hMaskRet, _, _ := procCreateBitmap.Call(uintptr(size), uintptr(size), 1, 1, uintptr(unsafe.Pointer(&maskBytes[0])))
	hMask := windows.Handle(hMaskRet)
	defer procDeleteObject.Call(uintptr(hMask))

	ii := iconInfo{
		FIcon:    1,
		HbmMask:  hMask,
		HbmColor: hColor,
	}
	hIconRet, _, _ := procCreateIconIndirect.Call(uintptr(unsafe.Pointer(&ii)))
	return windows.Handle(hIconRet)
}
