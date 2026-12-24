package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"

	"github.com/kafeifei/xdial/core/config"
)

// Mac saves every library edit while connected and never touches the running
// data plane: a changed plan shows "修改已保存，当前连接尚未应用" with
// 应用并重连. The Windows worker compiled its packet plan from one reviewed
// revision, so a save only marks the session as pending.

// errSceneLive mirrors the Mac guard on the scene the session uses. The
// standard client cannot switch scenes while connected.
var errSceneLive = errors.New("当前连接正在使用这个场景。连接中不能切换或删除当前场景，请先断开连接。")

const (
	livePendingTitle = "修改已保存，当前连接尚未应用"
	livePendingHint  = "断开并重新连接后生效"
	liveEditNote     = "连接中可修改，断开并重新连接后生效"
)

// liveEditAllowed keeps the active scene of a live session. Every other
// library edit is saved for the next connect.
func liveEditAllowed(before, after catalog, view trayView, change catalogEdit) error {
	if view.canStart() {
		return nil
	}
	if after.active != before.active || after.scene(before.active).id == "" {
		return errSceneLive
	}
	if after.automatic != before.automatic && change.op != "automatic" {
		return errSceneLive
	}
	return nil
}

// livePlan fingerprints what a connect from this library would run: the
// scoped packet profile of the active scene plus the reviewed VPN endpoint.
// Display names and anything the scene cannot reach are excluded, like the
// Mac runtime fingerprint. ok is false when the library could not connect.
func livePlan(lib string) (digest [32]byte, ok bool) {
	c, err := projectLibrary(lib)
	if err != nil {
		return digest, false
	}
	sel := c.systemSelection(false)
	if c.directSelection().direct {
		sel = c.directSelection()
	} else if sel.server == "" {
		sel = c.proxySelection()
	}
	raw, err := packetProfile(lib, sel)
	if err != nil {
		return digest, false
	}
	return planFingerprint(raw, sel)
}

func planFingerprint(raw string, sel systemSelection) (digest [32]byte, ok bool) {
	var p config.Profile
	if json.Unmarshal([]byte(raw), &p) != nil {
		return digest, false
	}
	for i := range p.Lines {
		p.Lines[i].Name = ""
	}
	for i := range p.RuleSets {
		p.RuleSets[i].Name = ""
	}
	for i := range p.Scenarios {
		p.Scenarios[i].Name = ""
	}
	data, err := json.Marshal(struct {
		Profile             config.Profile
		Scene, Line, Server string
	}{p, sel.scene, sel.line, sel.server})
	if err != nil {
		return digest, false
	}
	defer clear(data)
	return sha256.Sum256(data), true
}

// liveEdits tracks the plan a live session runs and whether saved edits
// differ from it. Reverting an edit clears the notice again.
type liveEdits struct {
	applied          [32]byte
	appliedAutomatic bool
	running          bool
	pending          bool
	reconnect        bool // the user asked to apply: dial once the session ended
}

func (l *liveEdits) start(raw string, sel systemSelection, automatic bool) {
	digest, ok := planFingerprint(raw, sel)
	*l = liveEdits{applied: digest, appliedAutomatic: automatic, running: ok}
}

// observe returns true when the saved library newly differs from the plan.
func (l *liveEdits) observe(lib string) bool {
	if !l.running {
		return false
	}
	was := l.pending
	digest, ok := livePlan(lib)
	automatic := l.appliedAutomatic
	if c, e := projectLibrary(lib); e == nil {
		automatic = c.automatic
	}
	l.pending = !ok || digest != l.applied || automatic != l.appliedAutomatic
	return l.pending && !was
}

func (l *liveEdits) end() { l.running, l.pending = false, false }

// liveQuick keeps the settings shortcut from offering a scene switch that a
// live session would refuse.
func liveQuick(a settingsQuickAction, view trayView) settingsQuickAction {
	if a.op == "select" && !view.canStart() {
		return settingsQuickAction{label: "断开后可切换场景"}
	}
	return a
}
