package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/kafeifei/xdial/core/recovery"
)

// Connection intent follows the shared recovery controller used by the
// other desktop hosts: an unexpected drop or unreachable gateway retries on
// a 2/5/10/20/30 s budget, a new network grants a new budget, and rejected
// credentials, certificates or plans end recovery. A manual disconnect,
// exit or deliberate click always clears the intent first.
type homeRecovery struct {
	ctl         *recovery.ConnectionController
	base        time.Time
	epoch       int64
	auto        bool // the current dial was started without a click
	launch      bool // launch auto-connect is waiting for its first dial
	launchUntil time.Time
	stopped     string // why recovery ended, shown until the next dial
	dropped     bool   // a connected session dropped; announce its return
}

var rec = homeRecovery{ctl: recovery.NewConnectionController(), base: time.Now()}

// Monotonic milliseconds, as the controller requires.
func recNow() int64 { return time.Since(rec.base).Milliseconds() }

// Only the service build can dial without an authorization prompt.
func recoveryEnabled() bool { return homeMode() && installedHome() }

// The physical path to the Internet identifies the network. An empty value
// means no usable path, which parks recovery until one appears.
func underlayID() string {
	p := regionPath()
	if !p.valid() {
		return ""
	}
	return fmt.Sprintf("%x|%s|%s", p.luid, p.source, p.hop)
}

type recoverySnapshot struct {
	desired bool
	phase   string
	wait    int64
}

func recState() recoverySnapshot {
	var s struct {
		Desired bool   `json:"desired"`
		Phase   string `json:"phase"`
	}
	_ = json.Unmarshal([]byte(rec.ctl.Snapshot()), &s)
	return recoverySnapshot{s.Desired, s.Phase, rec.ctl.RetryAfter(recNow())}
}

func recoveryStop() {
	rec.ctl.RequestConnection(false)
	rec.epoch, rec.auto, rec.launch, rec.dropped = 0, false, false, false
}

// Called only after dialHome(false) has already started a worker. Its
// completion will settle this attempt. Never use this to schedule a dial.
func recoveryManual() {
	rec.stopped = ""
	if !recoveryEnabled() {
		return
	}
	rec.ctl.RequestConnection(true)
	rec.ctl.ObserveUnderlay(underlayID())
	rec.epoch = rec.ctl.NextAttempt(recNow())
	rec.auto = false
}

func recoveryOnline() {
	if rec.dropped {
		notifyUser(loadStartup().NotifyDisconnect, "已重新连接", "XDial 已恢复连接")
	}
	rec.dropped = false
	rec.ctl.CompleteAttempt(rec.epoch, true, false, recNow())
	rec.auto, rec.launch, rec.stopped = false, false, ""
}

// Called once for every finished home session.
func recoveryEnded(code uint32) {
	st := recState()
	rec.auto = false
	if !st.desired {
		return
	}
	switch code {
	case exitLost, exitOffline:
		if code == exitLost && !rec.dropped {
			rec.dropped = true
			notifyUser(loadStartup().NotifyDisconnect, "连接意外中断", "正在自动恢复连接")
		}
		rec.ctl.CompleteAttempt(rec.epoch, false, true, recNow())
	case exitRejected:
		rec.ctl.CompleteAttempt(rec.epoch, false, false, recNow())
		rec.stopped = "账号或证书未通过，已停止自动重连"
	case exitCleanup:
		// Never dial again over an adapter whose cleanup is unverified.
		recoveryStop()
		rec.stopped = ""
	default:
		rec.ctl.CompleteAttempt(rec.epoch, false, false, recNow())
		rec.stopped = "无法自动恢复连接，请检查当前场景配置"
	}
	if st := recState(); st.desired {
		tray.phase, tray.detail = trayIdle, ""
	}
}

// Windows resumed: give the same network one fresh attempt.
func recoveryResume() {
	if recState().desired && !tray.homeSession {
		rec.ctl.NetworkBecameReachable()
	}
}

// Wait briefly for the first automatic scene decision before a launch
// connection, so it dials the scene chosen for this network.
func launchWaiting() bool {
	if !rec.launch || !tray.catalog.automatic || !tray.catalog.autoConsent || (!tray.catalog.hasWifi && !tray.catalog.hasRegions) {
		return false
	}
	return wifi.status == "" && time.Now().Before(rec.launchUntil)
}

func pollRecovery() {
	if pollLiveRedial() {
		return
	}
	if !recoveryEnabled() || tray.homeSession || tray.menu || tray.quitting || loginWindow != nil || settingsWindow != nil || formDraft != nil {
		return
	}
	st := recState()
	if !st.desired || !tray.canStart() {
		return
	}
	rec.ctl.ObserveUnderlay(underlayID())
	if launchWaiting() {
		return
	}
	epoch := rec.ctl.NextAttempt(recNow())
	if epoch == 0 {
		return
	}
	rec.epoch, rec.auto = epoch, true
	e := dialHome(true)
	if e == nil {
		return
	}
	rec.auto = false
	var skipped errAutoSkipped
	if errors.As(e, &skipped) {
		rec.ctl.CompleteAttempt(epoch, false, false, recNow())
		rec.stopped = "自动连接已跳过：" + skipped.reason
		rec.launch = false
		tray.phase, tray.detail = trayIdle, ""
		refreshTray()
		return
	}
	// The service or the session launch was not ready yet.
	rec.ctl.CompleteAttempt(epoch, false, true, recNow())
	tray.phase, tray.detail = trayIdle, ""
	refreshTray()
}

// startHome arms launch auto-connect once per tray process.
func startHome() {
	if !recoveryEnabled() || !loadStartup().AutoConnect {
		return
	}
	rec.ctl.RequestConnection(true)
	rec.launch = true
	rec.launchUntil = time.Now().Add(12 * time.Second)
}

// recoveryLabels overrides the idle panel text while recovery is pending.
func recoveryLabels() (string, string, bool) {
	if !recoveryEnabled() {
		return "", "", false
	}
	if tray.phase == trayStarting && rec.auto {
		if rec.launch {
			return "连接中", "启动时自动连接", true
		}
		return "重连中", "正在恢复连接", true
	}
	if !tray.canStart() || tray.homeSession {
		return "", "", false
	}
	st := recState()
	if !st.desired {
		if rec.stopped != "" {
			return "未连接", rec.stopped, true
		}
		return "", "", false
	}
	switch {
	case rec.launch:
		return "未连接", "正在判断所在网络，稍后自动连接", true
	case st.phase == "backoff":
		wait := (st.wait + 999) / 1000
		return "重连中", tr(fmt.Sprintf("连接中断，%d 秒后重试", wait), fmt.Sprintf("Connection lost; retrying in %d s", wait)), true
	case st.phase == "waiting_network" && underlayID() == "":
		return "重连中", "等待网络恢复", true
	case st.phase == "waiting_network":
		return "重连中", "自动重连已暂停，网络变化时会再试", true
	}
	return "重连中", "正在恢复连接", true
}
