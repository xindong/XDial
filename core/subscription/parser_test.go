package subscription

import (
	"encoding/base64"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/kafeifei/xdial/core/config"
)

func TestParseClash(t *testing.T) {
	content := `
proxies:
  - name: "JP-SS"
    type: ss
    server: jp.example.com
    port: 8388
    cipher: aes-256-gcm
    password: "secret123"
  - name: "US-VMess"
    type: vmess
    server: us.example.com
    port: 443
    uuid: "a1b2c3d4-e5f6-7890-abcd-ef1234567890"
    alterId: 0
  - name: "HK-Trojan"
    type: trojan
    server: hk.example.com
    port: 443
    password: "trojanpass"
    sni: hk.example.com
  - name: "SG-AnyTLS"
    type: anytls
    server: anytls.example.com
    port: 8443
    password: "anytlspass"
    sni: edge.example.com
    client-fingerprint: chrome
    idle-session-check-interval: 30
    idle-session-timeout: 30
    min-idle-session: 0
    alpn: [h2]
    skip-cert-verify: true
    udp: true
    tfo: false
  - name: "Skip-Hysteria"
    type: hysteria2
    server: skip.example.com
    port: 443
`
	r, err := Parse("", content, "clash")
	if err != nil {
		t.Fatalf("Parse clash: %v", err)
	}
	if len(r.Lines) != 4 {
		t.Fatalf("expected 4 lines, got %d", len(r.Lines))
	}

	assertLine(t, r.Lines[0], "JP-SS", config.LineTypeShadowsocks, "jp.example.com", 8388)
	assertLine(t, r.Lines[1], "US-VMess", config.LineTypeVMess, "us.example.com", 443)
	assertLine(t, r.Lines[2], "HK-Trojan", config.LineTypeTrojan, "hk.example.com", 443)
	assertLine(t, r.Lines[3], "SG-AnyTLS", config.LineTypeAnyTLS, "anytls.example.com", 8443)
	assertAnyTLSOptions(t, r.Lines[3])

	if r.Lines[0].SSMethod != "aes-256-gcm" {
		t.Errorf("SS method = %q, want aes-256-gcm", r.Lines[0].SSMethod)
	}
}

func TestParseClashPreservesTransportTLSAndUnsupportedWarnings(t *testing.T) {
	content := `proxies:
  - name: ws-vmess
    type: vmess
    server: vmess.example.com
    port: 443
    uuid: 00000000-0000-0000-0000-000000000001
    tls: true
    servername: edge.example.com
    network: ws
    ws-opts:
      path: /socket
      headers:
        Host: cdn.example.com
  - name: grpc-vmess
    type: vmess
    server: grpc.example.com
    port: 443
    uuid: 00000000-0000-0000-0000-000000000002
    network: grpc
    grpc-opts:
      grpc-service-name: tunnel
  - name: ws-trojan
    type: trojan
    server: trojan.example.com
    port: 443
    password: secret
    network: ws
    ws-opts:
      path: /trojan
  - name: unsupported
    type: vless
    server: vless.example.com
    port: 443
`
	r, err := Parse("", content, "clash")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Lines) != 3 || len(r.ImportWarnings) != 1 {
		t.Fatalf("lines=%d warnings=%d", len(r.Lines), len(r.ImportWarnings))
	}
	var options map[string]interface{}
	if err := json.Unmarshal(r.Lines[0].NativeOptions, &options); err != nil {
		t.Fatal(err)
	}
	if options["transport"].(map[string]interface{})["type"] != "ws" {
		t.Fatalf("options=%v", options)
	}
	if options["tls"].(map[string]interface{})["server_name"] != "edge.example.com" {
		t.Fatalf("options=%v", options)
	}
	if r.ImportWarnings[0].Value != "unsupported" {
		t.Fatalf("warning=%+v", r.ImportWarnings[0])
	}
}

func TestParseClashPreservesPluginAndTrojanGRPC(t *testing.T) {
	content := `proxies:
  - name: ss-plugin
    type: ss
    server: ss.example.com
    port: 443
    cipher: aes-128-gcm
    password: secret
    plugin: obfs
    plugin-opts:
      mode: tls
      host: cdn.example.com
  - name: trojan-grpc
    type: trojan
    server: trojan.example.com
    port: 443
    password: secret
    network: grpc
    grpc-opts:
      grpc-service-name: tunnel
`
	r, err := Parse("", content, "clash")
	if err != nil {
		t.Fatal(err)
	}
	var ss map[string]interface{}
	if err := json.Unmarshal(r.Lines[0].NativeOptions, &ss); err != nil {
		t.Fatal(err)
	}
	if ss["plugin"] != "obfs-local" {
		t.Fatalf("plugin=%v", ss)
	}
	if ss["plugin_opts"] != "obfs-host=cdn.example.com;obfs=tls" {
		t.Fatalf("plugin options=%v", ss)
	}
	var trojan map[string]interface{}
	if err := json.Unmarshal(r.Lines[1].NativeOptions, &trojan); err != nil {
		t.Fatal(err)
	}
	if trojan["transport"].(map[string]interface{})["service_name"] != "tunnel" {
		t.Fatalf("trojan options=%v", trojan)
	}
}

func TestParseClashRejectsUnsafeSSPluginAndEscapesSafeOptions(t *testing.T) {
	content := `proxies:
  - name: safe
    type: ss
    server: ss.example.com
    port: 443
    cipher: aes-128-gcm
    password: secret
    plugin: obfs
    plugin-opts: {mode: http, host: "cdn.example.com;edge"}
  - name: unsafe
    type: ss
    server: ss.example.com
    port: 443
    cipher: aes-128-gcm
    password: secret
    plugin: obfs
    plugin-opts: {cert: /tmp/client.crt}
`
	r, err := Parse("", content, "clash")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Lines) != 1 || len(r.ImportWarnings) != 1 || r.ImportWarnings[0].Value != "unsafe" {
		t.Fatalf("lines=%d warnings=%+v", len(r.Lines), r.ImportWarnings)
	}
	var options map[string]interface{}
	if err := json.Unmarshal(r.Lines[0].NativeOptions, &options); err != nil {
		t.Fatal(err)
	}
	if options["plugin_opts"] != `obfs-host=cdn.example.com\;edge;obfs=http` {
		t.Fatalf("options=%v", options)
	}
}

func TestParseBase64UnsupportedURIWarning(t *testing.T) {
	content := "ss://" + base64.StdEncoding.EncodeToString([]byte("aes-128-gcm:secret")) + "@ss.example.com:443\nvless://opaque-user@vless.example.com:443\nss:method:secret@ss.example.com:443"
	r, err := Parse("", content, "base64")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Lines) != 1 || len(r.ImportWarnings) != 2 || r.ImportWarnings[0].Value != "vless" || r.ImportWarnings[1].Value != "unsupported" {
		t.Fatalf("lines=%d warnings=%+v", len(r.Lines), r.ImportWarnings)
	}
}

func TestParseClashQuotedPort(t *testing.T) {
	content := `
proxies:
  - name: quoted-port
    type: ss
    server: example.com
    port: "8388"
    cipher: aes-256-gcm
    password: secret
`
	r, err := Parse("", content, "clash")
	if err != nil {
		t.Fatalf("Parse clash: %v", err)
	}
	if len(r.Lines) != 1 {
		t.Fatalf("expected one line, got %d", len(r.Lines))
	}
	assertLine(t, r.Lines[0], "quoted-port", config.LineTypeShadowsocks, "example.com", 8388)
}

func TestParseClashInvalidPortSkipsProxy(t *testing.T) {
	content := `
proxies:
  - name: invalid-port
    type: ss
    server: example.com
    port: "eight-eight"
    cipher: aes-256-gcm
    password: secret
`
	if _, err := Parse("", content, "clash"); err == nil {
		t.Fatal("expected invalid port to leave no supported proxies")
	}
}

func TestParseClashOutOfRangeQuotedPortSkipsProxy(t *testing.T) {
	content := `
proxies:
  - name: out-of-range
    type: ss
    server: invalid.example.com
    port: "65536"
    cipher: aes-256-gcm
    password: secret
  - name: valid
    type: ss
    server: valid.example.com
    port: "8388"
    cipher: aes-256-gcm
    password: secret
`
	r, err := Parse("", content, "clash")
	if err != nil {
		t.Fatalf("Parse clash: %v", err)
	}
	if len(r.Lines) != 1 {
		t.Fatalf("expected one valid line, got %d", len(r.Lines))
	}
	assertLine(t, r.Lines[0], "valid", config.LineTypeShadowsocks, "valid.example.com", 8388)
}

func TestParseSurge(t *testing.T) {
	content := `
[General]
loglevel = notify

[Proxy]
JP-SS = ss, jp.example.com, 8388, encrypt-method=aes-256-gcm, password=secret123
US-VMess = vmess, us.example.com, 443, username=a1b2c3d4-e5f6-7890-abcd-ef1234567890
HK-Trojan = trojan, hk.example.com, 443, password=trojanpass, sni=hk.example.com
SG-AnyTLS = anytls, anytls.example.com, 8443, password=anytlspass, sni=edge.example.com, client-fingerprint=chrome, idle-session-check-interval=30, idle-session-timeout=30, min-idle-session=0, alpn=h2, skip-cert-verify=true, udp=true, tfo=false

[Proxy Group]
Auto = url-test, JP-SS, US-VMess, HK-Trojan, SG-AnyTLS, url = http://www.gstatic.com/generate_204, interval = 300
Manual = select, JP-SS, US-VMess, HK-Trojan

[Rule]
DOMAIN-SUFFIX,google.com,Auto
RULE-SET,https://example.com/rules.list,Manual
FINAL,Auto
`
	r, err := Parse("", content, "surge")
	if err != nil {
		t.Fatalf("Parse surge: %v", err)
	}
	if len(r.Lines) != 4 {
		t.Fatalf("expected 4 lines, got %d", len(r.Lines))
	}
	assertLine(t, r.Lines[0], "JP-SS", config.LineTypeShadowsocks, "jp.example.com", 8388)
	assertLine(t, r.Lines[3], "SG-AnyTLS", config.LineTypeAnyTLS, "anytls.example.com", 8443)
	assertAnyTLSOptions(t, r.Lines[3])

	if len(r.ProxyGroups) != 2 {
		t.Fatalf("expected 2 groups, got %d", len(r.ProxyGroups))
	}
	if r.ProxyGroups[0].Name != "Auto" || r.ProxyGroups[0].Type != "url-test" {
		t.Errorf("group 0: %+v", r.ProxyGroups[0])
	}
	if len(r.ProxyGroups[0].Proxies) != 4 {
		t.Errorf("group 0 proxies: %d", len(r.ProxyGroups[0].Proxies))
	}

	if len(r.Rules) != 3 {
		t.Fatalf("expected 3 rules, got %d", len(r.Rules))
	}
	if r.Rules[0].Type != "DOMAIN-SUFFIX" || r.Rules[0].Value != "google.com" || r.Rules[0].Group != "Auto" {
		t.Errorf("rule 0: %+v", r.Rules[0])
	}
	if r.Rules[2].Type != "FINAL" || r.Rules[2].Group != "Auto" {
		t.Errorf("rule 2: %+v", r.Rules[2])
	}
}

func TestParseSurgeUDPRelayDoesNotEmitUDPOverTCP(t *testing.T) {
	content := `[Proxy]
VMess = vmess, vmess.example.com, 443, username=00000000-0000-0000-0000-000000000001, udp-relay=true
Trojan = trojan, trojan.example.com, 443, password=secret, udp-relay=true
`
	r, err := Parse("", content, "surge")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Lines) != 2 {
		t.Fatalf("got %d lines", len(r.Lines))
	}
	for _, line := range r.Lines {
		if line.UDP {
			t.Fatalf("udp-relay must not set UDP-over-TCP: %+v", line)
		}
		outbound := config.LineOutbound(&line)
		if outbound == nil {
			t.Fatalf("line did not produce an outbound: %+v", line)
		}
		if _, exists := outbound["udp_over_tcp"]; exists {
			t.Fatalf("unexpected udp_over_tcp: %+v", outbound)
		}
	}
}

func TestParseSurgeQuotedPasswordWithComma(t *testing.T) {
	content := `
[Proxy]
Quoted = ss, example.com, 8388, encrypt-method=aes-256-gcm, password="part one,part two"
`
	r, err := Parse("", content, "surge")
	if err != nil {
		t.Fatalf("Parse surge: %v", err)
	}
	if len(r.Lines) != 1 {
		t.Fatalf("expected one line, got %d", len(r.Lines))
	}
	if got := r.Lines[0].SSPass; got != "part one,part two" {
		t.Fatalf("password = %q, want %q", got, "part one,part two")
	}
}

func TestParseSurgeUnquotedApostropheAndControlCharacter(t *testing.T) {
	content := "[Proxy]\n" +
		"Apostrophe = ss, example.com, 8388, encrypt-method=aes-256-gcm, password=it's-secret, sni=edge.example.com\n" +
		"InvalidAnyTLS = anytls, example.com, 443, password=secret, alpn=\th2\n"
	r, err := Parse("", content, "surge")
	if err != nil {
		t.Fatalf("Parse surge: %v", err)
	}
	if len(r.Lines) != 1 {
		t.Fatalf("expected one valid line, got %d", len(r.Lines))
	}
	if got := r.Lines[0].SSPass; got != "it's-secret" {
		t.Fatalf("password = %q, want %q", got, "it's-secret")
	}
}

func TestParseSurgePreservesLineOrderAndDefaultWithTabPort(t *testing.T) {
	content := "[Proxy]\n" +
		"A = trojan, a.example.com,\t443, password=fixture\n" +
		"B = trojan, b.example.com, 443, password=fixture\n"
	r, err := Parse("", content, "surge")
	if err != nil {
		t.Fatalf("Parse surge: %v", err)
	}
	if len(r.Lines) != 2 || r.Lines[0].Name != "A" || r.Lines[1].Name != "B" {
		t.Fatalf("lines = %+v, want A then B", r.Lines)
	}
	profile, err := config.ImportSubscriptionProfile("fixture", r.Lines, r.ProxyGroups, r.Rules, false)
	if err != nil {
		t.Fatalf("ImportSubscriptionProfile: %v", err)
	}
	if got := profile.Lines[len(profile.Lines)-1].GroupDefault; got != profile.Lines[1].ID {
		t.Fatalf("group default = %q, want first imported line %q", got, profile.Lines[1].ID)
	}
}

func TestParseSurgeUnquotedEqualsAndApostrophe(t *testing.T) {
	content := "[Proxy]\n" +
		"Edge = trojan, origin.example.com, 443, password=ab='cd, sni=edge.example.com\n"
	r, err := Parse("", content, "surge")
	if err != nil {
		t.Fatalf("Parse surge: %v", err)
	}
	if len(r.Lines) != 1 {
		t.Fatalf("expected one line, got %d", len(r.Lines))
	}
	line := r.Lines[0]
	if line.TrojanPassword != "ab='cd" || line.TrojanSNI != "edge.example.com" {
		t.Fatalf("line = %+v, want password and SNI preserved", line)
	}
}

func TestParseSurgeLongProxyGroupMemberWithApostrophes(t *testing.T) {
	member := strings.Repeat("node'", 2048)
	content := "[Proxy]\n" +
		"A = trojan, a.example.com, 443, password=fixture\n" +
		"[Proxy Group]\n" +
		"Auto = select, " + member + ", B\n"
	r, err := Parse("", content, "surge")
	if err != nil {
		t.Fatalf("Parse surge: %v", err)
	}
	if len(r.ProxyGroups) != 1 || len(r.ProxyGroups[0].Proxies) != 2 {
		t.Fatalf("proxy groups = %+v, want two members", r.ProxyGroups)
	}
	if got := r.ProxyGroups[0].Proxies[0]; got != member {
		t.Fatalf("first member length = %d, want %d", len(got), len(member))
	}
	if got := r.ProxyGroups[0].Proxies[1]; got != "B" {
		t.Fatalf("second member = %q, want B", got)
	}
}

func TestParseBase64(t *testing.T) {
	lines := "ss://YWVzLTI1Ni1nY206c2VjcmV0MTIz@jp.example.com:8388#JP-SS\n" +
		"trojan://trojanpass@hk.example.com:443?sni=hk.example.com#HK-Trojan\n"

	encoded := base64.StdEncoding.EncodeToString([]byte(lines))
	r, err := Parse("", encoded, "base64")
	if err != nil {
		t.Fatalf("Parse base64: %v", err)
	}
	if len(r.Lines) != 2 {
		t.Fatalf("expected 2 lines, got %d", len(r.Lines))
	}
	assertLine(t, r.Lines[0], "JP-SS", config.LineTypeShadowsocks, "jp.example.com", 8388)
}

func TestParseSSURLDecodesPaddedSS2022Key(t *testing.T) {
	line, ok := parseSS("ss://2022-blake3-aes-128-gcm:secret-key%3D%3D@ss.example.com:443#ss2022")
	if !ok {
		t.Fatal("SS2022 URI was not parsed")
	}
	if line.SSMethod != "2022-blake3-aes-128-gcm" || line.SSPass != "secret-key==" {
		t.Fatalf("unexpected line: %+v", line)
	}
}

func TestParseSSURLDecodesPaddedBase64Account(t *testing.T) {
	account := base64.StdEncoding.EncodeToString([]byte("aes-256-gcm:password"))
	line, ok := parseSS("ss://" + strings.TrimSuffix(account, "=") + "%3D@ss.example.com:8388")
	if !ok {
		t.Fatal("padded SS account URI was not parsed")
	}
	if line.SSMethod != "aes-256-gcm" || line.SSPass != "password" {
		t.Fatalf("unexpected line: %+v", line)
	}
}

func TestParseSSIPv6SIP002(t *testing.T) {
	account := base64.RawStdEncoding.EncodeToString([]byte("aes-128-gcm:password"))
	line, ok := parseSS("ss://" + account + "@[2001:db8::1]:8388#ipv6")
	if !ok {
		t.Fatal("IPv6 SS URI was not parsed")
	}
	if line.SSServer != "2001:db8::1" || line.SSPort != 8388 {
		t.Fatalf("unexpected line: %+v", line)
	}
}

func TestParseBase64VMess(t *testing.T) {
	vmessJSON := `{"v":"2","ps":"US-VMess","add":"us.example.com","port":"443","id":"a1b2c3d4","aid":"0","net":"tcp","type":"none"}`
	vmessURI := "vmess://" + base64.StdEncoding.EncodeToString([]byte(vmessJSON))

	r, err := Parse("", vmessURI, "base64")
	if err != nil {
		t.Fatalf("Parse base64 vmess: %v", err)
	}
	if len(r.Lines) != 1 {
		t.Fatalf("expected 1 line, got %d", len(r.Lines))
	}
	assertLine(t, r.Lines[0], "US-VMess", config.LineTypeVMess, "us.example.com", 443)
}

func TestParseBase64AnyTLS(t *testing.T) {
	uri := "anytls://secret%3Avalue@anytls.example.com:443" +
		"?sni=edge.example.com&insecure=1&client-fingerprint=chrome" +
		"&idle-session-check-interval=30&idle-session-timeout=30" +
		"&min-idle-session=0&alpn=h2&udp=true&tfo=false#SG-AnyTLS"

	r, err := Parse("", uri, "base64")
	if err != nil {
		t.Fatalf("Parse base64 AnyTLS: %v", err)
	}
	if len(r.Lines) != 1 {
		t.Fatalf("expected 1 line, got %d", len(r.Lines))
	}
	line := r.Lines[0]
	assertLine(t, line, "SG-AnyTLS", config.LineTypeAnyTLS, "anytls.example.com", 443)
	if line.AnyTLSPassword != "secret:value" {
		t.Fatalf("unexpected AnyTLS fields: %+v", line)
	}
	assertAnyTLSOptions(t, line)
}

func TestParseBase64AnyTLSIPv6AndDefaultSNI(t *testing.T) {
	r, err := Parse(
		"",
		"anytls://secret@[2001:db8::1]:8443#IPv6-AnyTLS",
		"base64",
	)
	if err != nil {
		t.Fatalf("Parse IPv6 AnyTLS: %v", err)
	}
	if len(r.Lines) != 1 {
		t.Fatalf("expected 1 line, got %d", len(r.Lines))
	}
	line := r.Lines[0]
	assertLine(t, line, "IPv6-AnyTLS", config.LineTypeAnyTLS, "2001:db8::1", 8443)
	if line.AnyTLSSNI != "2001:db8::1" {
		t.Fatalf("AnyTLS SNI = %q, want IPv6 server fallback", line.AnyTLSSNI)
	}
}

func TestDetectFormat(t *testing.T) {
	tests := []struct {
		content string
		want    string
	}{
		{"proxies:\n  - name: foo", "clash"},
		{"[Proxy]\nfoo = ss, 1.2.3.4, 443", "surge"},
		{"c3M6Ly9...", "base64"},
	}
	for _, tt := range tests {
		got := detect(tt.content)
		if got != tt.want {
			t.Errorf("detect(%q...) = %q, want %q", tt.content[:20], got, tt.want)
		}
	}
}

func TestAnyTLSParsedFieldsSurviveJSONRoundTrip(t *testing.T) {
	line := config.Line{
		ID:                             "anytls",
		Name:                           "AnyTLS",
		Type:                           config.LineTypeAnyTLS,
		Enabled:                        true,
		AnyTLSServer:                   "anytls.example.com",
		AnyTLSPort:                     443,
		AnyTLSPassword:                 "secret",
		AnyTLSSNI:                      "edge.example.com",
		AnyTLSClientFingerprint:        "chrome",
		AnyTLSALPN:                     []string{"h2", "http/1.1"},
		AnyTLSIdleSessionCheckInterval: 30,
		AnyTLSIdleSessionTimeout:       45,
		AnyTLSMinIdleSession:           4,
		AllowInsecure:                  true,
		UDP:                            true,
	}
	data, err := json.Marshal(line)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{
		"anytls_client_fingerprint",
		"anytls_alpn",
		"anytls_idle_session_check_interval",
		"anytls_idle_session_timeout",
		"anytls_min_idle_session",
	} {
		if !strings.Contains(string(data), `"`+key+`"`) {
			t.Fatalf("persisted AnyTLS JSON is missing key %q: %s", key, data)
		}
	}
	var restored config.Line
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(restored, line) {
		t.Fatalf("AnyTLS JSON round-trip changed fields:\n got: %+v\nwant: %+v", restored, line)
	}
}

func TestClashAnyTLSRejectsOutOfBoundsOptions(t *testing.T) {
	base := map[string]interface{}{
		"name":     "AnyTLS",
		"type":     "anytls",
		"server":   "anytls.example.com",
		"port":     443,
		"password": "secret",
	}
	tests := []struct {
		name  string
		key   string
		value interface{}
	}{
		{name: "zero check interval", key: "idle-session-check-interval", value: 0},
		{name: "silently rewritten check interval", key: "idle-session-check-interval", value: 5},
		{name: "too large check interval", key: "idle-session-check-interval", value: 3601},
		{name: "zero idle timeout", key: "idle-session-timeout", value: 0},
		{name: "silently rewritten idle timeout", key: "idle-session-timeout", value: 5},
		{name: "too large idle timeout", key: "idle-session-timeout", value: 3601},
		{name: "negative idle sessions", key: "min-idle-session", value: -1},
		{name: "too many idle sessions", key: "min-idle-session", value: 65},
		{name: "unknown fingerprint", key: "client-fingerprint", value: "unknown-browser"},
		{name: "duplicate ALPN", key: "alpn", value: []interface{}{"h2", "h2"}},
		{name: "empty ALPN entry", key: "alpn", value: "h2,"},
		{name: "control character in ALPN", key: "alpn", value: []interface{}{"h2\n"}},
		{name: "control character in scalar ALPN", key: "alpn", value: "h2\n"},
		{name: "oversized ALPN", key: "alpn", value: []interface{}{strings.Repeat("a", 256)}},
		{name: "too many ALPN entries", key: "alpn", value: []interface{}{
			"a", "b", "c", "d", "e", "f", "g", "h", "i",
		}},
		{name: "malformed UDP flag", key: "udp", value: "sometimes"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			proxy := make(map[string]interface{}, len(base)+1)
			for key, value := range base {
				proxy[key] = value
			}
			proxy[test.key] = test.value
			if line, ok := clashProxyToLine(proxy); ok {
				t.Fatalf("invalid AnyTLS option was accepted: %+v", line)
			}
		})
	}
}

func TestAnyTLSNonClashParsersEnforceSharedBoundaries(t *testing.T) {
	surgeCases := []string{
		"Bad = anytls, anytls.example.com, 443, password=secret, idle-session-timeout=5",
		"Bad = anytls, anytls.example.com, 443, password=secret, alpn=h2,h2",
		"Bad = anytls, anytls.example.com, 443, password=secret, alpn=h2,",
		"Bad = anytls, anytls.example.com, 443, password=secret, client-fingerprint=unknown",
	}
	for _, line := range surgeCases {
		if parsed, ok := surgeLineToLine(line); ok {
			t.Fatalf("invalid Surge AnyTLS options were accepted: %+v", parsed)
		}
	}

	base64Cases := []string{
		"anytls://secret@anytls.example.com:443?idle-session-check-interval=5",
		"anytls://secret@anytls.example.com:443?alpn=h2%0A",
		"anytls://secret@anytls.example.com:443?alpn=h2%2C",
		"anytls://secret@anytls.example.com:443?client-fingerprint=unknown",
	}
	for _, uri := range base64Cases {
		if parsed, ok := parseAnyTLS(uri); ok {
			t.Fatalf("invalid URI AnyTLS options were accepted: %+v", parsed)
		}
	}
}

func TestClashAnyTLSAcceptsDocumentedBoundsAndCustomALPN(t *testing.T) {
	line, ok := clashProxyToLine(map[string]interface{}{
		"name":                        "AnyTLS",
		"type":                        "anytls",
		"server":                      "anytls.example.com",
		"port":                        443,
		"password":                    "secret",
		"client-fingerprint":          "CHROME",
		"idle-session-check-interval": 6,
		"idle-session-timeout":        3600,
		"min-idle-session":            64,
		"alpn":                        []interface{}{"custom-protocol"},
	})
	if !ok {
		t.Fatal("valid AnyTLS boundary values were rejected")
	}
	if line.AnyTLSClientFingerprint != "chrome" ||
		line.AnyTLSIdleSessionCheckInterval != 6 ||
		line.AnyTLSIdleSessionTimeout != 3600 ||
		line.AnyTLSMinIdleSession != 64 ||
		!reflect.DeepEqual(line.AnyTLSALPN, []string{"custom-protocol"}) {
		t.Fatalf("AnyTLS boundary fields changed during import: %+v", line)
	}
}

func TestClashAnyTLSPreservesTFOForRuntimeRejection(t *testing.T) {
	line, ok := clashProxyToLine(map[string]interface{}{
		"name":     "AnyTLS",
		"type":     "anytls",
		"server":   "anytls.example.com",
		"port":     443,
		"password": "secret",
		"tfo":      true,
	})
	if !ok || !line.TFO {
		t.Fatalf("AnyTLS tfo=true was not preserved for fail-closed validation: %+v", line)
	}
	if config.LineHasUsableOutbound(&line) {
		t.Fatal("AnyTLS tfo=true must remain unavailable to the runtime")
	}
}

func assertAnyTLSOptions(t *testing.T, line config.Line) {
	t.Helper()
	if line.AnyTLSSNI != "edge.example.com" ||
		line.AnyTLSClientFingerprint != "chrome" ||
		!reflect.DeepEqual(line.AnyTLSALPN, []string{"h2"}) ||
		line.AnyTLSIdleSessionCheckInterval != 30 ||
		line.AnyTLSIdleSessionTimeout != 30 ||
		line.AnyTLSMinIdleSession != 0 ||
		!line.AllowInsecure ||
		!line.UDP ||
		line.TFO {
		t.Fatalf("AnyTLS fields were not preserved: %+v", line)
	}
}

func assertLine(t *testing.T, line config.Line, name string, typ config.LineType, server string, portNum int) {
	t.Helper()
	if line.Name != name {
		t.Errorf("line name = %q, want %q", line.Name, name)
	}
	if line.Type != typ {
		t.Errorf("line %s type = %q, want %q", name, line.Type, typ)
	}
	var gotServer string
	var gotPort int
	switch typ {
	case config.LineTypeShadowsocks:
		gotServer = line.SSServer
		gotPort = line.SSPort
	case config.LineTypeVMess:
		gotServer = line.VMessServer
		gotPort = line.VMessPort
	case config.LineTypeTrojan:
		gotServer = line.TrojanServer
		gotPort = line.TrojanPort
	case config.LineTypeAnyTLS:
		gotServer = line.AnyTLSServer
		gotPort = line.AnyTLSPort
	}

	if gotServer != server {
		t.Errorf("line %s server = %q, want %q", name, gotServer, server)
	}
	if gotPort != portNum {
		t.Errorf("line %s port = %d, want %d", name, gotPort, portNum)
	}
}

func TestProviderDownloadWindowNoticeIsNotReportedAsMissingNodes(t *testing.T) {
	_, err := Parse("", "请登录系统网站后台，或开启订阅获取。每次有效 10 分钟。token=must-not-leak", "auto")
	if err == nil || !strings.Contains(err.Error(), "订阅下载权限") || strings.Contains(err.Error(), "must-not-leak") {
		t.Fatalf("unexpected provider notice handling: %v", err)
	}
}

func TestNormalizeSSPluginBooleanOptions(t *testing.T) {
	name, options, ok := normalizeSSPlugin("v2ray-plugin", map[string]interface{}{"mux": false, "tls": false})
	if !ok || name != "v2ray-plugin" || options != "mux=0" {
		t.Fatalf("false options = %q %q %v", name, options, ok)
	}
	_, options, ok = normalizeSSPlugin("v2ray-plugin", map[string]interface{}{"mux": true, "tls": true})
	if !ok || options != "mux=1;tls=true" {
		t.Fatalf("true options = %q %v", options, ok)
	}
}

func TestParseV2RayPluginQUICAsUnsupported(t *testing.T) {
	for _, test := range []struct {
		format      string
		warningName string
		content     string
	}{
		{"clash", "quic", `proxies:
  - {name: quic, type: ss, server: ss.example, port: 443, cipher: aes-128-gcm, password: fixture, plugin: v2ray-plugin, plugin-opts: {mode: quic}}
  - {name: websocket, type: ss, server: ss.example, port: 443, cipher: aes-128-gcm, password: fixture, plugin: v2ray-plugin, plugin-opts: {mode: websocket}}
`},
		{"surge", "line 1", `[Proxy]
quic = ss, ss.example, 443, encrypt-method=aes-128-gcm, password=fixture, plugin=v2ray-plugin, plugin-opts=mode=quic
websocket = ss, ss.example, 443, encrypt-method=aes-128-gcm, password=fixture, plugin=v2ray-plugin, plugin-opts=mode=websocket
`},
	} {
		t.Run(test.format, func(t *testing.T) {
			result, err := Parse("", test.content, test.format)
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Lines) != 1 || result.Lines[0].Name != "websocket" {
				t.Fatalf("expected only the WebSocket node, got %d lines", len(result.Lines))
			}
			if len(result.ImportWarnings) != 1 || result.ImportWarnings[0].Type != "UNSUPPORTED-NODE" || result.ImportWarnings[0].Value != test.warningName {
				t.Fatalf("expected an unsupported-node warning for QUIC, got %+v", result.ImportWarnings)
			}
		})
	}
}

func TestNormalizeSSPluginStringOptions(t *testing.T) {
	const raw = `path=/a\;b\\c?token\=fixture&x\=1;tls`
	_, got, ok := normalizeSSPlugin("v2ray-plugin", raw)
	if !ok || got != `path=/a\;b\\c?token\=fixture&x\=1;tls=true` {
		t.Fatalf("plugin options escaped more than once: %q", got)
	}
	if _, got, ok := normalizeSSPlugin("v2ray-plugin", map[string]interface{}{"tls": false}); !ok || got != "" {
		t.Fatal("tls=false should use the plugin defaults")
	}
	for _, raw := range []interface{}{
		`host=cdn.example;cert=fixture`, `host=cdn.example;password=fixture`, `mode=invalid`,
		`mux=0;mux=1`, `path=/socket\`, map[string]interface{}{"password": "fixture"},
		map[string]interface{}{"path": map[string]interface{}{"token": "fixture"}},
	} {
		if _, _, ok := normalizeSSPlugin("v2ray-plugin", raw); ok {
			t.Fatalf("unsafe or invalid options accepted: %v", raw)
		}
	}
}
