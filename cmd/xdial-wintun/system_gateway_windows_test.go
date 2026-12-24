package main

import (
	"crypto/rand"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Exercise the mapping and event binding in a separate ordinary test process.
// No worker launch, UAC, credentials, adapter, or login is involved.
func TestSystemGatewayWindows(t *testing.T) {
	const server = "lab-gateway.example.test:8443\n10.1.2.0/24"
	resources := strings.Repeat("resource", 9000)
	if flag.NArg() == 1 {
		var receiver traySession
		defer receiver.close()
		var err error
		receiver.proc, err = windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(os.Getppid()))
		if err != nil {
			t.Fatal(err)
		}
		if got, e := receiver.acceptGateway(flag.Arg(0), true); e != nil || got != server || receiver.resources != resources {
			t.Fatal("gateway copy failed", e)
		}
		if !receiver.takeFocus() || receiver.takeFocus() || receiver.stopped() {
			t.Fatal("missing or repeated focus request across processes")
		}
		return
	}
	id := fmt.Sprintf("%d-%s", os.Getpid(), rand.Text())
	var sender, duplicate, manual traySession
	defer sender.close()
	defer duplicate.close()
	defer manual.close()
	sender.resources = resources
	args, e := sender.systemArgs(id, server)
	if e != nil || args != "-system-line-worker "+id || strings.Contains(args, "lab-gateway") || strings.Contains(args, "10.1.2.") {
		t.Fatal("selected gateway launch", e)
	}
	if e = sender.create(sender.dialKey(id, server)); e != nil {
		t.Fatal(e)
	}
	if duplicate.offerGateway(id, "other.example.test") == nil {
		t.Fatal("existing mapping overwritten")
	}
	if args, e = manual.systemArgs(id, ""); e != nil || manual.gateway != 0 || args != "-system-worker "+id {
		t.Fatal("manual mode changed")
	}
	if windows.SetEvent(sender.focus) != nil || windows.SetEvent(sender.focus) != nil {
		t.Fatal("cannot signal the synthetic worker")
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestSystemGatewayWindows$", "-test.timeout=15s", "--", id)
	if out, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("%v %s", e, out)
	}
	if r, _ := windows.WaitForSingleObject(sender.verified, 0); r != windows.WAIT_OBJECT_0 {
		t.Fatal("missing acknowledgement")
	}
	sender.releaseGateway()
	if _, e := readGateway(id); e == nil {
		t.Fatal("mapping survived acknowledgement")
	}
	if e := duplicate.offerGateway(id, "other.example.test"); e != nil {
		t.Fatal(e)
	}
	var reader traySession
	defer reader.close()
	reader.proc, e = windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(os.Getpid()))
	if e != nil {
		t.Fatal(e)
	}
	if _, e := reader.acceptGateway(id, true); e == nil {
		t.Fatal("different endpoint accepted")
	}
}

func TestSystemGatewayHiddenWindow(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	d := loginDialog{server: "gateway.example.test:8443", system: &traySession{}}
	loginWindow = &d
	defer func() { loginWindow = nil }()
	tpl := d.template()
	var instance windows.Handle
	if err := windows.GetModuleHandleEx(windows.GET_MODULE_HANDLE_EX_FLAG_UNCHANGED_REFCOUNT, nil, &instance); err != nil {
		t.Fatal(err)
	}
	h, _, e := user32.NewProc("CreateDialogIndirectParamW").Call(uintptr(instance), uintptr(unsafe.Pointer(&tpl[0])), 0, loginCallback, 0)
	if h == 0 {
		t.Fatal(e)
	}
	defer func() {
		user32.NewProc("DestroyWindow").Call(h)
		if d.font != 0 {
			gdi.NewProc("DeleteObject").Call(d.font)
		}
	}()
	ui := settingsDialog{hwnd: h}
	style, _, _ := user32.NewProc("GetWindowLongW").Call(ui.ctrl(loginServer), ^uintptr(15))
	if value, ok := formText(ui.ctrl(loginServer)); !ok || value != d.server || style&0x800 == 0 || ui.ctrl(loginSystem) != 0 || ui.ctrl(loginSceneVPN) != 0 {
		t.Fatal("gateway must be pinned")
	}
	for _, id := range []uintptr{loginUser, loginPassword} {
		if value, ok := formText(ui.ctrl(id)); !ok || value != "" {
			t.Fatal("prefilled account")
		}
	}
	if d.pending != nil || d.web != nil {
		t.Fatal("unexpected login")
	}

	// The real native controls remain inside a hidden synthetic worker window.
	visible := func(id uintptr) bool {
		style, _, _ := user32.NewProc("GetWindowLongW").Call(ui.ctrl(id), ^uintptr(15))
		return style&0x10000000 != 0
	}
	if visible(loginExcluded) || visible(loginCoverage) || visible(loginTarget) || visible(loginDNS) || visible(loginDNSDetails) {
		t.Fatal("route controls before login")
	}
	plan := coverageFixture(t, true)
	done := make(chan struct{})
	closed := 0
	d.web = &webSession{systemPlan: &plan, systemDNS: new(systemDNSStats), done: done, close: func() { closed++ }}
	d.scoped = true
	d.showSession(true)
	if !visible(loginCoverage) || visible(loginTarget) {
		t.Fatal("incorrect initial session controls")
	}
	for i := 0; i < 2; i++ {
		loginProc(h, 0x111, loginCoverage, ui.ctrl(loginCoverage))
		if !d.viewingCoverage || d.viewingExcluded || !visible(loginExcluded) || !visible(loginTarget) || visible(loginServer) || visible(loginUser) || visible(loginTraffic) || !visible(formCancel) {
			t.Fatal("wrong details layout")
		}
		if v, ok := formText(ui.ctrl(loginPrefixes)); !ok || v != plan.routeList() {
			t.Fatal("wrong list")
		}
		for _, tc := range []struct{ input, want string }{{"10.8.0.53", "10.8.0.32/27"}, {"10.8.0.64/26", "10.8.0.80/28"}, {"10.8.0.53/24", ""}, {"", plan.routeList()}} {
			ui.label(loginTarget, tc.input)
			if got, ok := formText(ui.ctrl(loginPrefixes)); !ok || got != tc.want {
				t.Fatal("wrong filtered routes", got)
			}
		}
		ui.label(loginTarget, "10.8.0.64")
		if v, _ := formText(ui.ctrl(loginTargetResult)); !strings.Contains(v, "已有的路由") {
			t.Fatal(v)
		}
		ui.label(loginTarget, "10.8.0.53")
		if v, _ := formText(ui.ctrl(loginTargetResult)); !strings.Contains(v, "已接入") {
			t.Fatal(v)
		}
		ui.label(loginTarget, "10.8.0.0/24")
		if v, ok := formText(ui.ctrl(loginTargetResult)); !ok || !strings.Contains(v, "部分接入 · 78 / 256") || !strings.Contains(v, "网关范围外 128") {
			t.Fatal(v)
		}
		const multiple = "10.8.0.53,10.8.0.32/28,10.8.0.64/28,10.8.0.64,10.8.0.40,10.8.0.53"
		if ui.send(loginTarget, 0xd5, 0, 0) < len(multiple) {
			t.Fatal("target edit too short")
		}
		ui.label(loginTarget, multiple)
		if v, _ := formText(ui.ctrl(loginPrefixes)); v != "10.8.0.32/27" {
			t.Fatal("duplicate route", v)
		}
		if v, _ := formText(ui.ctrl(loginTargetResult)); !strings.Contains(v, "17 / 33") {
			t.Fatal("wrong address union", v)
		}
		loginProc(h, 0x111, loginExcluded, ui.ctrl(loginExcluded))
		if !d.viewingExcluded {
			t.Fatal("missing exclusions")
		}
		for _, input := range []string{"10.8.0.64/26", "10.8.0.53/24", "10.8.0.53", "", "10.8.0.0/24", "10.8.0.53,invalid", multiple} {
			ui.label(loginTarget, input)
			if got, ok := formText(ui.ctrl(loginPrefixes)); !ok || got != plan.excludedRanges(input) {
				t.Fatal("wrong exclusions", input, got)
			}
		}
		loginProc(h, 0x111, loginDNS, ui.ctrl(loginDNS))
		if !d.viewingDNS || visible(loginExcluded) || !visible(loginDNSDetails) || visible(loginTarget) || visible(loginPrefixes) || !visible(formCancel) {
			t.Fatal("DNS details layout")
		}
		d.web.systemDNS.byServer[0].queries.Add(1)
		d.web.systemDNS.byServer[0].add(true, 0x8203)
		if style, _, _ := user32.NewProc("GetWindowLongW").Call(ui.ctrl(loginDNSDetails), ^uintptr(15)); style&0x804 != 0x804 {
			t.Fatal("DNS details need a read-only multiline control")
		}
		d.refreshDNS()
		if v, ok := formText(ui.ctrl(loginDNSDetails)); !ok || v != d.web.systemDNS.details(plan) || !strings.Contains(v, "10.8.0.53 → 10.8.0.32/27") || !strings.Contains(v, "域名不存在") || !strings.Contains(v, "截断") {
			t.Fatal("DNS route mismatch")
		}
		if i == 0 {
			loginProc(h, 0x111, loginDNS, ui.ctrl(loginDNS))
			if v, _ := formText(ui.ctrl(loginTarget)); v != multiple || d.viewingDNS || !visible(loginTarget) {
				t.Fatal("lost route filter")
			}
			if v, _ := formText(ui.ctrl(loginDNSDetails)); v != "" {
				t.Fatal("retained DNS")
			}
			if v, _ := formText(ui.ctrl(loginPrefixes)); !d.viewingExcluded || v != "本机已有路由 · 16 个地址\r\n10.8.0.64/28" {
				t.Fatal("lost exclusions")
			}
			loginProc(h, 0x111, loginExcluded, ui.ctrl(loginExcluded))
			if v, _ := formText(ui.ctrl(loginPrefixes)); d.viewingExcluded || v != "10.8.0.32/27" {
				t.Fatal("lost routes")
			}
			d.showDNS(true)
			d.showCoverage(false)
			if !visible(loginTraffic) || visible(loginTarget) || visible(loginPassword) {
				t.Fatal("return to status")
			}
		} else {
			close(done)
			d.refreshDNS()
			if v, _ := formText(ui.ctrl(loginDNSDetails)); v != "" {
				t.Fatal("stale DNS")
			}
			d.updateTarget()
			if v, _ := formText(ui.ctrl(loginTargetResult)); v != "" {
				t.Fatal("stale query")
			}
			d.disconnect()
			d.disconnect()
			d.showCoverage(true)
			if visible(loginCoverage) || visible(loginExcluded) || d.viewingExcluded || d.viewingCoverage || closed != 1 {
				t.Fatal("stale details after disconnect")
			}
		}
		for _, id := range []uintptr{loginCoverageSummary, loginPrefixes, loginTarget, loginTargetResult, loginDNSDetails} {
			if v, ok := formText(ui.ctrl(id)); !ok || v != "" || visible(id) {
				t.Fatal("retained address or query", id)
			}
		}
	}

	// Exercise the worker timer with two valid, unsignalled wait handles.
	for _, handle := range []*windows.Handle{&d.system.proc, &d.system.stop} {
		event, err := windows.CreateEvent(nil, 1, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		*handle = event
		defer windows.CloseHandle(event)
	}
	for _, issue := range []*systemPlanIssue{
		{cause: errSystemDNS, reasons: outsideScene | existingRoute, scoped: true, candidate: 256, permitted: 128, remaining: 64},
		{cause: errSystemScope, reasons: outsideInclude, scoped: true, candidate: 256},
	} {
		d.finished = false
		d.pending = make(chan loginResult, 1)
		d.pending <- loginResult{status: issue.advice(), issue: issue}
		loginProc(h, 0x113, 1, 0)
		if !d.finished || d.pending != nil || d.web != nil || visible(loginCoverage) || visible(loginUser) || visible(loginPassword) || visible(formSave) {
			t.Fatal("rejected session still active")
		}
		rows := issue.details()
		for id, want := range map[uintptr]string{loginStatus: issue.advice(), loginHeading: "系统 VPN 未接入", loginElapsed: rows[0], loginTraffic: rows[1], loginConnections: rows[2], loginFailures: rows[3], formCancel: "关闭"} {
			if got, ok := formText(ui.ctrl(id)); !ok || got != want || !visible(id) {
				t.Fatal("missing issue field", id)
			}
		}
	}
}
