package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/kafeifei/xdial/core/config"
)

const (
	packetMarker = "+scene:"
	directMarker = "+direct:"
)

// errPacketScene names what the packet engine still cannot route. The legacy
// single-target mode keeps errSceneUnsupported.
var errPacketScene = errors.New("当前场景用到了 Windows 版暂不支持的线路或规则（跳过证书验证的线路或应用规则）。请在设置里调整场景后再连接。")

// errPacketTailscale names the Tailscale gap precisely. The engine already
// links the sing-box endpoint, but Windows has no setup session for the
// browser login, the shared generator accepts only a slash-rooted state
// directory and every Windows session still rides an AnyConnect login.
var errPacketTailscale = errors.New("当前场景使用了 Tailscale 线路。Windows 版暂不支持 Tailscale 登录和接入，使用它的场景无法连接。请在设置里把场景的默认线路和规则映射改用其他线路后再连接。")

var errPacketRules = func() error {
	if employeeProfile == "" {
		return errors.New("当前场景或规则集无法加载，请检查场景规则和网络。")
	}
	return errors.New("当前场景或随包规则无法加载，请检查场景和员工版安装包。")
}()

func packetRequest(sel systemSelection) string {
	return fmt.Sprintf("%s%x:%s", packetMarker, sel.revision, sel.server)
}
func directRequest(sel systemSelection) string {
	return fmt.Sprintf("%s%x", directMarker, sel.revision)
}

// isPacketPayload is the single admission check shared by the desktop worker
// and the reviewed profile path. Direct-only scenes use their own marker even
// though they still run through the sing-box packet engine.
func isPacketPayload(payload string) bool {
	return strings.HasPrefix(payload, packetMarker) ||
		strings.HasPrefix(payload, proxyMarker) ||
		strings.HasPrefix(payload, directMarker)
}
func directSlot(edition, scene string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(edition+"\x00direct\x00"+scene)))
}
func packetServer(slot, body string) (string, error) {
	body, _, err := splitPacketShare(body)
	if err != nil {
		return "", errChanged
	}
	digest, host, ok := strings.Cut(strings.TrimPrefix(body, packetMarker), ":")
	if !ok || !validSlot(slot) || !validSlot(digest) || !validVPNServer(host) {
		return "", errChanged
	}
	return host, nil
}
func directPayload(slot, body string, c catalog) error {
	sel := c.directSelection()
	if sel.scene == "" || slot != directSlot(editionName(), sel.scene) || body != directRequest(sel) {
		return errChanged
	}
	return nil
}

// Keep network inputs and rule contents out of the gateway mapping. The worker
// reopens the exact reviewed library, restricting it to direct, proxies and
// at most the one reviewed VPN. A selection without a line is a proxy-only
// scene: it must have no AnyConnect line at all.
func packetProfile(lib string, sel systemSelection) (string, error) {
	c, e := projectLibrary(lib)
	if e != nil {
		return "", errChanged
	}
	direct := sel.direct
	proxy := sel.line == "" && !direct
	if direct && (sel != c.directSelection() || sel.server != "") ||
		proxy && (sel.scene == "" || sel.server != "" || sel != c.proxySelection()) ||
		!direct && !proxy && (sel != c.systemSelection(false) || sel.server == "") {
		return "", errChanged
	}
	raw, e := config.ProfileLibraryRuntime(lib)
	if e != nil {
		return "", errLibrary
	}
	p, e := config.ParseRuntimeProfile([]byte(raw))
	if e != nil {
		return "", errLibrary
	}
	sc := p.ActiveScenario()
	if sc == nil || sc.ID != sel.scene || sc.DefaultSubscriptionID != "" || len(p.Subscriptions) != 0 {
		return "", errPacketScene
	}
	// lines collects every Line the scene can reach, including the members of
	// line groups. Groups never contain AnyConnect or Tailscale; the shared
	// compiler rejects that, so the only VPN remains the reviewed one.
	lines := map[string]bool{}
	if !proxy && !direct {
		lines[sel.line] = true
	}
	tailscale := false
	refused := func() error {
		if tailscale {
			return errPacketTailscale
		}
		return errPacketScene
	}
	var allowed func(id string, depth int) bool
	allowed = func(id string, depth int) bool {
		if id == "direct" || (!proxy && id == sel.line) {
			lines[id] = true
			return true
		}
		l := p.FindLine(id)
		if l == nil || !l.Enabled || depth > 32 {
			return false
		}
		if l.IsGroup() {
			if lines[id] {
				return true
			}
			lines[id] = true
			for _, m := range l.GroupMembers {
				if !allowed(m, depth+1) {
					return false
				}
			}
			return len(l.GroupMembers) > 0
		}
		lines[id] = true
		if l.Type == config.LineTypeTailscale {
			tailscale = true
			return false
		}
		return editableEndpoint(l.Type) && !l.AllowInsecure && config.LineHasUsableOutbound(l)
	}
	if !allowed(sc.DefaultLineID, 0) {
		return "", refused()
	}
	rules := map[string]bool{}
	for _, b := range sc.Bindings {
		if !allowed(b.LineID, 0) || b.SubscriptionID != "" {
			return "", refused()
		}
		rules[b.RuleSetID] = true
	}
	// Check and compile only what this scene can route to. An unrelated
	// group, proxy or rule set elsewhere in the library must neither block
	// the connection nor enter the packet engine.
	scoped := config.Profile{ID: p.ID, ActiveScenarioID: sc.ID, Scenarios: []config.Scenario{*sc}, Lines: []config.Line{}, RuleSets: []config.RuleSet{}}
	proxies := 0
	for _, l := range p.Lines {
		if !lines[l.ID] {
			continue
		}
		if l.Type == config.LineTypeVPN && (proxy || l.ID != sel.line) {
			return "", errPacketScene
		}
		if l.Type != config.LineTypeVPN && l.Type != config.LineTypeDirect && !l.IsGroup() && !editableEndpoint(l.Type) {
			return "", errPacketScene
		}
		if editableEndpoint(l.Type) {
			proxies++
		}
		scoped.Lines = append(scoped.Lines, l)
	}
	// A scene whose lines all end in direct needs no tunnel and no capture.
	if proxy && proxies == 0 {
		return "", errProxyNone
	}
	for _, r := range p.RuleSets {
		if !rules[r.ID] {
			continue
		}
		// Native, combined and grouped rules compile in the shared engine.
		// Only application rules need a process identity Wintun cannot give.
		if !packetRule(&r) {
			return "", errPacketScene
		}
		scoped.RuleSets = append(scoped.RuleSets, r)
	}
	out, e := json.Marshal(scoped)
	if e != nil {
		return "", errLibrary
	}
	if _, e = config.ParseRuntimeProfile(out); e != nil {
		return "", errPacketScene
	}
	return string(out), nil
}

// packetRule rejects application matching at any depth. The Windows worker
// fetches missing URL rule sets directly; a fetch Line would otherwise pull
// an unrelated outbound into the engine.
func packetRule(r *config.RuleSet) bool {
	if r.Type == config.RuleSetTypeApplication || len(r.Applications) != 0 || len(r.Processes) != 0 {
		return false
	}
	r.FetchLineID = ""
	r.Conditions = slices.Clone(r.Conditions)
	for i := range r.Conditions {
		if !packetRule(&r.Conditions[i]) {
			return false
		}
	}
	return true
}

func validatePacket(raw string) error {
	dir, e := os.MkdirTemp("", "xdial-rules-")
	if e != nil {
		return errPacketRules
	}
	defer os.RemoveAll(dir)
	_, e = compilePacket(raw, dir, "XDial-Check", []string{"192.0.2.53"}, 1400, employeeRules)
	if e != nil {
		return errPacketRules
	}
	return nil
}

// reviewedPacket also accepts the optional local SOCKS5 port the tray
// reviewed with the request; the worker reads it with splitPacketShare.
func reviewedPacket(lib, slot, payload string) (string, error) {
	c, err := projectLibrary(lib)
	if err != nil {
		return "", errChanged
	}
	base, _, err := splitPacketShare(payload)
	if err != nil {
		return "", errChanged
	}
	if strings.HasPrefix(base, proxyMarker) {
		sel := c.proxySelection()
		if sel.scene == "" || slot != proxySlot(sel) || base != proxyRequest(sel) {
			return "", errChanged
		}
		return packetProfile(lib, sel)
	}
	if strings.HasPrefix(base, directMarker) {
		c, e := projectLibrary(lib)
		if e != nil || directPayload(slot, base, c) != nil {
			return "", errChanged
		}
		return packetProfile(lib, c.directSelection())
	}
	sel := c.systemSelection(false)
	if slot != accountSlot(editionName(), sel) || base != packetRequest(sel) {
		return "", errChanged
	}
	return packetProfile(lib, sel)
}
