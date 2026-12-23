//go:build harmony && arm64

package main

import (
	"encoding/json"
	"errors"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/kafeifei/xdial/core/config"
	"github.com/kafeifei/xdial/core/libbox"
)

const (
	directTestID   = "xdial-connectivity-direct"
	outboundTestID = "xdial-connectivity-anyconnect"
)

var (
	chinaFile         = regexp.MustCompile(`(^|[^a-z])(cn|china|chnroutes?\d*)([^a-z]|$)`)
	excludedChinaFile = regexp.MustCompile(`(!|not-?|non-?)(cn|china)`)
)

// Match MobileProfile.isChinaList on the decoded filename, never the host or query.
func chinaList(rule config.RuleSet) bool {
	if rule.Type != config.RuleSetTypeURL || rule.Invert {
		return false
	}
	u, err := url.Parse(rule.URL)
	if err != nil {
		return false
	}
	name := strings.ToLower(path.Base(u.Path))
	return !excludedChinaFile.MatchString(name) && chinaFile.MatchString(name)
}

type templateLines struct{ direct, vpn, ss string }

func availableLines(p *config.Profile) templateLines {
	var lines templateLines
	for _, l := range p.Lines {
		if !l.Enabled || l.ID == "" {
			continue
		}
		switch l.Type {
		case config.LineTypeDirect:
			if lines.direct == "" {
				lines.direct = l.ID
			}
		case config.LineTypeVPN:
			if lines.vpn == "" && strings.TrimSpace(l.VPNServer) != "" && strings.TrimSpace(l.VPNUsername) != "" && l.VPNPassword != "" {
				lines.vpn = l.ID
			}
		case config.LineTypeShadowsocks:
			if lines.ss == "" && l.SSServer != "" && l.SSPort > 0 && l.SSPort <= 65535 && l.SSMethod != "" && l.SSPass != "" {
				lines.ss = l.ID
			}
		}
	}
	if lines.direct == "" && p.FindLine("direct") == nil {
		lines.direct = "direct"
	}
	return lines
}

func (l templateLines) options() map[string]bool {
	vpn := l.direct != "" && l.vpn != ""
	return map[string]bool{"overseas": vpn, "domestic": vpn, "domesticSS": vpn && l.ss != "", "blank": l.direct != ""}
}

func (l templateLines) routes(kind string, rules []config.RuleSet) (string, []config.RuleBinding) {
	fallback, exit := l.direct, l.vpn
	if kind == "domesticSS" {
		exit = l.ss
	}
	var ordinary []config.RuleBinding
	var remote []config.RuleSet
	for _, r := range rules {
		if kind == "blank" || !r.Enabled || r.ID == directTestID || r.ID == outboundTestID {
			continue
		}
		if r.Type == config.RuleSetTypeManual {
			ordinary = append(ordinary, config.RuleBinding{RuleSetID: r.ID, LineID: l.vpn})
		} else if kind != "overseas" && r.Type == config.RuleSetTypeURL {
			remote = append(remote, r)
			if chinaList(r) {
				fallback = exit
			}
		}
	}
	for _, r := range remote {
		target := exit
		if chinaList(r) {
			target = l.direct
		}
		ordinary = append(ordinary, config.RuleBinding{RuleSetID: r.ID, LineID: target})
		if fallback == l.direct {
			break
		}
	}
	// iOS probes the default non-Direct exit, then the first ordinary non-Direct binding.
	bindings := []config.RuleBinding{{RuleSetID: directTestID, LineID: l.direct}}
	probe := fallback
	for _, b := range ordinary {
		if probe == l.direct {
			probe = b.LineID
		}
	}
	if probe != l.direct {
		bindings = append(bindings, config.RuleBinding{RuleSetID: outboundTestID, LineID: probe})
	}
	return fallback, append(bindings, ordinary...)
}

func scenarioTemplate(raw, input string) (string, error) {
	p, err := config.ParseProfile([]byte(raw))
	if err != nil {
		return "", err
	}
	lines := availableLines(p)
	if input == "" {
		data, _ := json.Marshal(lines.options())
		return string(data), nil
	}
	var cmd struct{ Kind, Name string }
	if json.Unmarshal([]byte(input), &cmd) != nil || !lines.options()[cmd.Kind] {
		return "", errors.New("unavailable template")
	}
	fallback, bindings := lines.routes(cmd.Kind, p.RuleSets)
	edit, _ := json.Marshal(map[string]string{"action": "create", "name": cmd.Name, "line_id": fallback})
	next, err := libbox.EditScenario(raw, string(edit))
	if err != nil {
		return "", err
	}
	// Preserve unknown fields and existing rules. Only the new scene gets bindings.
	var root map[string]json.RawMessage
	var scenes []map[string]json.RawMessage
	var rules []json.RawMessage
	if json.Unmarshal([]byte(next), &root) != nil || json.Unmarshal(root["scenarios"], &scenes) != nil || len(scenes) != len(p.Scenarios)+1 ||
		(root["rule_sets"] != nil && json.Unmarshal(root["rule_sets"], &rules) != nil) {
		return "", errors.New("invalid template document")
	}
	for _, r := range []config.RuleSet{
		{ID: directTestID, Name: "连接验收 · Direct", Type: config.RuleSetTypeManual, Enabled: true, CIDRs: []string{"1.0.0.1/32"}},
		{ID: outboundTestID, Name: "连接验收 · 非 Direct 出口", Type: config.RuleSetTypeManual, Enabled: true, CIDRs: []string{"1.1.1.1/32"}},
	} {
		if p.FindRuleSet(r.ID) == nil {
			item, _ := json.Marshal(r)
			rules = append(rules, item)
		}
	}
	scenes[len(scenes)-1]["bindings"], _ = json.Marshal(bindings)
	root["scenarios"], _ = json.Marshal(scenes)
	root["rule_sets"], _ = json.Marshal(rules)
	data, err := json.Marshal(root)
	return string(data), err
}
