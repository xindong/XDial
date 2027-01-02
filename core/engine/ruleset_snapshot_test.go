package engine

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kafeifei/xdial/core/config"
	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/option"
	sbrule "github.com/sagernet/sing-box/route/rule"
)

const (
	snapshotPolicyA = `{"version":1,"rules":[{"domain":["a.example"]}]}`
	snapshotPolicyB = `{"version":1,"rules":[{"domain":["b.example"]}]}`
)

func checkSnapshotMatch(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct{ Rules []option.HeadlessRule }
	if err := json.Unmarshal(data, &doc); err != nil || len(doc.Rules) != 1 {
		t.Fatalf("invalid snapshot: %v", err)
	}
	matcher, err := sbrule.NewHeadlessRule(t.Context(), doc.Rules[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, domain := range []string{"a.example", "b.example"} {
		if matcher.Match(&adapter.InboundContext{Domain: domain}) != (domain == want) {
			t.Fatalf("%s: wrong policy for %s (want only %s)", path, domain, want)
		}
	}
}

func prepareSnapshot(t *testing.T, state string, profile *config.Profile, f *ruleSetFetcher) (*SingBoxProcess, string, []ruleSetRefreshTask) {
	t.Helper()
	prepared, _, tasks, err := prepareRuleSetsWithRefresh(t.Context(), profile, ruleSetCacheDirectory(state), f)
	if err != nil {
		t.Fatal(err)
	}
	process := NewSingBoxProcess(t.TempDir(), state, nil)
	t.Cleanup(process.Stop)
	if err := process.pinRuleSetSnapshots(profile, prepared); err != nil {
		t.Fatal(err)
	}
	data, err := config.GenerateSingBoxDesktop(prepared, 0, "", state, nil, "en0")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Route struct {
			Sets []struct{ Path, Type string } `json:"rule_set"`
		}
	}
	if err := json.Unmarshal(data, &cfg); err != nil || len(cfg.Route.Sets) != 1 || cfg.Route.Sets[0].Type != "local" {
		t.Fatalf("missing local policy: %v", err)
	}
	return process, cfg.Route.Sets[0].Path, tasks
}

func seedExpiredPolicy(t *testing.T, state string, p *config.Profile) string {
	t.Helper()
	dir := ruleSetCacheDirectory(state)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cache := ruleSetCachePath(dir, &p.RuleSets[0], "source")
	if err := writeRuleSetCache(cache, []byte(snapshotPolicyA)); err != nil {
		t.Fatal(err)
	}
	expireRuleSetCache(t, cache)
	return cache
}

func TestBackgroundRuleSetRefreshPreservesSessionMatches(t *testing.T) {
	state := t.TempDir()
	p := remotePolicyProfile("https://rules.example/policy.json", directRuleSetLine(), config.RuleBinding{LineID: "direct"})
	p.Lines = append(p.Lines, config.Line{ID: "vpn", Type: config.LineTypeVPN, Enabled: true})
	p.RuleSets[0].FetchLineID = "vpn"
	cache := seedExpiredPolicy(t, state, p)
	body := "invalid"
	f := &ruleSetFetcher{vpnLineID: "vpn", vpn: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header), Request: req}, nil
	})}}
	process, path, tasks := prepareSnapshot(t, state, p, f)
	if len(tasks) != 1 || !tasks[0].viaVPN || path == cache {
		t.Fatal("missing independent running policy")
	}
	refresh := func() error {
		return (&Engine{}).refreshRuleSet(t.Context(), 0, tasks[0], ruleSetRefreshCredential{}, f)
	}
	if refresh() == nil {
		t.Fatal("accepted malformed replacement")
	}
	checkSnapshotMatch(t, cache, "a.example")
	checkSnapshotMatch(t, path, "a.example")
	body = snapshotPolicyB
	if err := refresh(); err != nil {
		t.Fatal(err)
	}
	checkSnapshotMatch(t, cache, "b.example")
	checkSnapshotMatch(t, path, "a.example")
	process.Stop()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("session file survived stop")
	}
	_, next, tasks := prepareSnapshot(t, state, p, f)
	if len(tasks) != 0 {
		t.Fatal("fresh replacement scheduled again")
	}
	checkSnapshotMatch(t, next, "b.example")
}

func TestDirectRuleSetRetriesBeforeTakeover(t *testing.T) {
	state := t.TempDir()
	p := remotePolicyProfile("https://rules.example/policy.json", directRuleSetLine(), config.RuleBinding{LineID: "direct"})
	cache := seedExpiredPolicy(t, state, p)
	origin := newRuleSetTLSOrigin(t)
	f := newStrictRuleSetFetcher(nil, nil)
	var attempts atomic.Int32
	f.directLookup = func(context.Context, string, string) ([]netip.Addr, error) {
		if attempts.Add(1) == 1 {
			return nil, net.ErrClosed
		}
		return []netip.Addr{netip.MustParseAddr("192.0.2.10")}, nil
	}
	f.directDial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, origin)
	}
	for _, phase := range []string{"offline", "cancelled", "rollback", "recovered", "fresh"} {
		t.Run(phase, func(t *testing.T) {
			process, path, tasks := prepareSnapshot(t, state, p, f)
			initial, direct, background := splitRuleSetRefreshTasks(p, tasks)
			if phase == "fresh" {
				checkSnapshotMatch(t, path, "b.example")
				if len(tasks) != 0 || attempts.Load() != 3 {
					t.Fatal("fresh connection unexpectedly retried download")
				}
				return
			}
			if len(direct) != 1 || len(initial)+len(background) != 0 {
				t.Fatalf("wrong Direct refresh window: %v", tasks)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if phase == "cancelled" {
				cancel()
			}
			pending := process.stageDirectRuleSets(ctx, direct, f)
			if (len(pending) == 1) != (phase == "rollback" || phase == "recovered") {
				t.Fatalf("unexpected staged files: %v", pending)
			}
			checkSnapshotMatch(t, cache, "a.example")
			if phase != "rollback" {
				publishDirectRuleSets(pending)
			}
			checkSnapshotMatch(t, path, "a.example")
			if phase == "recovered" {
				checkSnapshotMatch(t, cache, "b.example")
			} else {
				checkSnapshotMatch(t, cache, "a.example")
			}
		})
	}
}
