//go:build harmony && arm64

package main

import "C"

import (
	"encoding/json"
	"errors"

	"github.com/kafeifei/xdial/core/config"
	"github.com/kafeifei/xdial/core/libbox"
	"github.com/kafeifei/xdial/core/recovery"
)

// The controller creates an immutable proposal. Only vpnRun owns the committed
// profile, including the one used for future Underlay recovery.
func scenarioProfile(raw string, selection int) (string, error) {
	profile, err := config.ParseProfile([]byte(raw))
	if err != nil || selection < 1 || selection > len(profile.Scenarios) {
		return "", errors.New("invalid scenario")
	}
	id := profile.Scenarios[selection-1].ID
	if id == profile.ActiveScenarioID {
		return raw, nil
	}
	controller, err := libbox.NewScenarioController(raw, "{}", false)
	if err != nil {
		return "", err
	}
	state, err := controller.SelectScenario(id)
	if err != nil {
		return "", err
	}
	var proposal struct{ Pending struct{ Token int64 } }
	if err := json.Unmarshal([]byte(state), &proposal); err != nil {
		return "", err
	}
	return controller.ProfileForProposal(proposal.Pending.Token)
}

var errReconnect = errors.New("scenario requires reconnect")

type switchEngine interface {
	AndroidSwitchRequiresReconnect(string) (bool, error)
	PrepareAndroidSwitch(string, string, string, string, string, int, libbox.AndroidServerResolver) error
	AndroidPreparedSwitchReady(string, int) (bool, error)
	AbortPreparedSwitch() error
	CommitPreparedSwitch() error
	RetireCommittedSwitch() error
}

func (r *vpnRun) selectScenario(core switchEngine, link snapshot, selection int, saved string) error {
	if r.identity == "" || link.identity() != r.identity {
		return errors.New("network changed")
	}
	p := r.request
	if saved != "" {
		updated, err := withWifiScenes(p.Profile, saved)
		if err != nil {
			return err
		}
		p.Profile = updated
	}
	target, err := scenarioProfile(p.Profile, selection)
	if err != nil || target == p.Profile {
		return err
	}
	if err = validateProfile(target); err != nil {
		return err
	}
	// The active runtime owns the exclusive identity, including retained lines.
	reconnect, err := core.AndroidSwitchRequiresReconnect(target)
	if err != nil {
		return err
	}
	if reconnect {
		return errReconnect
	}
	dns, _ := json.Marshal(link.DNS)
	interfaces, _ := json.Marshal([]snapshot{link})
	if err = core.PrepareAndroidSwitch(target, string(dns), p.Base, string(interfaces), link.Name, int(link.Index), link.NetID); err != nil {
		return err
	}
	ready, err := core.AndroidPreparedSwitchReady(target, 10000)
	if err == nil && !ready {
		err = errExitNotReady
	}
	if err == nil {
		err = core.CommitPreparedSwitch()
	}
	if err != nil {
		_ = core.AbortPreparedSwitch()
		return err
	}
	r.request.Profile = target
	// The commit cannot be rolled back by cleanup or a later disk error.
	_ = core.RetireCommittedSwitch()
	return nil
}

//export XDialSelectScenario
func XDialSelectScenario(handle C.uint, selection C.int, saved *C.char) *C.char {
	err := activeCall(uint32(handle), func(r *vpnRun, core *libbox.Libbox, link snapshot, _ func() bool) error {
		if err := r.selectScenario(core, link, int(selection), C.GoString(saved)); err != nil {
			return err
		}
		refreshRules(core, r.request)
		return nil
	})
	return result(switchFailure(err))
}

// Only a bounded classification crosses the bridge, never a server or account error.
func switchFailure(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errReconnect):
		return errReconnect
	case errors.Is(err, errExitNotReady) || recovery.IsTransient(err):
		return errors.New("scenario temporarily unavailable")
	default:
		return errors.New("scenario switch failed")
	}
}

type scenarioView struct {
	Labels   []string `json:"labels"`
	Selected int      `json:"selected"`
}

func scenarioSummary(raw string) scenarioView {
	var view scenarioView
	p, err := config.ParseProfile([]byte(raw))
	if err != nil {
		return view
	}
	for i, item := range p.Scenarios {
		label := item.Name
		if label == "" {
			label = item.ID
		}
		view.Labels = append(view.Labels, label)
		if item.ID == p.ActiveScenarioID {
			view.Selected = i + 1
		}
	}
	return view
}
