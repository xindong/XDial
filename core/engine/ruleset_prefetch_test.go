package engine

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kafeifei/xdial/core/config"
	"github.com/sagernet/sing-box/common/srs"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/option"
)

func srsPayload() []byte {
	var compat option.PlainRuleSetCompat
	if err := json.Unmarshal([]byte(`{"version":1,"rules":[{"domain_suffix":["example.com"]}]}`), &compat); err != nil {
		panic(err)
	}
	plain, err := compat.Upgrade()
	if err != nil {
		panic(err)
	}
	var output bytes.Buffer
	if err := srs.Write(&output, plain, C.RuleSetVersionCurrent); err != nil {
		panic(err)
	}
	return output.Bytes()
}

func jsonRuleSetPayload() []byte {
	return []byte(`{"version":1,"rules":[{"domain_suffix":["example.com"]}]}`)
}

func oversizedSRSRuleCountPayload(t *testing.T) []byte {
	t.Helper()
	var output bytes.Buffer
	output.Write([]byte{'S', 'R', 'S', C.RuleSetVersionCurrent})
	compressWriter := zlib.NewWriter(&output)
	// WriteUvarint is deliberately avoided here so the malformed count is
	// explicit and cannot depend on the parser's integer width.
	var payload bytes.Buffer
	payload.WriteByte(0x80)
	for i := 0; i < 8; i++ {
		payload.WriteByte(0xff)
	}
	payload.WriteByte(0x01)
	if _, err := compressWriter.Write(payload.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := compressWriter.Close(); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

// remotePolicyProfile 构造 URL 远程策略规则绑定到指定线路的场景。
func remotePolicyProfile(url string, line config.Line, binding config.RuleBinding) *config.Profile {
	binding.RuleSetID = "remote-policy"
	return &config.Profile{
		Lines: []config.Line{line},
		RuleSets: []config.RuleSet{{
			ID: "remote-policy", Name: "远程策略", Type: config.RuleSetTypeURL, Enabled: true, URL: url, FetchLineID: binding.LineID,
		}},
		Scenarios: []config.Scenario{{
			ID: "m", Bindings: []config.RuleBinding{binding}, DefaultLineID: "direct",
		}},
		ActiveScenarioID: "m",
	}
}

func directRuleSetLine() config.Line {
	return config.Line{ID: "direct", Type: config.LineTypeDirect, Enabled: true}
}

func prepareForTest(t *testing.T, profile *config.Profile, dir string) (*config.Profile, []string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	prepared, problems, err := prepareRuleSets(ctx, profile, dir, newRuleSetFetcher(nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	return prepared, problems
}

func prepareForTestResult(t *testing.T, profile *config.Profile, dir string) (*config.Profile, []string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return prepareRuleSets(ctx, profile, dir, newRuleSetFetcher(nil, nil))
}

func prepareForTestWithFetcher(t *testing.T, profile *config.Profile, dir string, fetcher *ruleSetFetcher) (*config.Profile, []string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	prepared, problems, err := prepareRuleSets(ctx, profile, dir, fetcher)
	if err != nil {
		t.Fatal(err)
	}
	return prepared, problems
}

// 绑到 direct 的规则集描述的往往正是 Underlay 取不到的内容；为避免 sing-box
// 首次下载失败导致整个启动失败，daemon 先抓成本地文件。
func TestPrepareRuleSetsMaterializesDirectBoundSet(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(srsPayload())
	}))
	defer server.Close()

	profile := remotePolicyProfile(server.URL+"/remote-policy.srs", directRuleSetLine(), config.RuleBinding{LineID: "direct"})
	dir := t.TempDir()
	prepared, problems := prepareForTest(t, profile, dir)
	if len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}

	localURL := prepared.RuleSets[0].URL
	if !strings.HasPrefix(localURL, "file://") {
		t.Fatalf("rule set was not materialized: %s", localURL)
	}
	if prepared.RuleSets[0].Format != "binary" {
		t.Fatalf("format = %q, want binary", prepared.RuleSets[0].Format)
	}
	content, err := os.ReadFile(strings.TrimPrefix(localURL, "file://"))
	if err != nil {
		t.Fatalf("read cached rule set: %v", err)
	}
	if string(content) != string(srsPayload()) {
		t.Fatalf("cached content mismatch")
	}
	// 调用方持有的 profile 必须原样不动。
	if profile.RuleSets[0].URL != server.URL+"/remote-policy.srs" {
		t.Fatalf("caller profile was mutated: %s", profile.RuleSets[0].URL)
	}
}

func TestStrictRuleSetFetcherRejectsPlainHTTP(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(srsPayload())
	}))
	defer server.Close()
	profile := remotePolicyProfile(server.URL+"/remote-policy.srs", directRuleSetLine(), config.RuleBinding{LineID: "direct"})
	_, _, _, err := prepareRuleSetsWithRefresh(context.Background(), profile, t.TempDir(), newStrictRuleSetFetcher(nil, nil))
	if err == nil || !strings.Contains(err.Error(), "HTTPS") {
		t.Fatalf("strict prefetch error = %v, want HTTPS rejection", err)
	}
}

func TestPrepareRuleSetsUsesFetchLineInsteadOfTrafficBinding(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(srsPayload())
	}))
	defer server.Close()

	var directHits, vpnHits atomic.Int32
	recordingTransport := func(hits *atomic.Int32) http.RoundTripper {
		return roundTripFunc(func(req *http.Request) (*http.Response, error) {
			hits.Add(1)
			return http.DefaultTransport.RoundTrip(req)
		})
	}
	fetcher := &ruleSetFetcher{
		direct: &http.Client{Transport: recordingTransport(&directHits)},
		vpn:    &http.Client{Transport: recordingTransport(&vpnHits)},
	}
	profile := remotePolicyProfile(
		server.URL+"/remote-policy.srs",
		config.Line{ID: "vpn", Type: config.LineTypeVPN, Enabled: true},
		config.RuleBinding{LineID: "vpn"},
	)
	profile.Lines = append(profile.Lines, directRuleSetLine())
	profile.RuleSets[0].FetchLineID = "direct"

	prepared, problems := prepareForTestWithFetcher(t, profile, t.TempDir(), fetcher)
	if len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	if !strings.HasPrefix(prepared.RuleSets[0].URL, "file://") {
		t.Fatalf("rule set was not materialized: %s", prepared.RuleSets[0].URL)
	}
	if directHits.Load() != 1 || vpnHits.Load() != 0 {
		t.Fatalf("fetch hits = direct:%d vpn:%d, want direct:1 vpn:0", directHits.Load(), vpnHits.Load())
	}
}

func TestGeneratedConfigIncludesProxyFetchLineOutbound(t *testing.T) {
	profile := remotePolicyProfile(
		"https://rules.example.invalid/remote-policy.srs",
		directRuleSetLine(),
		config.RuleBinding{LineID: "direct"},
	)
	profile.RuleSets[0].FetchLineID = "proxy"
	profile.Lines = append(profile.Lines, config.Line{
		ID: "proxy", Type: config.LineTypeTrojan, Enabled: true,
		TrojanServer: "proxy.example.invalid", TrojanPort: 443,
		TrojanPassword: "fixture", TrojanSNI: "proxy.example.invalid",
	})

	data, err := config.GenerateSingBoxDesktop(profile, 0, "", t.TempDir(), nil, "en0")
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	var generated struct {
		Outbounds []map[string]interface{} `json:"outbounds"`
	}
	if err := json.Unmarshal(data, &generated); err != nil {
		t.Fatal(err)
	}
	for _, outbound := range generated.Outbounds {
		if outbound["type"] == "trojan" {
			return
		}
	}
	t.Fatalf("fetch-only proxy outbound missing from generated config: %s", data)
}

func TestGeneratedConfigIncludesAuthenticatedRuleSetRefreshRoute(t *testing.T) {
	profile := remotePolicyProfile(
		"https://rules.example.invalid/remote-policy.srs",
		directRuleSetLine(),
		config.RuleBinding{LineID: "direct"},
	)
	profile.RuleSets[0].FetchLineID = "proxy"
	profile.Lines = append(profile.Lines, config.Line{
		ID: "proxy", Type: config.LineTypeTrojan, Enabled: true,
		TrojanServer: "proxy.example.invalid", TrojanPort: 443,
		TrojanPassword: "fixture", TrojanSNI: "proxy.example.invalid",
	})
	data, err := config.GenerateSingBoxDesktopWithRefresh(profile, 0, "", t.TempDir(), nil, "en0", []config.RuleSetRefreshRoute{{
		Username: "refresh-user", Password: "refresh-pass", LineID: "proxy", Port: 29877,
	}})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	var generated struct {
		Inbounds []map[string]interface{} `json:"inbounds"`
		Route    struct {
			Rules []map[string]interface{} `json:"rules"`
		} `json:"route"`
	}
	if err := json.Unmarshal(data, &generated); err != nil {
		t.Fatal(err)
	}
	var foundInbound, foundRule bool
	for _, inbound := range generated.Inbounds {
		if inbound["tag"] != "xdial-rule-set-refresh-in" {
			continue
		}
		foundInbound = true
		if inbound["listen"] != "127.0.0.1" || inbound["listen_port"] != float64(29877) {
			t.Fatalf("refresh inbound = %v", inbound)
		}
		users, ok := inbound["users"].([]interface{})
		if !ok || len(users) != 1 || users[0].(map[string]interface{})["username"] != "refresh-user" {
			t.Fatalf("refresh users = %v", inbound["users"])
		}
	}
	for _, rule := range generated.Route.Rules {
		if rule["inbound"] == nil {
			continue
		}
		users, ok := rule["auth_user"].([]interface{})
		if ok && len(users) == 1 && users[0] == "refresh-user" {
			foundRule = true
			if rule["outbound"] == nil {
				t.Fatalf("refresh route has no outbound: %v", rule)
			}
		}
	}
	if !foundInbound || !foundRule {
		t.Fatalf("refresh config missing inbound=%v route=%v: %s", foundInbound, foundRule, data)
	}
}

func TestVPNBackgroundRefreshUsesTunnelFetcher(t *testing.T) {
	var vpnHits atomic.Int32
	fetcher := &ruleSetFetcher{
		vpn: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			vpnHits.Add(1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewReader(srsPayload())),
				Header:     make(http.Header),
				Request:    req,
			}, nil
		})},
		vpnLineID: "vpn-a",
	}
	task := ruleSetRefreshTask{
		ruleSetID: "remote-policy", url: "https://rules.example.invalid/remote-policy.srs",
		format: "binary", localPath: filepath.Join(t.TempDir(), "remote-policy.srs"),
		fetchLineID: "vpn-a", viaVPN: true,
	}
	engine := &Engine{}
	if err := engine.refreshRuleSet(context.Background(), 0, task, ruleSetRefreshCredential{}, fetcher); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if vpnHits.Load() != 1 {
		t.Fatalf("tunnel fetch hits = %d, want 1", vpnHits.Load())
	}
	_, routes, _, err := buildRuleSetRefreshRoutes([]ruleSetRefreshTask{task})
	if err != nil {
		t.Fatal(err)
	}
	if len(routes) != 0 {
		t.Fatalf("VPN refresh routes = %+v, want no loopback SOCKS route", routes)
	}
}

func TestRuleSetRefreshRejectsInsecureOrCredentialURLs(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		t.Fatalf("insecure URL reached transport: %s", req.URL)
		return nil, nil
	})}
	for _, rawURL := range []string{
		"http://rules.example.invalid/rules.srs",
		"https://user:token@rules.example.invalid/rules.srs?secret=fixture",
	} {
		if _, err := downloadRuleSetWithRefreshClient(context.Background(), client, rawURL); err == nil {
			t.Fatalf("URL was accepted: %s", rawURL)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// 生成器只认 file:// 才输出 type:local，这里把两步接起来验证真实产物。
func TestPreparedRuleSetGeneratesLocalResource(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(srsPayload())
	}))
	defer server.Close()

	profile := remotePolicyProfile(server.URL+"/remote-policy.srs", directRuleSetLine(), config.RuleBinding{LineID: "direct"})
	prepared, _ := prepareForTest(t, profile, t.TempDir())

	data, err := config.GenerateSingBoxDesktop(prepared, 0, "", t.TempDir(), nil, "en0")
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	var cfg struct {
		Route struct {
			RuleSet []map[string]interface{} `json:"rule_set"`
		} `json:"route"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(cfg.Route.RuleSet) != 1 {
		t.Fatalf("rule_set = %v", cfg.Route.RuleSet)
	}
	set := cfg.Route.RuleSet[0]
	if set["type"] != "local" {
		t.Fatalf("type = %v, want local (remote download would FATAL on first start)", set["type"])
	}
	if _, ok := set["download_detour"]; ok {
		t.Fatalf("local rule set must not carry download_detour: %v", set)
	}
	if path, _ := set["path"].(string); path == "" {
		t.Fatalf("missing path: %v", set)
	}
}

// 抓不到且没有旧缓存：中止连接，避免规则流量退回默认出口。
func TestPrepareRuleSetsFailsClosedWithoutCache(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer server.Close()

	profile := remotePolicyProfile(server.URL+"/remote-policy.srs", directRuleSetLine(), config.RuleBinding{LineID: "direct"})
	prepared, problems, err := prepareForTestResult(t, profile, t.TempDir())
	if err == nil {
		t.Fatal("expected startup failure when remote rule set has no cache")
	}
	if len(problems) != 0 {
		t.Fatalf("problems = %v, want no soft failures", problems)
	}
	if !prepared.RuleSets[0].Enabled {
		t.Fatalf("failed rule set must remain enabled in the caller-facing preparation result")
	}
	if !profile.RuleSets[0].Enabled {
		t.Fatalf("caller profile was mutated")
	}
}

// HTTP 200 但内容是错误页/登录门户：落盘同样会让 sing-box 启动期解析失败，
// 必须在写入前挡掉。
func TestPrepareRuleSetsRejectsNonRuleSetContent(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("<html>captive portal</html>"))
	}))
	defer server.Close()

	dir := t.TempDir()
	profile := remotePolicyProfile(server.URL+"/remote-policy.srs", directRuleSetLine(), config.RuleBinding{LineID: "direct"})
	_, problems, err := prepareForTestResult(t, profile, dir)
	if err == nil {
		t.Fatalf("garbage content should abort startup, problems=%v", problems)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("garbage must not be cached: %v", entries)
	}
}

func TestPrepareRuleSetsKeepsGoodCacheWhenDownloadedContentIsInvalid(t *testing.T) {
	cases := []struct {
		name string
		path string
		body []byte
	}{
		{name: "rate limited JSON", path: "/remote-policy.json", body: []byte(`{"error":"rate limited"}`)},
		{name: "truncated SRS", path: "/remote-policy.srs", body: append([]byte(nil), srsPayload()[:6]...)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write(tc.body)
			}))
			defer server.Close()

			dir := t.TempDir()
			profile := remotePolicyProfile(server.URL+tc.path, directRuleSetLine(), config.RuleBinding{LineID: "direct"})
			cachePath := ruleSetCachePath(dir, &profile.RuleSets[0], ruleSetFormat(&profile.RuleSets[0]))
			good := srsPayload()
			if strings.HasSuffix(tc.path, ".json") {
				good = jsonRuleSetPayload()
			}
			if err := os.WriteFile(cachePath, good, 0o600); err != nil {
				t.Fatal(err)
			}
			old := time.Now().Add(-72 * time.Hour)
			if err := os.Chtimes(cachePath, old, old); err != nil {
				t.Fatal(err)
			}

			prepared, problems := prepareForTest(t, profile, dir)
			if len(problems) != 0 {
				t.Fatalf("invalid download should use stale cache: %v", problems)
			}
			got, err := os.ReadFile(strings.TrimPrefix(prepared.RuleSets[0].URL, "file://"))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, good) {
				t.Fatal("invalid downloaded content replaced the good cache")
			}
		})
	}
}

func TestPrepareRuleSetsRejectsOversizedBinaryRuleCount(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(oversizedSRSRuleCountPayload(t))
	}))
	defer server.Close()

	profile := remotePolicyProfile(server.URL+"/remote-policy.srs", directRuleSetLine(), config.RuleBinding{LineID: "direct"})
	prepared, problems, err := prepareForTestResult(t, profile, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "规则数量超过") {
		t.Fatalf("oversized binary rule count should abort startup, err=%v", err)
	}
	if len(problems) != 0 {
		t.Fatalf("problems = %v, want no soft failures", problems)
	}
	if !prepared.RuleSets[0].Enabled {
		t.Fatal("failed rule set must remain enabled in the preparation result")
	}
	if !profile.RuleSets[0].Enabled {
		t.Fatal("caller profile was mutated")
	}
}

// 下载失败但有旧缓存：宁可用过期的远程规则，也不让整条规则失效。
func TestPrepareRuleSetsFallsBackToStaleCache(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusBadGateway)
	}))
	defer server.Close()

	dir := t.TempDir()
	profile := remotePolicyProfile(server.URL+"/remote-policy.srs", directRuleSetLine(), config.RuleBinding{LineID: "direct"})
	stalePath := ruleSetCachePath(dir, &profile.RuleSets[0], "binary")
	if err := os.WriteFile(stalePath, srsPayload(), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-72 * time.Hour)
	if err := os.Chtimes(stalePath, old, old); err != nil {
		t.Fatal(err)
	}

	prepared, problems := prepareForTest(t, profile, dir)
	if len(problems) != 0 {
		t.Fatalf("stale cache should keep the rule usable: %v", problems)
	}
	if prepared.RuleSets[0].URL != "file://"+stalePath {
		t.Fatalf("url = %s, want stale cache", prepared.RuleSets[0].URL)
	}
}

func TestPrepareRuleSetsSeedsCacheWhenProxyFetchLineChanges(t *testing.T) {
	for _, fresh := range []bool{true, false} {
		t.Run(map[bool]string{true: "fresh", false: "stale"}[fresh], func(t *testing.T) {
			dir := t.TempDir()
			profile := remotePolicyProfile(
				"https://offline.example.invalid/rules.srs",
				config.Line{ID: "proxy", Type: config.LineTypeTrojan, Enabled: true},
				config.RuleBinding{LineID: "proxy"},
			)
			cachePath := ruleSetCachePath(dir, &profile.RuleSets[0], "binary")
			if err := os.WriteFile(cachePath, srsPayload(), 0o600); err != nil {
				t.Fatal(err)
			}
			if !fresh {
				old := time.Now().Add(-72 * time.Hour)
				if err := os.Chtimes(cachePath, old, old); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			prepared, problems, refreshTasks, err := prepareRuleSetsWithRefresh(ctx, profile, dir, newRuleSetFetcher(nil, nil))
			cancel()
			if err != nil {
				t.Fatalf("prepare: %v", err)
			}
			if len(problems) != 0 {
				t.Fatalf("problems = %v", problems)
			}
			if prepared.RuleSets[0].URL != "file://"+cachePath {
				t.Fatalf("cached rule set was discarded: %s", prepared.RuleSets[0].URL)
			}
			if fresh && len(refreshTasks) != 0 {
				t.Fatalf("fresh cache scheduled refresh: %+v", refreshTasks)
			}
			if !fresh {
				if len(refreshTasks) != 1 {
					t.Fatalf("stale cache refresh tasks = %d, want 1", len(refreshTasks))
				}
				if refreshTasks[0].url != profile.RuleSets[0].URL || refreshTasks[0].localPath != cachePath {
					t.Fatalf("refresh task = %+v", refreshTasks[0])
				}
			}
		})
	}
}

func TestPrepareRuleSetsDoesNotRefreshVPNCacheThroughAnotherTunnel(t *testing.T) {
	dir := t.TempDir()
	profile := &config.Profile{
		Lines: []config.Line{
			directRuleSetLine(),
			{ID: "vpn-a", Type: config.LineTypeVPN, Enabled: true},
			{ID: "vpn-b", Type: config.LineTypeVPN, Enabled: true},
		},
		RuleSets: []config.RuleSet{{
			ID: "remote-policy", Name: "远程策略", Type: config.RuleSetTypeURL, Enabled: true,
			URL: "https://rules.example.invalid/remote-policy.srs", FetchLineID: "vpn-b",
		}},
		Scenarios: []config.Scenario{{
			ID: "m", Bindings: []config.RuleBinding{{RuleSetID: "remote-policy", LineID: "direct"}}, DefaultLineID: "direct",
		}},
		ActiveScenarioID: "m",
	}
	cachePath := ruleSetCachePath(dir, &profile.RuleSets[0], "binary")
	if err := os.WriteFile(cachePath, srsPayload(), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-72 * time.Hour)
	if err := os.Chtimes(cachePath, old, old); err != nil {
		t.Fatal(err)
	}
	fetcher := newRuleSetFetcher(nil, nil)
	fetcher.vpnLineID = "vpn-a"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	prepared, problems, refreshTasks, err := prepareRuleSetsWithRefresh(ctx, profile, dir, fetcher)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if len(problems) != 0 {
		t.Fatalf("problems = %v", problems)
	}
	if prepared.RuleSets[0].URL != "file://"+cachePath {
		t.Fatalf("url = %s, want stale cache", prepared.RuleSets[0].URL)
	}
	if len(refreshTasks) != 0 {
		t.Fatalf("refresh tasks = %+v, want none for a different active VPN tunnel", refreshTasks)
	}
}

// 缓存够新时一个网络请求都不该发：连接路径上不做无谓等待。
func TestPrepareRuleSetsReusesFreshCache(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Write(srsPayload())
	}))
	defer server.Close()

	dir := t.TempDir()
	profile := remotePolicyProfile(server.URL+"/remote-policy.srs", directRuleSetLine(), config.RuleBinding{LineID: "direct"})
	if _, problems := prepareForTest(t, profile, dir); len(problems) != 0 {
		t.Fatalf("first pass failed: %v", problems)
	}
	if _, problems := prepareForTest(t, profile, dir); len(problems) != 0 {
		t.Fatalf("second pass failed: %v", problems)
	}
	if hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1 (fresh cache must skip the network)", hits.Load())
	}
}

// 绑在代理线路上的规则集由 sing-box 自己下（download_detour 那条路是通的），
// daemon 不插手。
func TestPrepareRuleSetsSkipsProxyBoundSets(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Write(srsPayload())
	}))
	defer server.Close()

	cases := []struct {
		name    string
		line    config.Line
		binding config.RuleBinding
	}{
		{
			name:    "shadowsocks line",
			line:    config.Line{ID: "ss", Type: config.LineTypeShadowsocks, Enabled: true},
			binding: config.RuleBinding{LineID: "ss"},
		},
		{
			name:    "anytls line",
			line:    config.Line{ID: "anytls", Type: config.LineTypeAnyTLS, Enabled: true},
			binding: config.RuleBinding{LineID: "anytls"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			profile := remotePolicyProfile(server.URL+"/remote-policy.srs", tc.line, tc.binding)
			prepared, problems := prepareForTest(t, profile, t.TempDir())
			if len(problems) != 0 {
				t.Fatalf("problems = %v", problems)
			}
			if prepared.RuleSets[0].URL != server.URL+"/remote-policy.srs" {
				t.Fatalf("url = %s, want untouched remote URL", prepared.RuleSets[0].URL)
			}
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("hits = %d, want 0", hits.Load())
	}
}

func TestRuleSetPrefetchRecognizesSelectorFetchLine(t *testing.T) {
	profile := remotePolicyProfile(
		"https://rules.example.invalid/remote-policy.srs",
		config.Line{ID: "group", Type: config.LineTypeSelector, Enabled: true, GroupMembers: []string{"direct", "proxy"}, GroupDefault: "proxy"},
		config.RuleBinding{LineID: "direct"},
	)
	profile.Lines = append(profile.Lines, config.Line{
		ID: "proxy", Type: config.LineTypeTrojan, Enabled: true,
		TrojanServer: "proxy.example.invalid", TrojanPort: 443,
		TrojanPassword: "fixture", TrojanSNI: "proxy.example.invalid",
	})
	profile.RuleSets[0].FetchLineID = "group"
	targets := ruleSetPrefetchTargets(profile, profile.ActiveScenario())
	if len(targets) != 1 || !targets[0].singBoxManaged || targets[0].fetchLineID != "proxy" {
		t.Fatalf("selector fetch target = %+v, want selected proxy member", targets)
	}
	profile.FindLine("group").GroupDefault = "direct"
	profile.Lines = append(profile.Lines, directRuleSetLine())
	targets = ruleSetPrefetchTargets(profile, profile.ActiveScenario())
	if len(targets) != 1 || targets[0].singBoxManaged || targets[0].fetchLineID != "direct" {
		t.Fatalf("direct-selected fetch target = %+v, want direct prefetch", targets)
	}
	profile.FindLine("group").GroupDefault = ""
	profile.Lines = []config.Line{*profile.FindLine("group"), *profile.FindLine("proxy")}
	targets = ruleSetPrefetchTargets(profile, profile.ActiveScenario())
	if len(targets) != 1 || targets[0].singBoxManaged || targets[0].fetchLineID != "direct" {
		t.Fatalf("selector without default = %+v, want built-in direct member", targets)
	}
}

func TestPrepareRuleSetsDoesNotSkipSubscriptionBindingWithDirectFetch(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Write(srsPayload())
	}))
	defer server.Close()

	profile := remotePolicyProfile(
		server.URL+"/remote-policy.srs",
		directRuleSetLine(),
		config.RuleBinding{SubscriptionID: "sub"},
	)
	prepared, problems := prepareForTest(t, profile, t.TempDir())
	if len(problems) != 0 {
		t.Fatalf("problems = %v", problems)
	}
	if hits.Load() != 1 {
		t.Fatalf("direct fetch hits = %d, want 1", hits.Load())
	}
	if !strings.HasPrefix(prepared.RuleSets[0].URL, "file://") {
		t.Fatalf("rule set was not materialized: %s", prepared.RuleSets[0].URL)
	}
}

func TestPrepareRuleSetsNeverFallsBackToDirectForTailscaleFetch(t *testing.T) {
	var directHits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		directHits.Add(1)
		w.Write(srsPayload())
	}))
	defer server.Close()

	profile := remotePolicyProfile(
		server.URL+"/remote-policy.srs",
		config.Line{ID: "ts", Type: config.LineTypeTailscale, Enabled: true},
		config.RuleBinding{LineID: "direct"},
	)
	profile.RuleSets[0].FetchLineID = "ts"
	_, _, err := prepareForTestResult(t, profile, t.TempDir())
	if err == nil {
		t.Fatal("expected unsupported Tailscale acquisition to fail closed")
	}
	if directHits.Load() != 0 {
		t.Fatalf("direct fetch hits = %d, want 0", directHits.Load())
	}
}

// 绑到 VPN 线路但隧道不可用（fetcher 没有桥）时不能悄悄退回启动前 Underlay：
// Direct 正是不可达的受限路径，而且用户要的是“经隧道取”。
func TestPrepareRuleSetsVPNBoundRequiresBridge(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Write(srsPayload())
	}))
	defer server.Close()

	profile := remotePolicyProfile(
		server.URL+"/remote-policy.srs",
		config.Line{ID: "vpn", Type: config.LineTypeVPN, Enabled: true, VPNServer: "vpn.example.com"},
		config.RuleBinding{LineID: "vpn"},
	)
	_, problems, err := prepareForTestResult(t, profile, t.TempDir())
	if err == nil {
		t.Fatalf("expected startup failure when VPN-bound rule set has no tunnel")
	}
	if len(problems) != 0 {
		t.Fatalf("problems = %v, want no soft failures", problems)
	}
	if hits.Load() != 0 {
		t.Fatalf("hits = %d, want 0 (must not fall back to the direct path)", hits.Load())
	}
}

// 受限路径场景的形状：远程策略规则绑在 AnyConnect 线路上。下载要经隧道，而且域名
// 必须由企业 DNS（TCP 53）解析后按 IPv4 拨出去——这正是 sing-box 的 vpn outbound
// 做不到、只能由 daemon 代抓的部分。
func TestPrepareRuleSetsFetchesVPNBoundSetThroughTunnel(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(srsPayload())
	}))
	defer server.Close()
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}

	dnsAddr := startFakeEnterpriseDNS(t, net.ParseIP("127.0.0.1"))
	var mu sync.Mutex
	var dialed []string
	dial := func(ctx context.Context, addr string) (net.Conn, error) {
		mu.Lock()
		dialed = append(dialed, addr)
		mu.Unlock()
		return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	}
	fetcher := &ruleSetFetcher{
		direct: &http.Client{Transport: &http.Transport{
			DialContext: func(context.Context, string, string) (net.Conn, error) {
				return nil, errors.New("VPN 绑定的规则集不该走直连路径")
			},
		}},
		vpn:       &http.Client{Transport: newTunnelTransport(dial, dnsAddr)},
		vpnLineID: "vpn",
	}

	profile := remotePolicyProfile(
		"http://policy-source.test:"+parsed.Port()+"/remote-policy.srs",
		config.Line{ID: "vpn", Type: config.LineTypeVPN, Enabled: true, VPNServer: "vpn.example.com"},
		config.RuleBinding{LineID: "vpn"},
	)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	prepared, problems, err := prepareRuleSets(ctx, profile, t.TempDir(), fetcher)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if len(problems) != 0 {
		t.Fatalf("problems = %v", problems)
	}
	if !strings.HasPrefix(prepared.RuleSets[0].URL, "file://") {
		t.Fatalf("rule set was not materialized: %s", prepared.RuleSets[0].URL)
	}

	mu.Lock()
	defer mu.Unlock()
	want := []string{dnsAddr, "127.0.0.1:" + parsed.Port()}
	if len(dialed) != len(want) {
		t.Fatalf("tunnel dials = %v, want %v", dialed, want)
	}
	for i := range want {
		if dialed[i] != want[i] {
			t.Fatalf("tunnel dials = %v, want %v", dialed, want)
		}
	}
}

func TestTunnelTransportRejectsHostnameWithoutTunnelDNS(t *testing.T) {
	var dialed atomic.Int32
	transport := newTunnelTransport(func(context.Context, string) (net.Conn, error) {
		dialed.Add(1)
		return nil, errors.New("unexpected tunnel dial")
	}, "")
	conn, err := transport.DialContext(context.Background(), "tcp", "rules.example:443")
	if err == nil {
		conn.Close()
		t.Fatal("expected hostname resolution to fail without tunnel DNS")
	}
	if dialed.Load() != 0 {
		t.Fatalf("tunnel dial count = %d, want 0", dialed.Load())
	}
}

// startFakeEnterpriseDNS 起一个只会 DNS-over-TCP 的假企业 DNS：所有 A 查询都答
// 同一个地址。用它验证解析确实经隧道发出（而不是落到本机解析器）。
func startFakeEnterpriseDNS(t *testing.T, answer net.IP) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go serveFakeDNS(conn, answer)
		}
	}()
	return listener.Addr().String()
}

func serveFakeDNS(conn net.Conn, answer net.IP) {
	defer conn.Close()
	for {
		var length [2]byte
		if _, err := io.ReadFull(conn, length[:]); err != nil {
			return
		}
		query := make([]byte, int(length[0])<<8|int(length[1]))
		if _, err := io.ReadFull(conn, query); err != nil {
			return
		}
		response := buildFakeDNSResponse(query, answer)
		if response == nil {
			return
		}
		framed := append([]byte{byte(len(response) >> 8), byte(len(response))}, response...)
		if _, err := conn.Write(framed); err != nil {
			return
		}
	}
}

// buildFakeDNSResponse 原样回抄问题段，再补一条 A 记录（0xC00C 指回问题里的名字）。
func buildFakeDNSResponse(query []byte, answer net.IP) []byte {
	if len(query) < 12 {
		return nil
	}
	offset := 12
	for offset < len(query) && query[offset] != 0 {
		offset += int(query[offset]) + 1
	}
	offset += 5 // 根标签 0x00 + QTYPE + QCLASS
	if offset > len(query) {
		return nil
	}
	response := []byte{query[0], query[1], 0x81, 0x80, 0x00, 0x01, 0x00, 0x01, 0, 0, 0, 0}
	response = append(response, query[12:offset]...)
	response = append(response, 0xC0, 0x0C, 0x00, 0x01, 0x00, 0x01, 0, 0, 0, 60, 0x00, 0x04)
	return append(response, answer.To4()...)
}

func TestRuleSetFormatInference(t *testing.T) {
	cases := []struct {
		ruleSet config.RuleSet
		want    string
	}{
		{config.RuleSet{URL: "https://example.com/a.srs"}, "binary"},
		{config.RuleSet{URL: "https://example.com/a.json"}, "source"},
		{config.RuleSet{URL: "https://example.com/a.json?token=1"}, "source"},
		{config.RuleSet{URL: "https://example.com/a", Format: "json"}, "source"},
		{config.RuleSet{URL: "https://example.com/a", Format: "auto"}, "binary"},
	}
	for _, tc := range cases {
		if got := ruleSetFormat(&tc.ruleSet); got != tc.want {
			t.Errorf("ruleSetFormat(%+v) = %s, want %s", tc.ruleSet, got, tc.want)
		}
	}
}

func TestInvalidRuleSetCacheRequiresValidatedReplacement(t *testing.T) {
	valid := srsPayload()
	bad := valid[:len(valid)-1] // Keep the rule body, truncate the zlib checksum.
	for _, age := range []string{"fresh", "stale"} {
		for _, response := range []string{"valid", "invalid", "unavailable"} {
			t.Run(age+"/"+response, func(t *testing.T) {
				var hits atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					hits.Add(1)
					switch response {
					case "valid":
						w.Write(valid)
					case "invalid":
						w.Write([]byte("invalid replacement"))
					default:
						w.WriteHeader(http.StatusServiceUnavailable)
					}
				}))
				defer server.Close()
				p := remotePolicyProfile(server.URL+"/policy.srs", directRuleSetLine(), config.RuleBinding{LineID: "direct"})
				dir := t.TempDir()
				cache := ruleSetCachePath(dir, &p.RuleSets[0], "binary")
				if err := os.WriteFile(cache, bad, 0600); err != nil {
					t.Fatal(err)
				}
				if age == "stale" {
					expireRuleSetCache(t, cache)
				}
				prepared, _, err := prepareForTestResult(t, p, dir)
				if hits.Load() != 1 {
					t.Fatalf("bad cache must force a download, got %d", hits.Load())
				}
				got, readErr := os.ReadFile(cache)
				if readErr != nil {
					t.Fatal(readErr)
				}
				if response == "valid" {
					if err != nil || prepared.RuleSets[0].URL != "file://"+cache || !bytes.Equal(got, valid) {
						t.Fatalf("replacement failed: %v", err)
					}
				} else if err == nil || !strings.Contains(err.Error(), p.RuleSets[0].Name) || !bytes.Equal(got, bad) || prepared.RuleSets[0].URL != p.RuleSets[0].URL {
					t.Fatalf("invalid cache was reused, overwritten or misattributed: %v", err)
				}
			})
		}
	}
}

func expireRuleSetCache(t *testing.T, file string) {
	t.Helper()
	old := time.Now().Add(-2 * ruleSetCacheTTL)
	if err := os.Chtimes(file, old, old); err != nil {
		t.Fatal(err)
	}
}

func ruleFetchProxy(id string) config.Line {
	return config.Line{ID: id, Type: config.LineTypeTrojan, Enabled: true, TrojanServer: id + ".example", TrojanPort: 443, TrojanPassword: "fixture", TrojanSNI: id + ".example"}
}

func TestFetchOnlyTailscaleDoesNotBlockStartup(t *testing.T) {
	for _, mode := range []string{"cache-only", "with-cold-proxy"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			p := remotePolicyProfile("https://rules.example/ts.srs", directRuleSetLine(), config.RuleBinding{LineID: "direct"})
			p.Lines = append(p.Lines, config.Line{ID: "ts", Type: config.LineTypeTailscale, Enabled: true})
			p.RuleSets[0].FetchLineID = "ts"
			cache := ruleSetCachePath(dir, &p.RuleSets[0], "binary")
			if err := writeRuleSetCache(cache, srsPayload()); err != nil {
				t.Fatal(err)
			}
			expireRuleSetCache(t, cache)
			if mode == "with-cold-proxy" {
				p.Lines = append(p.Lines, ruleFetchProxy("edge"))
				p.RuleSets = append(p.RuleSets, config.RuleSet{ID: "cold", Type: config.RuleSetTypeURL, Enabled: true, URL: "https://rules.example/cold.srs", FetchLineID: "edge"})
				p.Scenarios[0].Bindings = append(p.Scenarios[0].Bindings, config.RuleBinding{RuleSetID: "cold", LineID: "direct"})
			}
			prepared, _, tasks, err := prepareRuleSetsWithRefresh(t.Context(), p, dir, newStrictRuleSetFetcher(nil, nil))
			if err != nil || prepared.RuleSets[0].URL != "file://"+cache {
				t.Fatalf("failed to seed Tailscale cache: %v", err)
			}
			initial, background := splitRuleSetRefreshTasks(prepared, tasks)
			if len(background) != 0 {
				t.Fatalf("inactive endpoint scheduled: %v", background)
			}
			if mode == "with-cold-proxy" {
				if len(initial) != 1 || initial[0].fetchLineID != "edge" {
					t.Fatalf("cold tasks: %v", initial)
				}
				_, routes, _, err := buildRuleSetRefreshRoutes(initial)
				if err != nil || len(routes) != 1 || routes[0].LineID != "edge" {
					t.Fatalf("cold routes: %v, %v", routes, err)
				}
				if _, err := config.GenerateSingBoxRuleSetRefresh(prepared, dir, routes); err != nil {
					t.Fatal(err)
				}
				if err := writeRuleSetCache(initial[0].localPath, srsPayload()); err != nil {
					t.Fatal(err)
				}
				prepared.FindRuleSet("cold").URL = "file://" + initial[0].localPath
			} else if len(initial) != 0 {
				t.Fatalf("unexpected cold tasks: %v", initial)
			}
			_, routes, _, err := buildRuleSetRefreshRoutes(background)
			if err != nil {
				t.Fatal(err)
			}
			data, err := config.GenerateSingBoxDesktopWithRefresh(prepared, 0, "", dir, nil, "en0", routes)
			if err != nil || bytes.Contains(data, []byte("tailscale-ts")) || bytes.Contains(data, []byte("xdial-rule-set-refresh-in")) {
				t.Fatalf("formal session inherited a temporary route or started Tailscale: %v", err)
			}
		})
	}
}

func TestURLTestFetchKeepsBothMembersAcrossPhases(t *testing.T) {
	dir := t.TempDir()
	p := remotePolicyProfile("https://rules.example/rules.srs", directRuleSetLine(), config.RuleBinding{LineID: "direct"})
	p.Lines = append(p.Lines, ruleFetchProxy("one"), ruleFetchProxy("two"),
		config.Line{ID: "auto", Type: config.LineTypeURLTest, Enabled: true, GroupMembers: []string{"one", "two"}, GroupDefault: "one"},
		config.Line{ID: "select", Type: config.LineTypeSelector, Enabled: true, GroupMembers: []string{"auto"}, GroupDefault: "auto"})
	p.RuleSets[0].FetchLineID = "select"
	for _, phase := range []string{"initial", "background"} {
		t.Run(phase, func(t *testing.T) {
			if phase == "background" {
				cache := ruleSetCachePath(dir, &p.RuleSets[0], "binary")
				if err := writeRuleSetCache(cache, srsPayload()); err != nil {
					t.Fatal(err)
				}
				expireRuleSetCache(t, cache)
			}
			prepared, _, tasks, err := prepareRuleSetsWithRefresh(t.Context(), p, dir, newStrictRuleSetFetcher(nil, nil))
			if err != nil {
				t.Fatal(err)
			}
			initial, background := splitRuleSetRefreshTasks(prepared, tasks)
			if len(tasks) != 1 || (phase == "initial" && len(initial) != 1) || (phase == "background" && len(background) != 1) {
				t.Fatalf("unexpected tasks: %v", tasks)
			}
			_, routes, _, err := buildRuleSetRefreshRoutes(tasks)
			if err != nil || len(routes) != 1 || routes[0].LineID != "auto" {
				t.Fatalf("group was pinned: %v %v", routes, err)
			}
			var data []byte
			if phase == "initial" {
				data, err = config.GenerateSingBoxRuleSetRefresh(prepared, dir, routes)
			} else {
				data, err = config.GenerateSingBoxDesktopWithRefresh(prepared, 0, "", dir, nil, "en0", routes)
			}
			if err != nil {
				t.Fatal(err)
			}
			var generated struct {
				Outbounds []struct {
					Tag, Type string
					Outbounds []string
				}
				Route struct {
					Rules []struct {
						AuthUser []string `json:"auth_user"`
						Outbound string
					}
				}
			}
			if err := json.Unmarshal(data, &generated); err != nil {
				t.Fatal(err)
			}
			found := map[string]bool{}
			for _, ob := range generated.Outbounds {
				if ob.Type == "trojan" {
					found[ob.Tag] = true
				}
				if ob.Tag == "proxy-auto" && ob.Type == "urltest" && strings.Join(ob.Outbounds, ",") == "proxy-one,proxy-two" {
					found[ob.Tag] = true
				}
			}
			for _, r := range generated.Route.Rules {
				if len(r.AuthUser) == 1 && r.AuthUser[0] == routes[0].Username && r.Outbound == "proxy-auto" {
					found["route"] = true
				}
			}
			if !found["proxy-one"] || !found["proxy-two"] || !found["proxy-auto"] || !found["route"] {
				t.Fatalf("incomplete automatic group: %v", found)
			}
		})
	}
}
