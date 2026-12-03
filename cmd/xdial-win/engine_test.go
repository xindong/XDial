//go:build windows

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/kafeifei/xdial/core/config"
)

func TestEndToEndMixedProxyAndScenarioSwitch(t *testing.T) {
	// Target local HTTP server that requests should reach through XDial's sing-box core.
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-XDial-Test", "ok")
		_, _ = fmt.Fprintf(w, "hello:%s", r.URL.Path)
	}))
	defer target.Close()

	ctrl, err := NewAppController(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("NewAppController: %v", err)
	}
	defer ctrl.Shutdown()

	// Pick an ephemeral user-facing proxy port.
	port, err := reserveLoopbackPort()
	if err != nil {
		t.Fatalf("reserveLoopbackPort: %v", err)
	}
	if err := ctrl.UpdateSettings(port, false); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}

	// Import a two-scenario XDial profile to test both Connect and live SwitchScenario.
	twoScenarioProfile := `{
	  "profile_id": "win-e2e",
	  "lines": [
	    {"id": "direct", "name": "Direct", "type": "direct", "enabled": true}
	  ],
	  "rule_sets": [
	    {"id": "lan", "name": "LAN", "type": "manual", "enabled": true, "cidrs": ["127.0.0.0/8"]}
	  ],
	  "scenarios": [
	    {"id": "sc-a", "name": "Scenario A", "bindings": [{"rule_set_id": "lan", "line_id": "direct"}], "default_line_id": "direct"},
	    {"id": "sc-b", "name": "Scenario B", "bindings": [], "default_line_id": "direct"}
	  ],
	  "active_scenario_id": "sc-a"
	}`
	if err := ctrl.ImportProfileJSON([]byte(twoScenarioProfile), "e2e-test"); err != nil {
		t.Fatalf("ImportProfileJSON: %v", err)
	}

	if err := ctrl.Connect(); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	st := ctrl.Status()
	if st.State != StateConnected {
		t.Fatalf("expected connected state, got %s", st.State)
	}
	if st.ProxyAddr == "" {
		t.Fatalf("expected non-empty proxy address")
	}

	// 1) Test plain HTTP proxy through MixedProxyServer -> sing-box -> target
	proxyURL, _ := url.Parse("http://" + st.ProxyAddr)
	httpClient := &http.Client{
		Timeout:   10 * time.Second,
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
	}
	resp, err := httpClient.Get(target.URL + "/via-http")
	if err != nil {
		t.Fatalf("HTTP proxy request failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "hello:/via-http" {
		t.Fatalf("unexpected HTTP proxy response: status=%d body=%q", resp.StatusCode, string(body))
	}

	// 2) Test SOCKS5 TCP CONNECT through the exact same MixedProxyServer port
	targetURL, _ := url.Parse(target.URL)
	conn, err := dialUpstreamSOCKS5(upstreamSOCKS{addr: st.ProxyAddr}, targetURL.Host)
	if err != nil {
		t.Fatalf("SOCKS5 dial failed: %v", err)
	}
	_, _ = fmt.Fprintf(conn, "GET /via-socks5 HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", targetURL.Host)
	rawResp, err := io.ReadAll(conn)
	conn.Close()
	if err != nil {
		t.Fatalf("SOCKS5 read failed: %v", err)
	}
	if !bytes.Contains(rawResp, []byte("hello:/via-socks5")) {
		t.Fatalf("unexpected SOCKS5 response: %q", string(rawResp))
	}

	// 3) Test live Scenario switch without dropping the proxy port
	if err := ctrl.SwitchScenario("sc-b"); err != nil {
		t.Fatalf("SwitchScenario: %v", err)
	}
	st2 := ctrl.Status()
	if st2.State != StateConnected || st2.ActiveScenario != "sc-b" {
		t.Fatalf("unexpected status after switch: state=%s scenario=%s", st2.State, st2.ActiveScenario)
	}
	resp2, err := httpClient.Get(target.URL + "/after-switch")
	if err != nil {
		t.Fatalf("HTTP proxy request after switch failed: %v", err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if resp2.StatusCode != 200 || string(body2) != "hello:/after-switch" {
		t.Fatalf("unexpected response after switch: status=%d body=%q", resp2.StatusCode, string(body2))
	}

	// 4) Check traffic counters increased
	st3 := ctrl.Status()
	if st3.BytesUp == 0 || st3.BytesDown == 0 {
		t.Fatalf("expected non-zero traffic counters, got up=%d down=%d", st3.BytesUp, st3.BytesDown)
	}

	// 5) Disconnect cleanly releases port
	if err := ctrl.Disconnect(); err != nil {
		t.Fatalf("Disconnect: %v", err)
	}
	if c, err := net.DialTimeout("tcp", st.ProxyAddr, 300*time.Millisecond); err == nil {
		c.Close()
		t.Fatalf("expected proxy port %s to be closed after disconnect", st.ProxyAddr)
	}
}

func TestAdaptConfigForWindowsLocalProxy(t *testing.T) {
	in := `{"dns":{"servers":[{"type":"local","tag":"native","xdial_use_system_resolver":true},{"type":"udp","tag":"sys","server":"1.1.1.1"}]},"route":{"default_interface":"Ethernet","final":"direct"}}`
	out, err := adaptConfigForWindowsLocalProxy(in)
	if err != nil {
		t.Fatalf("adaptConfigForWindowsLocalProxy: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	servers := parsed["dns"].(map[string]any)["servers"].([]any)
	if _, exists := servers[0].(map[string]any)["xdial_use_system_resolver"]; exists {
		t.Fatalf("expected xdial_use_system_resolver to be removed")
	}
	route := parsed["route"].(map[string]any)
	if _, exists := route["default_interface"]; exists {
		t.Fatalf("expected route.default_interface to be removed")
	}
}

func TestCompanyVPNManagementAndDPAPIProtection(t *testing.T) {
	dir := t.TempDir()
	ctrl, err := NewAppController(dir, nil)
	if err != nil {
		t.Fatalf("NewAppController: %v", err)
	}
	defer ctrl.Shutdown()

	// Save a company VPN with split domains & CIDRs
	err = ctrl.SaveVPNLine(SaveVPNRequest{
		Name:                 "公司 VPN",
		Server:               "vpn.corp.example",
		Username:             "alice",
		Password:             "super-secret-pass",
		SplitDomains:         []string{"corp.example\n*.internal.example"},
		SplitCIDRs:           []string{"10.0.0.0/8, 172.16.0.0/12"},
		CreateSplitScenario:  true,
		CreateGlobalScenario: true,
	})
	if err != nil {
		t.Fatalf("SaveVPNLine: %v", err)
	}

	// Verify neither username nor password (nor DPAPI ciphertext) is written to profile.json
	rawDisk, err := os.ReadFile(filepath.Join(dir, "profile.json"))
	if err != nil {
		t.Fatalf("read profile.json: %v", err)
	}
	if strings.Contains(string(rawDisk), "super-secret-pass") || strings.Contains(string(rawDisk), `"alice"`) || strings.Contains(string(rawDisk), dpapiPrefix) {
		t.Fatalf("VPN credentials must never be persisted to profile.json: %s", string(rawDisk))
	}

	// Verify status exposes VPNLineView with empty credentials when disconnected
	st := ctrl.Status()
	if len(st.VPNLines) != 1 {
		t.Fatalf("expected 1 VPN line, got %d", len(st.VPNLines))
	}
	v := st.VPNLines[0]
	if v.Server != "https://vpn.corp.example" || v.Username != "" || v.HasPassword {
		t.Fatalf("expected credentials not cached when disconnected, got: %+v", v)
	}
	if v.SplitScenarioID == "" || v.GlobalScenarioID == "" {
		t.Fatalf("expected both split and global scenario IDs, got %+v", v)
	}

	// Verify share template strips both username and password
	tpl, err := ctrl.ShareTemplateJSON()
	if err != nil {
		t.Fatalf("ShareTemplateJSON: %v", err)
	}
	if strings.Contains(string(tpl), "super-secret-pass") || strings.Contains(string(tpl), `"alice"`) {
		t.Fatalf("share template must not contain personal credentials: %s", string(tpl))
	}

	// Reload from disk in a new controller and verify credentials remain blank
	ctrl2, err := NewAppController(dir, nil)
	if err != nil {
		t.Fatalf("reload NewAppController: %v", err)
	}
	defer ctrl2.Shutdown()
	st2 := ctrl2.Status()
	if len(st2.VPNLines) != 1 || st2.VPNLines[0].Username != "" || st2.VPNLines[0].HasPassword {
		t.Fatalf("expected empty VPN credentials after reload, got %+v", st2.VPNLines)
	}

	// SaveVPNLine with ConnectNow=true must reject missing credentials
	if err := ctrl2.SaveVPNLine(SaveVPNRequest{
		ID:                   v.ID,
		Name:                 "公司 VPN 主站",
		Server:               "https://vpn.corp.example",
		Username:             "alice",
		Password:             "",
		SplitDomains:         []string{"corp.example"},
		CreateSplitScenario:  true,
		CreateGlobalScenario: true,
		ConnectNow:           true,
	}); err == nil {
		t.Fatalf("expected SaveVPNLine(ConnectNow=true) with blank password to fail")
	}

	// Delete VPN line cleanly
	if err := ctrl2.DeleteVPNLine(v.ID); err != nil {
		t.Fatalf("DeleteVPNLine: %v", err)
	}
	if len(ctrl2.Status().VPNLines) != 0 {
		t.Fatalf("expected 0 VPN lines after delete")
	}
}

func TestVPNCredentialsNeverPersistedAndClearedOnDisconnect(t *testing.T) {
	dir := t.TempDir()

	// Seed a legacy profile.json containing a saved username and DPAPI password
	legacyProfile := savedProfileEnvelope{
		Source: "legacy-disk",
		Profile: &config.Profile{
			ID: "legacy-test",
			Lines: []config.Line{
				{ID: "direct", Name: "Direct", Type: config.LineTypeDirect, Enabled: true},
				{
					ID:          "corp-vpn",
					Name:        "Corp-VPN",
					Type:        config.LineTypeVPN,
					Enabled:     true,
					VPNServer:   "https://vpn.corp.example:8443",
					VPNUsername: "legacy.user",
					VPNPassword: dpapiPrefix + "ZmFrZS1jaXBoZXJ0ZXh0",
				},
			},
			Scenarios: []config.Scenario{
				{ID: "sc-vpn-split-corp-vpn", Name: "Split", DefaultLineID: "corp-vpn"},
			},
			ActiveScenarioID: "sc-vpn-split-corp-vpn",
		},
	}
	rawLegacy, err := json.MarshalIndent(legacyProfile, "", "  ")
	if err != nil {
		t.Fatalf("marshal legacy profile: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "profile.json"), rawLegacy, 0o600); err != nil {
		t.Fatalf("write legacy profile.json: %v", err)
	}

	// Loading should auto-strip legacy credentials from memory AND rewrite profile.json cleanly
	ctrl, err := NewAppController(dir, nil)
	if err != nil {
		t.Fatalf("NewAppController with legacy profile: %v", err)
	}
	defer ctrl.Shutdown()

	st := ctrl.Status()
	if len(st.VPNLines) != 1 || st.VPNLines[0].Username != "" || st.VPNLines[0].HasPassword {
		t.Fatalf("expected legacy credentials stripped in memory, got %+v", st.VPNLines)
	}
	scrubbedDisk, err := os.ReadFile(filepath.Join(dir, "profile.json"))
	if err != nil {
		t.Fatalf("read scrubbed profile.json: %v", err)
	}
	if strings.Contains(string(scrubbedDisk), "legacy.user") || strings.Contains(string(scrubbedDisk), dpapiPrefix) {
		t.Fatalf("expected legacy credentials scrubbed from disk profile.json: %s", string(scrubbedDisk))
	}

	// Simulate active session credentials in memory
	ctrl.mu.Lock()
	ctrl.profile.Lines[1].VPNUsername = "userA"
	ctrl.profile.Lines[1].VPNPassword = "passA"
	if err := ctrl.saveProfileLocked(); err != nil {
		ctrl.mu.Unlock()
		t.Fatalf("saveProfileLocked: %v", err)
	}
	ctrl.mu.Unlock()

	// Disk must still contain zero credentials
	afterSaveDisk, err := os.ReadFile(filepath.Join(dir, "profile.json"))
	if err != nil {
		t.Fatalf("read afterSave profile.json: %v", err)
	}
	if strings.Contains(string(afterSaveDisk), "userA") || strings.Contains(string(afterSaveDisk), "passA") || strings.Contains(string(afterSaveDisk), dpapiPrefix) {
		t.Fatalf("saveProfileLocked must not persist active session credentials: %s", string(afterSaveDisk))
	}

	// LoginAndConnectVPN must require explicit password and never reuse in-memory password
	if err := ctrl.LoginAndConnectVPN(VPNLoginRequest{
		ID:       "corp-vpn",
		Username: "userB",
		Password: "",
		Mode:     "split",
	}); err == nil {
		t.Fatalf("expected LoginAndConnectVPN with empty password to fail")
	}

	// Internal disconnect (used by Reconnect) keeps active session credentials
	if err := ctrl.disconnectInternal(false); err != nil {
		t.Fatalf("disconnectInternal(false): %v", err)
	}
	if stMid := ctrl.Status(); stMid.VPNLines[0].Username != "userA" || !stMid.VPNLines[0].HasPassword {
		t.Fatalf("expected disconnectInternal(false) to preserve session creds, got %+v", stMid.VPNLines[0])
	}

	// Explicit Disconnect() must clear in-memory credentials so next Connect() requires fresh login
	if err := ctrl.Disconnect(); err != nil {
		t.Fatalf("Disconnect: %v", err)
	}
	stAfter := ctrl.Status()
	if stAfter.VPNLines[0].Username != "" || stAfter.VPNLines[0].HasPassword {
		t.Fatalf("expected Disconnect() to clear VPN credentials, got %+v", stAfter.VPNLines[0])
	}
	if err := ctrl.Connect(); err == nil {
		t.Fatalf("expected Connect() after Disconnect() to require fresh credentials")
	}
}

func TestAdaptConfigForWindowsTUNAndProcessRules(t *testing.T) {
	prof := &config.Profile{
		ID: "tun-test",
		Lines: []config.Line{
			{ID: "direct", Name: "Direct", Type: config.LineTypeDirect, Enabled: true},
			{ID: "corp-vpn", Name: "Corp-VPN", Type: config.LineTypeVPN, Enabled: true, VPNServer: "https://203.0.113.10:8443"},
		},
		RuleSets: []config.RuleSet{
			{ID: "vpn-proc-corp-vpn", Name: "Apps", Type: config.RuleSetTypeApplication, Enabled: true, Processes: []string{"game-client.exe"}},
		},
		Scenarios: []config.Scenario{
			{
				ID:            "sc-split",
				Name:          "Split",
				Bindings:      []config.RuleBinding{{RuleSetID: "vpn-proc-corp-vpn", LineID: "corp-vpn"}},
				DefaultLineID: "direct",
			},
		},
		ActiveScenarioID: "sc-split",
	}

	in := `{"inbounds":[{"type":"socks","tag":"socks-in"}],"dns":{"servers":[{"type":"local","tag":"native","xdial_use_system_resolver":true}]},"route":{"default_interface":"Ethernet","rules":[{"action":"sniff"},{"protocol":"dns","action":"hijack-dns"},{"auth_user":["xdw-app"],"outbound":"vpn"}],"final":"direct"}}`
	sess := &sessionPayload{}
	netSnap := &windowsNetworkSnapshot{DefaultName: "Ethernet", SystemDNS: []string{"192.168.1.1"}}

	out, err := adaptConfigForWindowsTUN(in, prof, sess, netSnap)
	if err != nil {
		t.Fatalf("adaptConfigForWindowsTUN: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	// Verify TUN inbound present with VPN server IP exclusion
	inbounds := parsed["inbounds"].([]any)
	if len(inbounds) != 2 || inbounds[0].(map[string]any)["type"] != "tun" {
		t.Fatalf("expected tun inbound prepended, got %+v", inbounds)
	}
	excludes := fmt.Sprint(inbounds[0].(map[string]any)["route_exclude_address"])
	if !strings.Contains(excludes, "203.0.113.10/32") {
		t.Fatalf("expected VPN server /32 in route_exclude_address, got %s", excludes)
	}

	// Verify local DNS replaced with UDP to physical DNS
	servers := parsed["dns"].(map[string]any)["servers"].([]any)
	if servers[0].(map[string]any)["type"] != "udp" || servers[0].(map[string]any)["server"] != "192.168.1.1" {
		t.Fatalf("expected local DNS replaced with udp 192.168.1.1, got %+v", servers[0])
	}

	// Verify route flags and game-client.exe process_path_regex rule
	route := parsed["route"].(map[string]any)
	if route["auto_detect_interface"] != nil || route["default_interface"] != "Ethernet" || route["find_process"] != true {
		t.Fatalf("expected a fixed Ethernet underlay with process detection, got %+v", route)
	}
	rules := route["rules"].([]any)
	foundApp := false
	foundSelfDirect := false
	for _, r := range rules {
		rm := r.(map[string]any)
		if _, hasAuth := rm["auth_user"]; hasAuth {
			t.Fatalf("macOS auth_user rule should be stripped in Windows TUN mode")
		}
		if pats, ok := rm["process_path_regex"].([]any); ok {
			for _, p := range pats {
				rx := regexp.MustCompile(p.(string))
				if rm["outbound"] == "vpn" && rx.MatchString(`D:\Apps\Demo\game-client.exe`) {
					foundApp = true
				}
				if rm["outbound"] == "direct" && rx.MatchString(`C:\Apps\XDial\XDial.exe`) {
					inbs, _ := rm["inbound"].([]any)
					if len(inbs) == 1 && inbs[0] == "tun-in" {
						foundSelfDirect = true
					}
				}
			}
		}
	}
	if !foundApp {
		t.Fatalf("expected game-client.exe -> vpn rule matching D:\\Apps\\Demo\\game-client.exe")
	}
	if !foundSelfDirect {
		t.Fatalf("expected XDial.exe -> direct anti-loop rule")
	}
	if !defaultSettings().TUNMode {
		t.Fatalf("expected defaultSettings().TUNMode to be true for out-of-box app split-routing")
	}
}

func TestConnectRejectsMissingVPNCredentials(t *testing.T) {
	dir := t.TempDir()
	ctrl, err := NewAppController(dir, nil)
	if err != nil {
		t.Fatalf("NewAppController: %v", err)
	}
	defer ctrl.Shutdown()

	raw := []byte(`{
	  "profile_id": "corp-template-fixture",
	  "lines": [
	    {"id": "direct", "name": "Direct", "type": "direct", "enabled": true},
	    {"id": "corp-vpn", "name": "Corp-VPN", "type": "vpn", "enabled": true, "vpn_server": "https://vpn.corp.example:8443"}
	  ],
	  "rule_sets": [
	    {"id": "vpn-split-corp-vpn", "name": "Corp Split", "type": "manual", "enabled": true, "domains": ["corp.example"], "cidrs": ["10.0.0.0/8", "172.16.0.0/12"]}
	  ],
	  "scenarios": [
	    {"id": "sc-vpn-split-corp-vpn", "name": "Corp Split", "bindings": [{"rule_set_id": "vpn-split-corp-vpn", "line_id": "corp-vpn"}], "default_line_id": "direct"}
	  ],
	  "active_scenario_id": "sc-vpn-split-corp-vpn"
	}`)
	if err := ctrl.ImportProfileJSON(raw, "template-fixture"); err != nil {
		t.Fatalf("ImportProfileJSON: %v", err)
	}
	if got := ctrl.Status().ActiveScenario; got != "sc-vpn-split-corp-vpn" {
		t.Fatalf("expected default active scenario sc-vpn-split-corp-vpn, got %q", got)
	}
	if err := ctrl.Connect(); err == nil {
		t.Fatalf("expected Connect() to reject blank VPN credentials")
	}
	if st := ctrl.Status().State; st != StateDisconnected {
		t.Fatalf("expected state to stay disconnected after rejected Connect(), got %s", st)
	}
}

func TestCreateRotaryTrayIcons(t *testing.T) {
	for _, sz := range []int{16, 20, 24, 32} {
		for _, kind := range []trayIconKind{trayIconDisconnected, trayIconConnecting, trayIconConnected, trayIconError} {
			h := createRotaryTrayIcon(kind, sz)
			if h == 0 {
				t.Fatalf("createRotaryTrayIcon(kind=%d, size=%d) returned 0", kind, sz)
			}
			_, _, _ = procDestroyIcon.Call(uintptr(h))
		}
	}
}

func TestVPNRememberOptInAndForget(t *testing.T) {
	dir := t.TempDir()
	ctrl, err := NewAppController(dir, nil)
	if err != nil {
		t.Fatalf("NewAppController: %v", err)
	}
	defer ctrl.Shutdown()

	// 1. Save with Remember=true: must persist DPAPI ciphertext (never plaintext) and survive Disconnect + reload
	err = ctrl.SaveVPNLine(SaveVPNRequest{
		Name:                 "Corp-VPN",
		Server:               "https://vpn.corp.example:8443",
		Username:             "bob.remember",
		Password:             "bob-secret-123",
		Remember:             true,
		SplitDomains:         []string{"corp.example"},
		CreateSplitScenario:  true,
		CreateGlobalScenario: true,
	})
	if err != nil {
		t.Fatalf("SaveVPNLine(Remember=true): %v", err)
	}

	rawDisk, err := os.ReadFile(filepath.Join(dir, "profile.json"))
	if err != nil {
		t.Fatalf("read profile.json: %v", err)
	}
	if strings.Contains(string(rawDisk), "bob-secret-123") {
		t.Fatalf("plaintext password leaked to profile.json!")
	}
	if !strings.Contains(string(rawDisk), dpapiPrefix) || !strings.Contains(string(rawDisk), `"bob.remember"`) {
		t.Fatalf("expected DPAPI-encrypted remembered credentials in profile.json: %s", string(rawDisk))
	}

	// ShareTemplateJSON must STILL strip remembered credentials
	tpl, err := ctrl.ShareTemplateJSON()
	if err != nil {
		t.Fatalf("ShareTemplateJSON: %v", err)
	}
	if strings.Contains(string(tpl), "bob.remember") || strings.Contains(string(tpl), "bob-secret-123") || strings.Contains(string(tpl), dpapiPrefix) {
		t.Fatalf("share template must never leak remembered credentials: %s", string(tpl))
	}

	// Disconnect must preserve remembered credentials
	if err := ctrl.Disconnect(); err != nil {
		t.Fatalf("Disconnect: %v", err)
	}
	st := ctrl.Status()
	if len(st.VPNLines) != 1 || !st.VPNLines[0].Remembered || st.VPNLines[0].Username != "bob.remember" || !st.VPNLines[0].HasPassword {
		t.Fatalf("expected remembered creds preserved across Disconnect, got %+v", st.VPNLines)
	}

	// Reload from disk must restore remembered credentials via DPAPI
	ctrl2, err := NewAppController(dir, nil)
	if err != nil {
		t.Fatalf("reload NewAppController: %v", err)
	}
	defer ctrl2.Shutdown()
	st2 := ctrl2.Status()
	if len(st2.VPNLines) != 1 || !st2.VPNLines[0].Remembered || st2.VPNLines[0].Username != "bob.remember" || !st2.VPNLines[0].HasPassword {
		t.Fatalf("expected remembered creds restored after reload, got %+v", st2.VPNLines)
	}

	// 2. ForgetVPNCredentials must immediately wipe memory + disk
	if err := ctrl2.ForgetVPNCredentials(st2.VPNLines[0].ID); err != nil {
		t.Fatalf("ForgetVPNCredentials: %v", err)
	}
	st3 := ctrl2.Status()
	if st3.VPNLines[0].Remembered || st3.VPNLines[0].Username != "" || st3.VPNLines[0].HasPassword {
		t.Fatalf("expected ForgetVPNCredentials to clear creds, got %+v", st3.VPNLines[0])
	}
	rawAfterForget, err := os.ReadFile(filepath.Join(dir, "profile.json"))
	if err != nil {
		t.Fatalf("read profile.json after forget: %v", err)
	}
	if strings.Contains(string(rawAfterForget), "bob.remember") || strings.Contains(string(rawAfterForget), dpapiPrefix) {
		t.Fatalf("profile.json must have zero credentials after ForgetVPNCredentials: %s", string(rawAfterForget))
	}
}
