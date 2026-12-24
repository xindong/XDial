package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/kafeifei/xdial/core/config"
	"github.com/kafeifei/xdial/core/mobile"
	"github.com/kafeifei/xdial/core/recovery"
)

// An explicit saved table, even an empty one, overrides the bundled defaults.
// This also lets older libraries inherit region mappings without rewriting them.
const regionKey = "wintun_region_scenarios"

type autoPolicy struct {
	scenes  []config.Scenario
	regions map[string]string
}
type autoPick struct {
	ID     string `json:"scenario_id"`
	Reason string `json:"reason"`
}

func (c catalog) policy(lib string) (autoPolicy, error) {
	if err := c.checkSnapshot(lib); err != nil {
		return autoPolicy{}, err
	}
	var src struct {
		Scenarios       []config.Scenario
		RuntimeMetadata editObject
	}
	if json.Unmarshal([]byte(lib), &src) != nil {
		return autoPolicy{}, editInvalid
	}
	regions, err := regionTable(src.RuntimeMetadata)
	if err != nil {
		return autoPolicy{}, err
	}
	// Retain only activation inputs, never the matching resources or account.
	p := autoPolicy{regions: regions}
	for _, s := range src.Scenarios {
		p.scenes = append(p.scenes, config.Scenario{ID: s.ID, MatchSSIDs: s.MatchSSIDs})
	}
	return p, nil
}
func (p autoPolicy) pick(ssid, country string) (autoPick, error) {
	data, err := mobile.PickScenario(string(editJSON(p.scenes)), string(editJSON(p.regions)), ssid, strings.TrimSpace(country))
	var result autoPick
	if err != nil || json.Unmarshal([]byte(data), &result) != nil {
		return autoPick{}, editInvalid
	}
	return result, nil
}
func regionTable(metadata editObject) (map[string]string, error) {
	regions := map[string]string{}
	if metadata[regionKey] == nil {
		for code, id := range employeeRegions {
			regions[code] = id
		}
	}
	if raw := metadata[regionKey]; raw != nil && (json.Unmarshal(raw, &regions) != nil || regions == nil) {
		return nil, editInvalid
	}
	return regions, nil
}
func metadataFor(root editObject) (editObject, error) {
	var meta editObject
	if raw := root["runtimeMetadata"]; raw != nil && json.Unmarshal(raw, &meta) != nil {
		return nil, editInvalid
	}
	if meta == nil {
		meta = editObject{}
	}
	return meta, nil
}
func dropRegionOwner(regions map[string]string, id string) {
	for code, owner := range regions {
		if owner == id {
			delete(regions, code)
		}
	}
}
func removeRegions(root editObject, id string) error {
	meta, err := metadataFor(root)
	if err != nil {
		return err
	}
	if meta[regionKey] == nil && len(employeeRegions) == 0 {
		return nil
	}
	regions, err := regionTable(meta)
	if err != nil {
		return err
	}
	dropRegionOwner(regions, id)
	meta[regionKey] = editJSON(regions)
	root["runtimeMetadata"] = editJSON(meta)
	return nil
}
func validRegion(s string) bool {
	return len(s) == 2 && s[0] >= 'A' && s[0] <= 'Z' && s[1] >= 'A' && s[1] <= 'Z'
}
func editActivation(root editObject, p *config.Profile, src editSources, e catalogEdit) (string, error) {
	i := slices.IndexFunc(p.Scenarios, func(s config.Scenario) bool { return s.ID == e.id })
	if i < 0 || src.remote(src.ScenarioSources[e.id]) {
		return "", errors.New("仅可编辑本地场景的匹配条件")
	}
	taken := map[string]int{}
	for n, s := range p.Scenarios {
		if s.ID != e.id {
			for _, name := range s.MatchSSIDs {
				key := strings.TrimSpace(name)
				if taken[key] == 0 {
					taken[key] = n + 1
				}
			}
		}
	}
	var names []string
	for lineNo, line := range strings.Split(e.ssids, "\n") {
		name := strings.TrimSpace(line)
		if name == "" {
			continue
		}
		if !utf8.ValidString(name) || len(name) > 32 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
			return "", fmt.Errorf("Wi-Fi 第 %d 行名称无效或超过 32 字节", lineNo+1)
		}
		if owner := taken[name]; owner != 0 {
			if owner == i+1 {
				return "", fmt.Errorf("Wi-Fi 第 %d 行与本场景前面的名称重复", lineNo+1)
			}
			return "", fmt.Errorf("Wi-Fi 第 %d 行已关联场景 %d，请先在 F9 解除原关联", lineNo+1, owner)
		}
		taken[name] = i + 1
		names = append(names, name)
	}
	meta, err := metadataFor(root)
	if err != nil {
		return "", err
	}
	regions, err := regionTable(meta)
	if err != nil {
		return "", err
	}
	dropRegionOwner(regions, e.id)
	for pos, code := range strings.FieldsFunc(strings.ToUpper(e.regions), func(r rune) bool { return r == ',' || r == '，' || unicode.IsSpace(r) }) {
		if code != "*" && !validRegion(code) {
			return "", errors.New("地区请填写两位字母或 *")
		}
		if owner, exists := regions[code]; exists {
			if owner == e.id {
				return "", fmt.Errorf("地区第 %d 项与本场景前面的地区重复", pos+1)
			}
			n := slices.IndexFunc(p.Scenarios, func(sc config.Scenario) bool { return sc.ID == owner })
			if n < 0 {
				return "", fmt.Errorf("地区第 %d 项已关联不存在的场景", pos+1)
			}
			return "", fmt.Errorf("地区第 %d 项已关联场景 %d", pos+1, n+1)
		}
		regions[code] = e.id
	}
	var scenes []editObject
	if json.Unmarshal(root["scenarios"], &scenes) != nil || i >= len(scenes) {
		return "", editInvalid
	}
	if len(names) > 0 {
		scenes[i]["match_ssids"] = editJSON(names)
	} else {
		delete(scenes[i], "match_ssids")
	}
	root["scenarios"] = editJSON(scenes)
	if len(regions) > 0 || meta[regionKey] != nil || len(employeeRegions) > 0 {
		meta[regionKey] = editJSON(regions)
		root["runtimeMetadata"] = editJSON(meta)
	}
	return checkedResources(root)
}

// After verified cleanup, persist the new scene before requesting a dial.
// Only pollRecovery may take the next attempt: there is no worker yet.
func resumeAutoScene(id string, apply func(catalogEdit) error, ctl *recovery.ConnectionController) error {
	if id == "" {
		return errChanged
	}
	if err := apply(catalogEdit{op: "automatic", id: id, enabled: true}); err != nil {
		return err
	}
	ctl.RequestConnection(true)
	return nil
}

// Changing intent is separate from selecting a match. A late observation
// cannot turn automatic selection back on after a manual choice.
func automaticSelection(lib string, root, draft editObject, p *config.Profile, src editSources, e catalogEdit) (string, error) {
	id := p.ActiveScenarioID
	if e.id != "" {
		if !src.RuntimeMetadata.Automatic || !e.enabled {
			return "", errChanged
		}
		id = e.id
	}
	if id == "" || !slices.ContainsFunc(p.Scenarios, func(s config.Scenario) bool { return s.ID == id }) {
		return "", errors.New("请先选择有效场景")
	}
	draft["active_scenario_id"] = editJSON(id)
	draft["mobile_automatic"] = editJSON(e.enabled)
	if _, err := config.ApplyProfileLibrarySelection(lib, string(editJSON(draft))); err != nil {
		return "", editInvalid
	}
	meta, err := metadataFor(root)
	if err != nil {
		return "", err
	}
	meta["mobile_automatic"] = editJSON(e.enabled)
	if e.id == "" {
		meta["wintun_auto_consent"] = editJSON(e.enabled && e.autoConsent)
	}
	root["runtimeMetadata"] = editJSON(meta)
	root["activeScenarioID"] = editJSON(id)
	return checkedResources(root)
}
