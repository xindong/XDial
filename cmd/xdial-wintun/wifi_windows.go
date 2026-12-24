package main

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Native Wi-Fi returns counted byte strings, not zero-terminated UTF-16.
// Inspect only the current connection. Never scan, enumerate profiles or
// infer the WLAN name from an adapter or a saved profile name.
type wlanInterface struct {
	id          windows.GUID
	description [256]uint16
	state       uint32
}
type wlanConnectionHead struct {
	state, mode uint32
	profile     [256]uint16
	length      uint32
	ssid        [32]byte
}
type wifiReading struct {
	resources   []byte
	prepared    string
	country     string
	path        networkPath
	looked      bool
	name        string
	unavailable bool
	// Windows 11 withholds the Wi-Fi name from desktop apps unless location
	// access is on. The region lookup still runs, as on the Mac.
	denied bool
}

func connectionName(h *wlanConnectionHead) wifiReading {
	if h == nil || h.state != 1 || h.length == 0 || h.length > 32 {
		return wifiReading{unavailable: true}
	}
	v := string(h.ssid[:h.length])
	if !utf8.ValidString(v) || strings.ContainsRune(v, 0) || strings.TrimSpace(v) == "" {
		return wifiReading{unavailable: true}
	}
	return wifiReading{name: v}
}
func connectedWifi() wifiReading {
	failed := wifiReading{unavailable: true}
	dll := windows.NewLazySystemDLL("wlanapi.dll")
	open, closeHandle := dll.NewProc("WlanOpenHandle"), dll.NewProc("WlanCloseHandle")
	enum, query, free := dll.NewProc("WlanEnumInterfaces"), dll.NewProc("WlanQueryInterface"), dll.NewProc("WlanFreeMemory")
	for _, proc := range []*windows.LazyProc{open, closeHandle, enum, query, free} {
		if proc.Find() != nil {
			return failed
		}
	}
	var version uint32
	var handle uintptr
	if code, _, _ := open.Call(2, 0, uintptr(unsafe.Pointer(&version)), uintptr(unsafe.Pointer(&handle))); code != 0 {
		return failed
	}
	defer closeHandle.Call(handle, 0)
	var list *struct {
		count, index uint32
		first        wlanInterface
	}
	if code, _, _ := enum.Call(handle, 0, uintptr(unsafe.Pointer(&list))); code != 0 || list == nil {
		return failed
	}
	defer free.Call(uintptr(unsafe.Pointer(list)))
	if list.count > 256 {
		return failed
	}
	var active *windows.GUID
	if list.count == 0 {
		return wifiReading{}
	}
	interfaces := unsafe.Slice(&list.first, int(list.count))
	for i := range interfaces {
		nic := &interfaces[i]
		if nic.state != 1 {
			continue
		}
		if active != nil {
			return failed
		}
		active = &nic.id
	}
	if active == nil {
		return wifiReading{}
	}
	var size uint32
	var head *wlanConnectionHead
	const currentConnection = 7 // wlan_intf_opcode_current_connection
	if code, _, _ := query.Call(handle, uintptr(unsafe.Pointer(active)), currentConnection, 0, uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&head)), 0); code != 0 || head == nil {
		if code == uintptr(windows.ERROR_ACCESS_DENIED) {
			return wifiReading{unavailable: true, denied: true}
		}
		return failed
	}
	defer free.Call(uintptr(unsafe.Pointer(head)))
	if uintptr(size) < unsafe.Sizeof(*head) {
		return failed
	}
	return connectionName(head)
}

// All session state belongs to the window thread. Results from an older
// library, a manual choice or an interrupted observation are discarded.
type wifiSession struct {
	resources     []byte
	cancel        context.CancelFunc
	denied        bool
	last          wifiReading
	until         time.Time
	armed         bool
	status        string
	pendingScene  string
	confirming    string
	observingLive bool
	next          time.Time
	pending       <-chan wifiReading
	revision      [32]byte
}

var wifi wifiSession

func cancelObservation() {
	if wifi.cancel != nil {
		wifi.cancel()
		wifi.cancel = nil
	}
	wifi.pending = nil
}
func resetWifi() { cancelObservation(); wifi = wifiSession{} }
func pollWifi() {
	c := tray.catalog
	if !c.automatic || previewOnly() || tray.quitting {
		resetWifi()
		return
	}
	if c.autoConsent && homeMode() {
		wifi.armed = true
	}
	if !wifi.armed {
		return
	}
	// Only the installed home client can restart without a prompt. Keep
	// one-time Wi-Fi observation and the portable client idle-only.
	online := liveConnected() && live.appliedAutomatic && !livePending() && c.autoConsent && recoveryEnabled()
	if wifi.pending != nil && wifi.observingLive != online {
		cancelObservation()
	}
	if tray.menu || formDraft != nil || (tray.phase != trayIdle && !online) || (!c.autoConsent && !visible()) || (!c.hasWifi && !c.hasRegions) {
		cancelObservation()
		wifi.next = time.Time{}
		return
	}
	if wifi.pending == nil {
		if time.Now().Before(wifi.next) {
			return
		}
		lib, e := currentLibrary()
		policy, pe := c.policy(lib)
		if e != nil || pe != nil {
			wifi.status = "配置已变化，请刷新"
			wifi.next = time.Now().Add(10 * time.Second)
			return
		}
		ctx, cancel := context.WithCancel(context.Background())
		wifi.cancel = cancel
		result := make(chan wifiReading, 1)
		wifi.pending = result
		wifi.observingLive = online
		wifi.revision = c.revision
		cached, until := wifi.last, wifi.until
		go func() {
			r := observeNetwork(ctx, c, policy, cached, until)
			if online && ctx.Err() == nil {
				r = prepareObservedScene(ctx, r, c, lib, policy)
			}
			result <- r
		}()
		return
	}
	select {
	case r := <-wifi.pending:
		cancelObservation()
		if wifi.revision != c.revision {
			return
		}
		wifi.next = time.Now().Add(10 * time.Second)
		if r.looked {
			wifi.last = r
			wifi.last.resources = nil
			wifi.until = time.Now().Add(10 * time.Minute)
			if r.country == "" {
				wifi.until = time.Now().Add(20 * time.Second)
			}
		} else if r.path != wifi.last.path || r.name != wifi.last.name {
			wifi.last = wifiReading{}
		}
		processWifi(r)
	default:
	}
}
func processWifi(r wifiReading) {
	defer refreshTray()
	wifi.denied = r.denied
	if r.unavailable && r.country == "" {
		wifi.armed = false
		wifi.next = time.Now().Add(time.Minute)
		wifi.status = "Wi-Fi 不可用，检查权限或连接"
		if r.denied {
			wifi.status = "Wi-Fi 名称需开启 Windows 定位"
		}
		return
	}
	if r.name == "" && r.country == "" {
		wifi.status = "没判断出来，保持当前选择"
		return
	}
	lib, err := currentLibrary()
	if err != nil {
		wifi.armed = false
		wifi.status = "无法读取配置库"
		return
	}
	p, err := tray.catalog.policy(lib)
	if err != nil {
		wifi.armed = false
		wifi.status = "配置已变更，请刷新"
		return
	}
	result, err := p.pick(r.name, r.country)
	if err != nil {
		wifi.armed = false
		wifi.status = "无法匹配，保持选择"
		return
	}
	if result.ID == "" {
		wifi.status = selectionReason("", r.country, false)
		if r.denied {
			wifi.status = "Wi-Fi 名称需开启 Windows 定位"
		}
		return
	}
	if result.ID != tray.catalog.active {
		if tray.homeSession && tray.phase == trayOnline {
			if r.prepared != result.ID || !r.path.valid() || r.path != regionPath() || (tray.catalog.hasWifi && !previewOnly() && connectedWifi().name != r.name) {
				wifi.status = "新场景尚未就绪，保留当前连接，稍后重试"
				wifi.next = time.Now().Add(5 * time.Second)
				return
			}
			stopTray()
			if tray.phase == trayStopping {
				wifi.pendingScene = result.ID
				wifi.resources = r.resources
				wifi.status = "正在切换到「" + sceneTitle(result.ID) + "」"
			}
			return
		}
		if err = applyChange(catalogEdit{op: "automatic", id: result.ID, enabled: true}); err != nil {
			wifi.armed = false
			wifi.status = "选择未保存，请刷新"
			return
		}
		if name := sceneTitle(result.ID); name != "" {
			notifyUser(loadStartup().NotifyScenario, "场景已切换", tr("已自动切换到「"+name+"」", "Switched automatically to “"+name+"”"))
		}
	}
	if result.Reason == "country" {
		wifi.status = selectionReason("", r.country, true)
	} else {
		wifi.status = selectionReason(r.name, "", true)
	}
}

func observeNetwork(ctx context.Context, c catalog, policy autoPolicy, cached wifiReading, until time.Time) wifiReading {
	var r wifiReading
	if c.hasWifi {
		r = connectedWifi()
	}
	match, err := policy.pick(r.name, "")
	if ctx.Err() == nil && err == nil && match.ID == "" && c.hasRegions && c.autoConsent {
		r.path = regionPath()
		if cached.looked && r.path == cached.path && r.name == cached.name && time.Now().Before(until) {
			r.country = cached.country
		} else {
			r.looked = true
			r.country = regionOnPath(ctx, r.path)
			if r.path != regionPath() || (c.hasWifi && connectedWifi().name != r.name) {
				return wifiReading{}
			}
		}
	}
	return r
}
