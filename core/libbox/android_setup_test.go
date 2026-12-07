//go:build !windows

package libbox

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestAndroidSetupHasProtectedCompilerDNSAndNoIngress(t *testing.T) {
	profile := `{"lines":[{"id":"tail","type":"tailscale","enabled":true}],"scenarios":[{"id":"s","default_line_id":"tail"}],"active_scenario_id":"s"}`
	raw, err := GenerateAndroidTailscaleSetupConfig(profile, "tail", `["192.0.2.53"]`, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	json.Unmarshal([]byte(raw), &doc)
	if len(doc["inbounds"].([]any)) != 0 {
		t.Fatal("setup captures traffic")
	}
	dns, _ := json.Marshal(doc["dns"])
	if strings.Contains(string(dns), `"local"`) || !strings.Contains(string(dns), "192.0.2.53") {
		t.Fatal("setup bypasses captured DNS")
	}
	route := doc["route"].(map[string]any)
	if route["auto_detect_interface"] != true || route["final"] != "direct" || route["default_domain_resolver"] != "xdial-public-dns" {
		t.Fatal("setup lost protected compiler route", route)
	}
	endpoint := doc["endpoints"].([]any)[0].(map[string]any)
	if endpoint["exit_node"] != nil || endpoint["accept_routes"] != false || endpoint["system_interface"] != false {
		t.Fatal("setup enables forwarding")
	}
	if _, err := GenerateAndroidTailscaleSetupConfig(profile, "tail", `[]`, t.TempDir()); err == nil {
		t.Fatal("missing DNS accepted")
	}
	apple, err := GenerateTailscaleSetupConfig(profile, "tail", t.TempDir())
	if err != nil || !strings.Contains(apple, `"type":"local"`) {
		t.Fatal("Apple setup changed")
	}
}

func TestAndroidSetupSelectedLineIdentityAndExit(t *testing.T) {
	profile := `{"lines":[{"id":"one","type":"tailscale","enabled":true,"identity_profile_id":"first"},{"id":"two","type":"tailscale","identity_profile_id":"second","identity_hostname":"device-two"}],"scenarios":[{"id":"s","default_line_id":"one"}],"active_scenario_id":"s"}`
	base := t.TempDir()
	raw, err := GenerateAndroidTailscaleSetupConfig(profile, "two", `["192.0.2.53"]`, base)
	if err != nil {
		t.Fatal(err)
	}
	var setup struct{ Endpoints []map[string]any }
	if err := json.Unmarshal([]byte(raw), &setup); err != nil || len(setup.Endpoints) != 1 {
		t.Fatal("invalid setup", err)
	}
	ep := setup.Endpoints[0]
	if ep["tag"] != "tailscale-two" || ep["hostname"] != "device-two" || ep["state_directory"] != filepath.Join(base, "profiles", "second", "tailscale") {
		t.Fatal("wrong identity", ep)
	}
	status := `{"backend_state":"Running","exit_nodes":[{"id":"node","online":true,"ip":"100.64.0.8"}]}`
	updated, err := SetTailscaleLineExit(profile, "two", status, "node")
	if err != nil {
		t.Fatal(err)
	}
	var before, after map[string]any
	json.Unmarshal([]byte(profile), &before)
	json.Unmarshal([]byte(updated), &after)
	before["lines"].([]any)[1].(map[string]any)["tailscale_exit_node"] = "100.64.0.8"
	if !reflect.DeepEqual(before, after) {
		t.Fatal("exit selection changed unrelated configuration")
	}
	if _, err := SetTailscaleLineExit(profile, "two", strings.Replace(status, "true", "false", 1), "node"); err == nil {
		t.Fatal("offline exit accepted")
	}
}
