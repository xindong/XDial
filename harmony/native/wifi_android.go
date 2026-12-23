//go:build harmony && arm64

package main

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/kafeifei/xdial/core/config"
	"github.com/kafeifei/xdial/core/libbox"
)

var errWifiEdit = errors.New("invalid Wi-Fi association")

func directExit(p *config.Profile, id string) bool {
	l := p.FindLine(id)
	if l == nil {
		return id == "direct"
	}
	return l.Enabled && l.Type == config.LineTypeDirect
}

// The Home shortcut has no general edit capability. It can only append one
// unowned SSID, optionally creating a new Direct scenario in the same write.
func linkWifi(raw, input string) (string, error) {
	var cmd struct{ ID, Name, SSID, Line string }
	if json.Unmarshal([]byte(input), &cmd) != nil || cmd.SSID == "" || strings.TrimSpace(cmd.SSID) != cmd.SSID ||
		strings.ContainsAny(cmd.SSID, "\x00\r\n") {
		return "", errWifiEdit
	}
	p, err := config.ParseProfile([]byte(raw))
	if err != nil {
		return "", errWifiEdit
	}
	cmd.Name = strings.TrimSpace(cmd.Name)
	for _, s := range p.Scenarios {
		for _, name := range s.MatchSSIDs {
			if strings.TrimSpace(name) == cmd.SSID {
				return "", errWifiEdit
			}
		}
		if cmd.ID == "" && strings.TrimSpace(s.Name) == cmd.Name {
			return "", errWifiEdit
		}
	}
	if cmd.ID == "" {
		if cmd.Name == "" || !directExit(p, cmd.Line) {
			return "", errWifiEdit
		}
		edit, _ := json.Marshal(map[string]string{"action": "create", "name": cmd.Name, "line_id": cmd.Line})
		raw, err = libbox.EditScenario(raw, string(edit))
		if err != nil {
			return "", err
		}
		created, err := config.ParseProfile([]byte(raw))
		if err != nil || len(created.Scenarios) != len(p.Scenarios)+1 {
			return "", errWifiEdit
		}
		cmd.ID = created.Scenarios[len(p.Scenarios)].ID
	}
	conditions, err := libbox.ScenarioConditions(raw, cmd.ID)
	var old struct{ SSIDs, Countries []string }
	if err != nil || json.Unmarshal([]byte(conditions), &old) != nil {
		return "", errWifiEdit
	}
	return libbox.UpdateScenarioConditions(raw, cmd.ID, strings.Join(append(old.SSIDs, cmd.SSID), "\n"), strings.Join(old.Countries, ","))
}

// Keep all committed routes, accounts and the current selection. Import only
// the identities of appended Direct scenes from the extension's local store.
// Wi-Fi observations stay with the UI. The new catalog is staged until commit.
func withWifiScenes(active, saved string) (string, error) {
	old, err := config.ParseProfile([]byte(active))
	if err != nil {
		return "", errWifiEdit
	}
	next, err := config.ParseProfile([]byte(saved))
	if err != nil || len(next.Scenarios) < len(old.Scenarios) || len(next.Scenarios) > 256 {
		return "", errWifiEdit
	}
	for i, s := range old.Scenarios {
		if next.Scenarios[i].ID != s.ID {
			return "", errWifiEdit
		}
	}
	if len(next.Scenarios) == len(old.Scenarios) {
		return active, nil
	}
	var root map[string]json.RawMessage
	var scenes []json.RawMessage
	if json.Unmarshal([]byte(active), &root) != nil || json.Unmarshal(root["scenarios"], &scenes) != nil || len(scenes) != len(old.Scenarios) {
		return "", errWifiEdit
	}
	ids := make([]string, 0, len(next.Scenarios))
	for i, s := range next.Scenarios {
		if s.ID == "" || slices.Contains(ids, s.ID) {
			return "", errWifiEdit
		}
		ids = append(ids, s.ID)
		if i < len(old.Scenarios) {
			continue
		}
		if !directExit(old, s.DefaultLineID) || s.DefaultSubscriptionID != "" || len(s.Bindings) != 0 || len(s.MatchOrder) != 0 || len(s.MatchSSIDs) == 0 {
			return "", errWifiEdit
		}
		row, _ := json.Marshal(config.Scenario{ID: s.ID, Name: s.Name, DefaultLineID: s.DefaultLineID, Bindings: []config.RuleBinding{}})
		scenes = append(scenes, row)
	}
	root["scenarios"], _ = json.Marshal(scenes)
	data, err := json.Marshal(root)
	return string(data), err
}
