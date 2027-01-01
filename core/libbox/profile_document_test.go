//go:build !windows

package libbox

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/kafeifei/xdial/core/config"
	"github.com/sagernet/sing-box/transport/sip003"
	M "github.com/sagernet/sing/common/metadata"
)

func TestProfileImportExportRedactedDraft(t *testing.T) {
	input := `{"outbounds":[{"type":"trojan","tag":"node","server":"192.0.2.1","server_port":443,"password":"example-private-password","tls":{"enabled":true},"transport":{"type":"ws","path":"/proxy","headers":{"Authorization":"example-private-header"}}}],"route":{"final":"node"}}`
	imported, err := ImportProfile(input, "auto", "first", false)
	if err != nil {
		t.Fatal(err)
	}
	exported, err := ExportProfile(imported)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"example-private-password", "example-private-header"} {
		if strings.Contains(exported, secret) {
			t.Fatal("export leaked a credential")
		}
	}
	draft, err := ImportProfile(exported, "auto", "second", false)
	if err != nil {
		t.Fatalf("redacted document cannot be edited after import: %v", err)
	}
	profile, err := config.ParseProfile([]byte(draft))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := config.BuildConnectionPlan(profile); err == nil {
		t.Fatal("incomplete credentials became a connectable configuration")
	}
}

func TestProfileImportNativeUnknownOptionsAndExplicitLinesOnly(t *testing.T) {
	input := `{"outbounds":[{"type":"trojan","tag":"node","server":"192.0.2.1","server_port":443,"password":"test-only","tls":{"enabled":true}}],"dns":{"final":"external"},"route":{"final":"node"}}`
	if _, err := ImportProfile(input, "auto", "first", false); err == nil {
		t.Fatal("custom DNS silently lost")
	}
	text, err := ImportProfile(input, "auto", "first", true)
	if err != nil {
		t.Fatal(err)
	}
	var profile config.Profile
	if err := json.Unmarshal([]byte(text), &profile); err != nil {
		t.Fatal(err)
	}
	if len(profile.Subscriptions) != 0 || len(profile.Scenarios) != 1 || !profile.FindLine(profile.Scenarios[0].DefaultLineID).IsGroup() {
		t.Fatal("lines-only import did not create a self-contained default Scenario")
	}
	invalid := strings.Replace(strings.Replace(input, `,"dns":{"final":"external"}`, "", 1), `"enabled":true`, `"enabled":true,"unknown_tls_option":true`, 1)
	if _, err := ImportProfile(invalid, "auto", "first", false); err == nil {
		t.Fatal("unsupported TLS option silently lost")
	}
}

func TestProfileImportClashPromotesSharedResources(t *testing.T) {
	input := `proxies:
  - {name: Edge, type: trojan, server: 192.0.2.1, port: 443, password: test-only}
proxy-groups:
  - {name: Proxy, type: select, proxies: [Edge, DIRECT]}
rules:
  - DOMAIN-SUFFIX,example.com,Proxy
  - MATCH,DIRECT
`
	text, err := ImportProfile(input, "auto", "airport", false)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := config.ParseProfile([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	if len(profile.Subscriptions) != 0 || len(profile.RuleSets) != 1 || len(profile.Scenarios[0].Bindings) != 1 {
		t.Fatal("Clash resources were not promoted into the Profile")
	}
	if _, err := config.BuildConnectionPlan(profile); err != nil {
		t.Fatal(err)
	}
}

func TestProfileImportSkipsV2RayPluginQUICGroupMembers(t *testing.T) {
	for _, test := range []struct {
		format      string
		warningName string
		localGroup  string
		content     string
	}{
		{"clash", "quic", "  - {name: Local, type: select, proxies: [DIRECT]}\n", `proxies:
  - {name: quic, type: ss, server: ss.example, port: 443, cipher: aes-128-gcm, password: fixture, plugin: v2ray-plugin, plugin-opts: {mode: quic}}
  - {name: websocket, type: ss, server: ss.example, port: 443, cipher: aes-128-gcm, password: fixture, plugin: v2ray-plugin, plugin-opts: {mode: websocket}}
proxy-groups:
  - {name: Proxy, type: select, proxies: [quic, websocket]}
rules:
  - MATCH,Proxy
`},
		{"surge", "line 1", "Local = select, DIRECT\n", `[Proxy]
quic = ss, ss.example, 443, encrypt-method=aes-128-gcm, password=fixture, plugin=v2ray-plugin, plugin-opts=mode=quic
websocket = ss, ss.example, 443, encrypt-method=aes-128-gcm, password=fixture, plugin=v2ray-plugin, plugin-opts=mode=websocket
[Proxy Group]
Proxy = select, quic, websocket
[Rule]
FINAL,Proxy
`},
	} {
		t.Run(test.format, func(t *testing.T) {
			text, err := ImportProfile(test.content, test.format, "mixed-transport", false)
			if err != nil {
				t.Fatal(err)
			}
			profile, err := config.ParseProfile([]byte(text))
			if err != nil {
				t.Fatal(err)
			}
			if len(profile.ImportWarnings) != 1 || profile.ImportWarnings[0].Type != "UNSUPPORTED-NODE" || profile.ImportWarnings[0].Value != test.warningName {
				t.Fatalf("expected an unsupported-node warning for QUIC, got %+v", profile.ImportWarnings)
			}
			group := profile.FindLine(profile.Scenarios[0].DefaultLineID)
			if group == nil || !group.IsGroup() || len(group.GroupMembers) != 1 {
				t.Fatal("expected the default selector to retain only the WebSocket member")
			}
			if member := profile.FindLine(group.GroupMembers[0]); member == nil || member.Name != "websocket" {
				t.Fatal("the retained group member should be the WebSocket node")
			}
			if _, err := config.BuildConnectionPlan(profile); err != nil {
				t.Fatal(err)
			}
			for _, members := range []string{"quic", "quic, DIRECT", "quic, websocket, missing"} {
				input := strings.Replace(test.content, "quic, websocket", members, 1)
				if _, err := ImportProfile(input, test.format, "unavailable-target", false); err == nil {
					t.Fatalf("import accepted group with unavailable targets: %s", members)
				}
			}
			nested := strings.Replace(test.content, "quic, websocket", "quic, Local", 1)
			rulesHeader := "rules:"
			if test.format == "surge" {
				rulesHeader = "[Rule]"
			}
			nested = strings.Replace(nested, rulesHeader, test.localGroup+rulesHeader, 1)
			if _, err := ImportProfile(nested, test.format, "nested-direct", false); err == nil {
				t.Fatal("import accepted a group that would become direct-only through a nested selector")
			}
			nested = strings.Replace(nested, test.localGroup, strings.Replace(test.localGroup, "DIRECT", "websocket", 1), 1)
			if _, err := ImportProfile(nested, test.format, "nested-proxy", false); err != nil {
				t.Fatalf("import rejected a group with a nested WebSocket member: %v", err)
			}
		})
	}
}

func TestGroupedProfileCompactionAndRemoteBootstrap(t *testing.T) {
	profile := config.Profile{
		ID: "grouped", Lines: []config.Line{{ID: "direct", Name: "Direct", Type: config.LineTypeDirect, Enabled: true}},
		RuleSets: []config.RuleSet{
			{ID: "domain", Name: "Domain", Type: config.RuleSetTypeNative, Enabled: true, NativeRule: json.RawMessage(`{"domain":["example.test"]}`)},
			{ID: "remote", Name: "Remote", Type: config.RuleSetTypeURL, Enabled: true, URL: "https://rules.example/list.srs", Format: "srs", NoResolve: true},
			{ID: "app", Name: "Application", Type: config.RuleSetTypeApplication, Enabled: true, Processes: []string{"Example*"}},
		},
		Scenarios: []config.Scenario{{ID: "scene", Name: "Default", DefaultLineID: "direct", Bindings: []config.RuleBinding{{RuleSetID: "domain", LineID: "direct"}, {RuleSetID: "remote", LineID: "direct"}, {RuleSetID: "app", LineID: "direct"}}}}, ActiveScenarioID: "scene",
	}
	raw, _ := json.Marshal(profile)
	compacted, err := CompactProfileRuleSets(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	grouped, err := config.ParseProfile([]byte(compacted))
	if err != nil {
		t.Fatal(err)
	}
	if len(grouped.RuleSets) != 1 || len(grouped.RuleSets[0].Conditions) != 3 {
		t.Fatal("compaction lost conditions")
	}
	again, err := CompactProfileRuleSets(compacted)
	if err != nil || again != compacted {
		t.Fatal("compaction is not idempotent")
	}
	bootstrapRaw, err := GenerateTransparentProxyRuleSetBootstrap(compacted, t.TempDir(), 29877, "user", "password", "utun-underlay", `["192.0.2.53"]`)
	if err != nil {
		t.Fatal(err)
	}
	var bootstrap transparentProxyRuleSetBootstrap
	if err := json.Unmarshal([]byte(bootstrapRaw), &bootstrap); err != nil {
		t.Fatal(err)
	}
	if len(bootstrap.PreflightSessions) != 1 || len(bootstrap.PreflightSessions[0].Refreshes) != 1 {
		t.Fatal("grouped remote resource skipped acquisition")
	}
	runtime, err := config.ParseRuntimeProfile([]byte(compacted))
	if err != nil {
		t.Fatal(err)
	}
	if err := materializeNERuleSets(runtime, t.TempDir(), func(string, int64) ([]byte, error) { return nil, fmt.Errorf("unavailable") }); err == nil {
		t.Fatal("remote acquisition failure silently ignored")
	}
	if grouped.RuleSets[0].Conditions[1].URL != "https://rules.example/list.srs" {
		t.Fatal("resource preparation mutated source group")
	}
	exported, err := ExportProfile(compacted)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(exported, "https://rules.example/list.srs") {
		t.Fatal("nested source URL leaked in redacted export")
	}
	if _, err := ImportProfile(exported, "auto", "copy", false); err != nil {
		t.Fatal(err)
	}
}

func TestSubscriptionImportNormalizesAnyTLSTFOAcrossFormats(t *testing.T) {
	cases := map[string]string{
		"surge": "[Proxy]\nDirect = direct\nEdge = anytls, edge.example, 443, password=fixture, skip-cert-verify=true, tfo=true, tls=true\n[Proxy Group]\nProxy = select, Edge\n[Rule]\nDOMAIN-SUFFIX,example.org,Proxy\nFINAL,Proxy",
		"clash": "proxies:\n  - {name: Edge, type: anytls, server: edge.example, port: 443, password: fixture, tfo: true}\nproxy-groups:\n  - {name: Proxy, type: select, proxies: [Edge]}\nrules:\n  - DOMAIN-SUFFIX,example.org,Proxy\n  - MATCH,Proxy",
		"uri":   "anytls://fixture@edge.example:443?tfo=true#Edge",
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			encoded, err := ImportProfile(content, "auto", name, false)
			if err != nil {
				t.Fatal(err)
			}
			profile, err := config.ParseProfile([]byte(encoded))
			if err != nil {
				t.Fatal(err)
			}
			if len(profile.ImportAdjustments) != 1 || profile.ImportAdjustments[0].Code != "anytls-tfo-disabled" || profile.ImportAdjustments[0].Count != 1 {
				t.Fatal("adjustment not exposed to the import preview")
			}
			if name != "uri" && len(profile.RuleSets) != 1 {
				t.Fatal("adaptation dropped routing rules")
			}
			if err := ValidateProfileDocument(encoded); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestClashPathSecretsRoundTrip(t *testing.T) {
	const input = `proxies:
  - {name: Edge, type: ss, server: ss.example, port: 443, cipher: aes-128-gcm, password: fixture-password, plugin: v2ray-plugin, plugin-opts: {mode: websocket, host: cdn.example, mux: false, tls: false, path: "%[1]s"}}
  - {name: WS, type: trojan, server: ws.example, port: 443, password: fixture-password, network: ws, ws-opts: {path: "%[1]s"}}
`
	for _, tc := range []struct{ name, path, want string }{
		{"token", "/socket?token=test-only-456&x=1", "/socket?x=1"},
		{"keys", "/socket?private_key=test-only-A&X-API-Key=test-only-B&x=1", "/socket?x=1"},
		{"encoded-keys", "/socket?PrIvAtE%2EKeY=test-only-A&X%2D%41pI%5FKey=test-only-B&x=1", "/socket?x=1"},
		{"repeated-keys", "/socket?apiKey=test-only-A&apiKey=test-only-B&client+private+key=test-only-C&monkey=1&x=1", "/socket?monkey=1&x=1"},
		{"aliases", "/a;b=c?access_token=test-only-A&Token=test-only-B&%74oken=test-only-C&x=1", "/a;b=c?x=1"},
		{"bad-query", "/socket?x=%zz&Token=test-only-D", "/socket"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			imported, err := ImportProfile(fmt.Sprintf(input, tc.path), "auto", "first", false)
			if err != nil {
				t.Fatal(err)
			}
			exported, err := ExportProfile(imported)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(exported, "test-only-") || strings.Contains(exported, "fixture-password") {
				t.Fatal("redacted profile contains a credential")
			}
			draft, err := ImportProfile(exported, "auto", "copy", false)
			if err != nil {
				t.Fatal(err)
			}
			assertClashPaths(t, imported, tc.path, "fixture-password")
			assertClashPaths(t, draft, tc.want, "")
		})
	}
}

func assertClashPaths(t *testing.T, encoded, wantPath, password string) {
	t.Helper()
	profile, err := config.ParseProfile([]byte(encoded))
	if err != nil {
		t.Fatal(err)
	}
	draft := password == ""
	if draft {
		if _, err := config.BuildConnectionPlan(profile); err == nil {
			t.Fatal("missing passwords must block connection")
		}
	}
	var havePlugin, haveWS bool
	for _, line := range profile.Lines {
		switch line.Type {
		case config.LineTypeShadowsocks:
			if line.SSPass != password {
				t.Fatal("unexpected Shadowsocks password")
			}
			if draft {
				if config.LineOutbound(&line) != nil {
					t.Fatal("Shadowsocks draft must need a password")
				}
				line.SSPass = "replacement"
			}
			out := config.LineOutbound(&line)
			raw, _ := out["plugin_opts"].(string)
			opts, err := sip003.ParsePluginOptions(raw)
			if err != nil || out["plugin"] != "v2ray-plugin" || len(opts) != 4 {
				t.Fatalf("invalid plugin in profile: %q, %v", raw, err)
			}
			for key, want := range map[string]string{"mode": "websocket", "path": wantPath, "host": "cdn.example", "mux": "0"} {
				if got, ok := opts.Get(key); !ok || got != want {
					t.Fatalf("plugin %s = %q, want %q", key, got, want)
				}
			}
			if draft {
				if _, err := sip003.CreatePlugin(t.Context(), "v2ray-plugin", raw, nil, nil, M.ParseSocksaddr("192.0.2.1:443")); err != nil {
					t.Fatal(err)
				}
			}
			havePlugin = true
		case config.LineTypeTrojan:
			if line.TrojanPassword != password {
				t.Fatal("unexpected Trojan password")
			}
			if draft {
				if config.LineOutbound(&line) != nil {
					t.Fatal("Trojan draft must need a password")
				}
				line.TrojanPassword = "replacement"
			}
			ws, _ := config.LineOutbound(&line)["transport"].(map[string]interface{})
			if ws["type"] != "ws" || ws["path"] != wantPath {
				t.Fatalf("unexpected transport in profile: %v", ws)
			}
			haveWS = true
		}
	}
	if !havePlugin || !haveWS {
		t.Fatal("round trip lost a node")
	}
}

func TestRedactSIP003OptionsEscapesOnceAndFailsClosed(t *testing.T) {
	const raw = `path=/a\\b\;c\=d?Token\=test-only&x\=1`
	const want = `path=/a\\b\;c\=d?x\=1`
	if got := redactSIP003Options("v2ray-plugin", raw); got != want {
		t.Fatalf("redacted options = %q, want %q", got, want)
	}
	for _, invalid := range []string{raw + `\`, raw + ";path=/other", raw + ";password=test-only"} {
		if redactSIP003Options("v2ray-plugin", invalid) != "" {
			t.Fatal("unexpected options survived redaction")
		}
	}
	if got := redactPathQuery("/%zz?access_token=test-only"); got != "/%zz" {
		t.Fatalf("malformed path retained query: %q", got)
	}
}

func TestImportWarningsDoNotExposeMalformedEntries(t *testing.T) {
	for format, input := range map[string]string{
		"surge":  "[Proxy]\nOK = trojan, edge.example, 443, password=fixture\ntrojan://test-only@edge.example:443\ntest-only=invalid",
		"base64": "trojan://fixture@edge.example:443#OK\ntest-only-123\ntest-only://example",
	} {
		t.Run(format, func(t *testing.T) {
			imported, err := ImportProfile(input, format, "first", false)
			if err != nil {
				t.Fatal(err)
			}
			profile, err := config.ParseProfile([]byte(imported))
			if err != nil || len(profile.ImportWarnings) != 2 {
				t.Fatalf("expected two warnings: %v", err)
			}
			exported, err := ExportProfile(imported)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(imported, "test-only") || strings.Contains(exported, "test-only") {
				t.Fatal("malformed entry leaked through import warnings")
			}
		})
	}
}
