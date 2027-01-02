package engine

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kafeifei/xdial/core/config"
	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/common/urltest"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/protocol/group"
	"github.com/sagernet/sing/common/metadata"
	"github.com/sagernet/sing/service"
)

type probeMember struct {
	adapter.Outbound
	tag  string
	hits atomic.Int32
}

func (m *probeMember) Tag() string       { return m.tag }
func (m *probeMember) Network() []string { return []string{"tcp"} }
func (m *probeMember) DialContext(context.Context, string, metadata.Socksaddr) (net.Conn, error) {
	m.hits.Add(1)
	return nil, net.ErrClosed
}

type probeManager struct {
	adapter.OutboundManager
	members map[string]*probeMember
}

func (m *probeManager) Outbound(tag string) (adapter.Outbound, bool) {
	member, ok := m.members[tag]
	return member, ok
}

// Run the same check as URLTestGroup.PostStart synchronously, with an empty
// history and fake dialers, so no timing assumptions or external probes leak in.
func checkRuleSetProbes(t *testing.T, data []byte, wantPerMember int32, username string) {
	t.Helper()
	var cfg struct {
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
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	manager := &probeManager{members: make(map[string]*probeMember)}
	for _, ob := range cfg.Outbounds {
		if ob.Type == "trojan" {
			manager.members[ob.Tag] = &probeMember{tag: ob.Tag}
		}
	}
	for _, ob := range cfg.Outbounds {
		if ob.Type != "urltest" {
			continue
		}
		if ob.Tag != "proxy-auto" || strings.Join(ob.Outbounds, ",") != "proxy-one,proxy-two" {
			t.Fatalf("unexpected probe group: %v", ob)
		}
		var members []adapter.Outbound
		for _, tag := range ob.Outbounds {
			member, ok := manager.Outbound(tag)
			if !ok {
				t.Fatalf("missing member %s", tag)
			}
			members = append(members, member)
		}
		ctx := service.ContextWithPtr(t.Context(), urltest.NewHistoryStorage())
		g, err := group.NewURLTestGroup(ctx, manager, log.NewNOPFactory().Logger(), members, "https://probe.example/", 0, 0, 0, false)
		if err != nil {
			t.Fatal(err)
		}
		g.CheckOutbounds(false)
	}
	for _, tag := range []string{"proxy-one", "proxy-two"} {
		member := manager.members[tag]
		if wantPerMember == 0 && member == nil {
			continue
		}
		if member == nil || member.hits.Load() != wantPerMember || wantPerMember == 0 {
			t.Fatalf("%s: expected %d probes and no unused members", tag, wantPerMember)
		}
	}
	if username != "" {
		for _, r := range cfg.Route.Rules {
			if len(r.AuthUser) == 1 && r.AuthUser[0] == username && r.Outbound == "proxy-auto" {
				return
			}
		}
		t.Fatal("missing authenticated refresh route to URLTest group")
	}
}

func TestURLTestFetchKeepsBothMembersAcrossPhases(t *testing.T) {
	for _, phase := range []string{"initial", "fresh", "background", "scenario"} {
		t.Run(phase, func(t *testing.T) {
			dir := t.TempDir()
			p := remotePolicyProfile("https://rules.example/rules.srs", directRuleSetLine(), config.RuleBinding{LineID: "direct"})
			p.Lines = append(p.Lines, ruleFetchProxy("one"), ruleFetchProxy("two"),
				config.Line{ID: "auto", Type: config.LineTypeURLTest, Enabled: true, GroupMembers: []string{"one", "two"}, GroupDefault: "one"},
				config.Line{ID: "select", Type: config.LineTypeSelector, Enabled: true, GroupMembers: []string{"auto"}, GroupDefault: "auto"})
			p.RuleSets[0].FetchLineID = "select"
			cache := ruleSetCachePath(dir, &p.RuleSets[0], "binary")
			if phase != "initial" {
				if err := writeRuleSetCache(cache, srsPayload()); err != nil {
					t.Fatal(err)
				}
			}
			if phase == "background" {
				expireRuleSetCache(t, cache)
			}
			if phase == "scenario" {
				p.Scenarios[0].DefaultLineID = "auto"
			}
			prepared, _, tasks, err := prepareRuleSetsWithRefresh(t.Context(), p, dir, newStrictRuleSetFetcher(nil, nil))
			if err != nil {
				t.Fatal(err)
			}
			initial, direct, background := splitRuleSetRefreshTasks(prepared, tasks)
			if len(direct) != 0 || (len(initial) == 1) != (phase == "initial") || (len(background) == 1) != (phase == "background") {
				t.Fatalf("unexpected tasks: %v", tasks)
			}
			_, routes, _, err := buildRuleSetRefreshRoutes(tasks)
			if err != nil || len(routes) != len(tasks) || (len(routes) > 0 && routes[0].LineID != "auto") {
				t.Fatalf("unexpected routes: %v %v", routes, err)
			}
			if phase == "initial" {
				data, err := config.GenerateSingBoxRuleSetRefresh(prepared, dir, routes)
				if err != nil {
					t.Fatal(err)
				}
				checkRuleSetProbes(t, data, 1, routes[0].Username)
				if err := writeRuleSetCache(cache, srsPayload()); err != nil {
					t.Fatal(err)
				}
				prepared.RuleSets[0].URL = "file://" + cache
				routes = nil
			}
			data, err := config.GenerateSingBoxDesktopWithRefresh(prepared, 0, "", dir, nil, "en0", routes)
			if err != nil {
				t.Fatal(err)
			}
			switch phase {
			case "background":
				checkRuleSetProbes(t, data, 1, routes[0].Username)
			case "scenario":
				checkRuleSetProbes(t, data, 1, "")
			default:
				checkRuleSetProbes(t, data, 0, "")
			}
		})
	}
}
