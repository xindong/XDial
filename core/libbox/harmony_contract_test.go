//go:build harmony && with_gvisor && !windows

package libbox

import (
	"encoding/json"
	"testing"

	"github.com/kafeifei/xdial/core/config"
	"github.com/kafeifei/xdial/core/recovery"
	"github.com/sagernet/sing-box/option"
	tun "github.com/sagernet/sing-tun"
)

// Shared APIs used by harmony/native. The stable ingress compares the entire TUN template.
type harmonyCore interface {
	SetNetworkInterfaces(string) error
	SetDefaultInterface(string, int)
	SetSocketProtector(SocketProtector) error
	SetStablePacketIngress(bool) error
	SetTunFD(int)
	SetTunOpener(TunOpener)
	PrepareAndroidConfig(profile, dns, base string, resolver AndroidServerResolver) (string, error)
	StartAndroidSession(profile, config string, resolver AndroidServerResolver) error
	AndroidSessionReady(profile string, timeoutMS int) (bool, error)
	AndroidSwitchRequiresReconnect(string) (bool, error)
	ProbeHarmonyDirectCountry(int) (string, error)
	ProbeOutboundIP(string, int) (string, error)
	PrepareAndroidSwitch(profile, dns, base, interfaces, name string, index int, resolver AndroidServerResolver) error
	AndroidPreparedSwitchReady(profile string, timeoutMS int) (bool, error)
	AbortPreparedSwitch() error
	CommitPreparedSwitch() error
	RetireCommittedSwitch() error
	TrafficTotals() string
	Stop() error
}

type harmonyScenarios interface {
	SelectScenario(string) (string, error)
	ProfileForProposal(int64) (string, error)
}

type harmonyRecovery interface {
	RequestConnection(bool)
	ObserveUnderlay(string)
	NetworkBecameReachable()
	NextAttempt(int64) int64
	CompleteAttempt(epoch int64, success, retryable bool, nowMS int64)
	RetryAfter(int64) int64
	Snapshot() string
}

// The host provides the socket protector and opens the system TUN.
type harmonyProtector struct{}

func (harmonyProtector) ProtectSocket(int) error { return nil }

var (
	_ SocketProtector        = harmonyProtector{}
	_ TunOpener              = (func(*tun.Options, option.TunPlatformOptions) (tun.Tun, error))(nil)
	_ func(Callback) *Libbox = New

	_ harmonyCore      = (*Libbox)(nil)
	_ harmonyScenarios = (*ScenarioController)(nil)
	_ harmonyRecovery  = (*recovery.ConnectionController)(nil)

	_ func(string, string, bool) (*ScenarioController, error) = NewScenarioController
	_ func() *recovery.ConnectionController                   = recovery.NewConnectionController
	_ func(error) bool                                        = recovery.IsTransient
	_ func([]byte) (*config.Profile, error)                   = config.ParseProfile
	_ func(*config.Profile) error                             = config.ValidateDocumentProfile
	_ func(*config.Profile) (*config.ConnectionPlan, error)   = config.BuildConnectionPlan

	_ func(string, string) (string, error)               = ScenarioConditions
	_ func(string, string) (string, error)               = ScenarioEditor
	_ func(string, string) (string, error)               = EditScenario
	_ func(string, string) (string, error)               = ListOfflineRuleSets
	_ func(string, string, string, string, []byte) error = ImportOfflineRuleSet
	_ func(string) error                                 = ValidateProfileSourceURL

	// systemTunnel marks only the duplicate of the system-provided descriptor.
	_ = tun.Options{KnownPacketDevice: true}
)

// Harmony passes JSON between the conditions editor, picker and VPN extension.
// Preparing a profile must not change the selection used for recovery.
func TestHarmonyScenarioProposal(t *testing.T) {
	const profile = `{"lines":[{"id":"direct","type":"direct","enabled":true}],
        "scenarios":[{"id":"home","default_line_id":"direct"},{"id":"work","default_line_id":"direct"}],
        "active_scenario_id":"home"}`
	raw, err := UpdateScenarioConditions(profile, "work", "Office", "JP")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Scenarios json.RawMessage `json:"scenarios"`
		Regions   json.RawMessage `json:"region_scenarios"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	controller, err := NewScenarioController(raw, "{}", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ ssid, country, reason string }{
		{"Office", "", "wifi"}, {"", "JP", "country"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			pick, err := PickScenario(string(doc.Scenarios), string(doc.Regions), tc.ssid, tc.country)
			if err != nil {
				t.Fatal(err)
			}
			var target struct {
				ID     string `json:"scenario_id"`
				Reason string `json:"reason"`
			}
			if err := json.Unmarshal([]byte(pick), &target); err != nil {
				t.Fatal(err)
			}
			if target.ID != "work" || target.Reason != tc.reason {
				t.Fatalf("unexpected pick: %s", pick)
			}
			state, err := controller.SelectScenario(target.ID)
			if err != nil {
				t.Fatal(err)
			}
			var proposal struct {
				Selected string
				Pending  struct{ Token int64 }
			}
			if err := json.Unmarshal([]byte(state), &proposal); err != nil {
				t.Fatal(err)
			}
			token := proposal.Pending.Token
			if token == 0 || proposal.Selected != "home" {
				t.Fatalf("invalid pending state: %s", state)
			}
			candidate, err := controller.ProfileForProposal(token)
			if err != nil {
				t.Fatal(err)
			}
			parsed, err := config.ParseProfile([]byte(candidate))
			if err != nil {
				t.Fatal(err)
			}
			if parsed.ActiveScenarioID != "work" {
				t.Fatalf("candidate selected %q", parsed.ActiveScenarioID)
			}
			if err := controller.Abort(token); err != nil {
				t.Fatal(err)
			}
			if _, err := controller.ProfileForProposal(token); err == nil {
				t.Fatal("aborted proposal still available")
			}
		})
	}
}
