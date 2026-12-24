package main

import (
	"crypto/rand"
	"fmt"
	"golang.org/x/sys/windows"
	"os"
	"strings"
	"time"
	"unsafe"
)

// Only the standard desktop launch replaces the offline preview and legacy
// single-host lab dial. Never create a library or open a vault for self-check.
func homeMode() bool {
	return trayBuild == "1" && !tray.previewLocked && !previewOnly() && !tray.options.target.IsValid()
}
func homeSelection() systemSelection {
	sel := tray.catalog.systemSelection(false)
	if sel.server == "" {
		for i, l := range tray.catalog.lines {
			if l.usable() && validVPNServer(l.server) {
				return tray.catalog.accountSelection(memberChoice{id: l.id, ordinal: i + 1}, false)
			}
		}
	}
	return sel
}
func (s systemSelection) slot() string { return accountSlot(editionName(), s) }

// An account belongs to a VPN line. Proxy lines need none, so a scene
// without AnyConnect connects without this prompt. Never save a server-only
// account that no dial can reach.
func noVPNLine() {
	if message("XDial", "还没有可用的 AnyConnect VPN 线路，因此没有需要填写的账号。\n\n只使用直连和代理线路（Trojan、Shadowsocks、VMess、AnyTLS）的场景不需要账号，可直接连接。需要 VPN 时，请在设置的「线路」页添加 VPN 线路并填写账号，再在场景中使用这条线路。是否现在打开设置？", 0x24) {
		showSettings()
	}
}
func homeDial() {
	if tray.menu || tray.quitting || loginWindow != nil || settingsWindow != nil || formDraft != nil {
		return
	}
	if tray.homeSession {
		stopTray()
		return
	}
	if !tray.canStart() {
		return
	}
	// A deliberate click replaces any pending recovery with a fresh intent.
	recoveryStop()
	if dialHome(false) == nil {
		recoveryManual()
	}
}

// errAutoSkipped marks a precondition that only the user can fix. Automatic
// recovery and launch connection stop instead of opening a window.
type errAutoSkipped struct{ reason string }

func (e errAutoSkipped) Error() string { return e.reason }

// dialHome starts one managed or portable dial. With auto set it never opens
// a window, never asks for authorization and only runs on the service build.
func dialHome(auto bool) error {
	skip := func(reason string, interactive func()) error {
		if !auto && interactive != nil {
			interactive()
		}
		return errAutoSkipped{reason}
	}
	if auto && !installedHome() {
		return errAutoSkipped{"便携版不支持自动连接"}
	}
	// An all-direct scene still starts the packet session. This mirrors the
	// Mac home screen: automatic selection may show the scene as connected
	// while all traffic remains direct and no AnyConnect tunnel is created.
	scene := tray.catalog.scene(tray.catalog.active)
	direct := scene.vpnID == "" && !scene.routed
	proxy := scene.vpnID == "" && scene.routed
	sel, slot, target := tray.catalog.proxySelection(), "", ""
	if direct {
		sel = tray.catalog.directSelection()
		if sel.scene == "" {
			return skip("当前场景无法启动", func() { message("当前场景", "当前场景配置已变化，请刷新后重试。", 0x40) })
		}
		slot = directSlot(editionName(), sel.scene)
		target = "当前场景　" + tray.catalog.sceneCard(sel.scene).scene + "\n全部流量按当前场景直连"
	} else if proxy {
		slot, target = proxySlot(sel), "当前场景　"+tray.catalog.sceneCard(sel.scene).scene+"\n只用直连和代理线路，无需账号"
	} else {
		sel = homeSelection()
		if sel.temporary || sel.server == "" {
			return skip("当前场景的 VPN 线路不可用", func() {
				message("XDial", "当前场景使用的 AnyConnect VPN 线路不可用（已停用、跳过证书验证或缺少服务器地址）。请在设置中检查这条线路，或改用其他场景。", 0x40)
			})
		}
		account, e := readAccount(sel.slot())
		if e != nil || account.Server != sel.server {
			return skip("未保存此线路的账号", showAccount)
		}
		slot, target = sel.slot(), account.Server
		account = savedAccount{}
	}
	lib, e := currentLibrary()
	if e != nil || tray.catalog.checkSnapshot(lib) != nil {
		return skip("配置已变化，请手动连接", func() { showError(errChanged) })
	}
	// Both editions route through the sing-box packet engine, which alone
	// decides DNS, routing and forwarding. The public edition has no bundled
	// rules; its worker fetches URL rule sets directly before sign-in.
	raw, err := packetProfile(lib, sel)
	if err == nil && proxy {
		_, err = packetEndpoints(raw)
	}
	if err == nil && employeeProfile != "" {
		err = validatePacket(raw)
	}
	if err != nil {
		return skip("场景规则无法加载", func() { showError(err) })
	}
	snapshot, err := reviewedLines(raw)
	if err != nil {
		return errPacketScene
	}
	// Local SOCKS5 sharing is part of the reviewed request, so a running
	// session never picks up a later change of the switch or port.
	share := loadStartup().sharePort()
	payload := packetShareRequest(sel, share)
	if direct {
		payload = withShare(directRequest(sel), share)
	}
	internet := true
	scopeText := "按当前场景的域名、IP 和随包规则分流，默认走直连。"
	if employeeProfile == "" {
		scopeText = "按当前场景的域名、IP 和规则集分流，默认走直连。网址规则集会在连接前直接下载。"
	}
	if direct {
		scopeText = "按当前场景的规则全部直连，不建立 AnyConnect 隧道。"
	} else if proxy {
		payload = withShare(proxyRequest(sel), share)
		if d := tray.catalog.scene(sel.scene).defaultID; d != "direct" && d != "" {
			scopeText = strings.Replace(scopeText, "默认走直连", "默认走代理线路", 1)
		}
		scopeText += "接管本机全部 IPv4 和 IPv6。代理服务器地址会在连接前解析一次并排除在接管范围外；本地网络和已有路由沿用系统网络。"
	} else {
		if tray.catalog.scene(sel.scene).defaultID == sel.line {
			scopeText = strings.Replace(scopeText, "默认走直连", "默认走 VPN", 1)
		}
		scopeText += "接管网关允许的 IPv4 和本机 IPv6。已有本地路由和范围外流量沿用系统网络。"
	}
	if share != 0 {
		scopeText += fmt.Sprintf("同时开放本机 SOCKS5 127.0.0.1:%d，仅本机程序可用。", share)
	}
	tray.menu = true
	defer func() { tray.menu = false }()
	managed := installedHome()
	if managed && brokerPID() == 0 {
		// The service can still be starting after sign-in or resume.
		if auto {
			return errLease
		}
		showError(errLease)
		return errLease
	}
	if !managed {
		title, how := "连接 VPN", "将使用已保存的账号连接一次。"
		if direct {
			title, how = "启用场景分流", "将启用当前场景的纯直连分流，不使用 VPN 账号。"
		}
		if proxy {
			title, how = "连接代理线路", "不使用 VPN，也不需要账号。"
		}
		ok := message(title, target+"\n\n"+scopeText+"\n\n"+how+"Windows 会请求授权，首次使用可能安装 Wintun 驱动。连接期间会添加临时网卡、路由和 DNS，影响所有应用。是否继续？", 0x134)
		if !ok {
			return errCancelled
		}
	}
	current := homeSelection()
	if direct {
		current = tray.catalog.directSelection()
	} else if proxy {
		current = tray.catalog.proxySelection()
	}
	fresh, e := currentLibrary()
	if e != nil || tray.catalog.checkSnapshot(fresh) != nil || fresh != lib || tray.quitting || sel != current || !tray.canStart() {
		return skip("配置已变化，请手动连接", func() { showError(errChanged) })
	}
	exe, e := os.Executable()
	if e != nil {
		return errAutoSkipped{"无法定位程序"}
	}
	id := fmt.Sprintf("%d-%s", os.Getpid(), rand.Text())
	payload = "@" + slot + "\n" + payload
	s := &tray.session
	if auto && wifi.confirming == sel.scene && wifi.confirming != "" {
		s.resources = string(wifi.resources)
	}
	args, e := s.systemArgs(id, payload)
	if e != nil {
		return skip(e.Error(), func() { showError(e) })
	}
	tray.start()
	tray.homeSession = true
	tray.traffic = trafficMeter{}
	tray.diagnostic = diagnostics{home: true}
	tray.diagnostic.record(requestLaunch, time.Now())
	home.alias = homeAlias(id)
	home.internet = internet
	home.packet = true
	home.proxy = proxy
	home.direct = direct
	home.routed = false
	home.lastSample = time.Time{}
	home.expanded = false
	home.details = false
	home.facts = tray.catalog.connectionFacts(sel, share)
	layoutPanel()
	refreshTray()
	key := s.dialKey(id, payload)
	s.probes, e = openProbeChannel(key, true)
	if e == nil {
		if managed {
			e = s.launchManaged(exe, key, id)
		} else {
			e = s.launchWorker(tray.hwnd, exe, key, args)
		}
	}
	if e != nil {
		s.close()
		tray.homeSession = false
		tray.diagnostic.finish(exitCancelled, time.Now())
		tray.finish(exitCancelled)
		refreshTray()
		if e != errCancelled && !auto {
			showError(e)
		}
		return e
	}
	wifi.resources = nil
	tray.diagnostic.record(workerStarted, time.Now())
	liveLatency = newLatencyRunner(sel.revision)
	s.active = &activeConnection{connectionLines: snapshot, catalog: tray.catalog, runner: liveLatency}
	live.start(raw, sel, tray.catalog.automatic)
	if tray.quitting {
		stopTray()
	}
	return nil
}
func pollHome() {
	s := &tray.session
	if s.proc == 0 {
		return
	}
	if s.gateway != 0 {
		if r, _ := windows.WaitForSingleObject(s.verified, 0); r == windows.WAIT_OBJECT_0 {
			s.releaseGateway()
			s.resources = ""
		}
	}
	r, e := windows.WaitForSingleObject(s.proc, 0)
	if e != nil {
		stopTray()
		return
	}
	s.observe(&tray.diagnostic, time.Now())
	if r == windows.WAIT_OBJECT_0 {
		pendingScene := wifi.pendingScene
		wifi.pendingScene = ""
		cleaned, e := windows.WaitForSingleObject(s.cleaned, 0)
		failed, failureErr := windows.WaitForSingleObject(s.failed, 0)
		var code uint32
		if windows.GetExitCodeProcess(s.proc, &code) != nil {
			code = exitCleanup
		}
		s.close()
		tray.homeSession = false
		live.end()
		switch {
		case e != nil || cleaned != windows.WAIT_OBJECT_0 || failureErr != nil || code == exitCleanup:
			tray.diagnostic.finish(exitCleanup, time.Now())
			tray.finish(exitCleanup)
			recoveryEnded(exitCleanup)
		case failed == windows.WAIT_OBJECT_0:
			tray.diagnostic.finish(homeDiagnosticCode(code), time.Now())
			tray.finish(exitLost)
			tray.detail = "请检查账号、网关和接入范围"
			if home.proxy {
				tray.detail = "请检查代理线路和本机网络"
			}
			if code == exitRejected {
				tray.detail = "账号或证书未通过，请检查账号"
			}
			recoveryEnded(code)
		default:
			ended := uint32(exitCancelled)
			if tray.diagnostic.seen(stopRequested) {
				ended = 0
			}
			tray.diagnostic.finish(ended, time.Now())
			tray.finish(exitCancelled)
			tray.detail = "已断开"
			recoveryEnded(exitCancelled)
			if pendingScene != "" && !tray.quitting && recoveryEnabled() {
				if err := resumeAutoScene(pendingScene, applyChange, rec.ctl); err != nil {
					recoveryStop()
					showError(err)
				} else {
					wifi.armed = true
					wifi.confirming = pendingScene
					wifi.status = "正在连接「" + sceneTitle(pendingScene) + "」"
				}
			}
		}
		refreshTray()
		if tray.quitting && tray.phase != trayUnverified {
			exitTray()
			return
		}
		tray.quitting = false
		showTray()
		return
	}
	switch s.systemNotice(tray.phase == trayStopping) {
	case noticeOnline:
		if tray.phase == trayStarting {
			recoveryOnline()
			if id := wifi.confirming; id != "" && id == tray.catalog.active {
				wifi.status = "已自动切换到「" + sceneTitle(id) + "」"
				notifyUser(loadStartup().NotifyScenario, "场景已切换", tr(wifi.status, "Switched automatically to “"+sceneTitle(id)+"”"))
			}
			wifi.confirming = ""
			wifi.resources = nil
		}
		tray.ready(time.Now())
		// The worker reads the library before it reports ready.
		tray.live = tray.phase == trayOnline
		if on, e := windows.WaitForSingleObject(s.checking, 0); e == nil {
			home.routed = on == windows.WAIT_OBJECT_0
		}
		sampleHome(time.Now())
	case noticeFailed, noticeEnded:
		tray.phase = trayStopping
		tray.detail = "正在清理连接"
	case noticeStopping:
		tray.stopping()
	}
	if visible() || time.Since(tray.lastPoll) > time.Second {
		tray.lastPoll = time.Now()
		refreshTray()
	}
}

// A managed dial inherits the tray's standard user token. Never fall back
// to runas if service admission or startup fails.
func (s *traySession) launchManaged(exe, key, id string) error {
	if s.create(key) != nil {
		return errLease
	}
	var si windows.StartupInfo
	var pi windows.ProcessInformation
	si.Cb = uint32(unsafe.Sizeof(si))
	args := windows.ComposeCommandLine([]string{exe, "-managed-home-worker", id})
	if e := windows.CreateProcess(wide(exe), wide(args), nil, nil, false, 0, nil, nil, &si, &pi); e != nil {
		return errLease
	}
	windows.CloseHandle(pi.Thread)
	s.proc = pi.Process
	return nil
}
