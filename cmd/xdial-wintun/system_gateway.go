package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"slices"
)

// Pin the visible selection at F1 entry. The worker receives neither the
// library nor any account fields. A changed selection must be reviewed again.
type systemSelection struct {
	revision            [32]byte
	scene, line, server string
	temporary           bool
	direct              bool
}

func (c catalog) systemSelection(sample bool) systemSelection {
	server := c.accountServer(sample)
	if server == "" {
		return systemSelection{}
	}
	return systemSelection{revision: c.revision, scene: c.active, line: c.selected().id, server: server}
}

// directSelection is the reviewed connection of an all-direct scenario. It
// keeps the same library snapshot as a VPN selection, but carries no account
// or gateway. Manual and automatic home sessions may request it.
func (c catalog) directSelection() systemSelection {
	sc := c.scene(c.active)
	if sc.id == "" || sc.routed || sc.vpnID != "" {
		return systemSelection{}
	}
	return systemSelection{revision: c.revision, scene: sc.id, direct: true}
}

func (sel systemSelection) review(c catalog, sample bool) (string, error) {
	if sel.temporary {
		line := c.line(sel.line)
		if sample || sel.revision != c.revision || sel.scene != c.active || sel.line == "" || sel.line == c.selected().id || !line.usable() || !validVPNServer(line.server) || sel.server != line.server {
			return "", errChanged
		}
		label, _ := c.cardLine(sel.line)
		return fmt.Sprintf("仅本次使用　%s\n网关　%s\n\n不会修改已保存的场景，也不应用场景规则。请在授权后的窗口核对网关并输入用户名和密码。", label, sel.server), nil
	}
	if sel != c.systemSelection(sample) {
		return "", errChanged
	}
	if sel.server == "" {
		return "请在授权后的窗口输入可信服务器、用户名和密码。", nil
	}
	card := c.sceneCard(sel.scene)
	line, _ := c.cardLine(sel.line)
	return fmt.Sprintf("当前场景　%s\nVPN 线路　%s\n网关　%s\n\n仅沿用此网关，不应用场景规则。请在授权后的窗口核对网关并输入用户名和密码。", card.scene, line, sel.server), nil
}

func (sel systemSelection) scopeReview(c catalog, count int) string {
	card := c.sceneCard(sel.scene)
	line, _ := c.cardLine(sel.line)
	title := "当前场景"
	if sel.scene != c.active {
		title = "仅本次按所选场景连接（不切换当前场景）"
	}
	return fmt.Sprintf("%s　%s\nVPN 线路　%s\n网关　%s\n\n场景选中 %d 个私网段，只接入网关允许的部分。直连和范围外流量沿用系统网络，不会被阻断。没有匹配的 VPN DNS 时停止。请在授权后输入账号密码。", title, card.scene, line, sel.server, count)
}

// Freeze only the reviewed ordinals for the unelevated status window and
// tray. A positive count describes scene candidates before gateway filtering.
func (sel systemSelection) sessionLabel(c catalog, candidates int) string {
	if sel == (systemSelection{}) && candidates == 0 {
		return "手动输入网关 · 网关范围"
	}
	line := slices.IndexFunc(c.lines, func(l lineRow) bool { return l.id == sel.line }) + 1
	if line == 0 || sel.line == "" || sel.revision != c.revision || candidates < 0 {
		return ""
	}
	if candidates > 0 {
		scene := slices.IndexFunc(c.scenes, func(s sceneRow) bool { return s.id == sel.scene }) + 1
		if scene == 0 || sel.scene == "" || sel.temporary {
			return ""
		}
		if sel.scene != c.active {
			return fmt.Sprintf("仅本次 · F2 #%d · F3 #%d · 候选 %d 段", scene, line, candidates)
		}
		return fmt.Sprintf("F2 #%d · F3 #%d · 候选 %d 个私网段", scene, line, candidates)
	}
	if sel.temporary {
		return fmt.Sprintf("F3 #%d · 仅本次 · 网关范围", line)
	}
	return fmt.Sprintf("F3 #%d · 仅沿用场景网关", line)
}

// Gateway plus at most 512 newline-delimited IPv4 prefixes and NUL.
type gatewayRecord [326 + maxScenePrefixes*19]byte

func encodeGateway(server string) (gatewayRecord, error) {
	var b gatewayRecord
	slot, payload, e := unpackDial(server)
	if e != nil {
		return b, e
	}
	if _, _, _, err := dialGateway(slot, payload); len(server) >= len(b) || err != nil {
		return b, errChanged
	}
	copy(b[:], server)
	return b, nil
}
func (b gatewayRecord) decode() (string, error) {
	n := bytes.IndexByte(b[:], 0)
	if n <= 0 {
		return "", errChanged
	}
	server := string(b[:n])
	clean, err := encodeGateway(server)
	if err != nil || b != clean {
		return "", errChanged
	}
	return server, nil
}

func systemSignalID(id, server string) string {
	if server == "" {
		return "system-" + id
	}
	return fmt.Sprintf("system-line-%x", sha256.Sum256([]byte(id+"\x00"+server)))
}
