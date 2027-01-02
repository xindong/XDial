//go:build harmony && arm64

package main

// #include <stdlib.h>
import "C"

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/kafeifei/xdial/core/libbox"
	"github.com/kafeifei/xdial/core/recovery"
)

// Registry protects map membership. A claim serializes each run. The original TUN
// remains owned by VpnConnection across successive sing-box generations.
var links = make(map[uint32]snapshot)
var runs = make(map[uint32]*vpnRun)
var origin = time.Now()

func monotonicMS() int64 { return time.Since(origin).Milliseconds() }

func (s snapshot) identity() string {
	if s.NetID <= 0 || s.Index == 0 || len(s.Facts.Addresses) == 0 || len(s.DNS) == 0 {
		return ""
	}
	// A capability change alone must not replace a healthy session.
	s.Validated = false
	// Address enumeration order is not a network change. Keep the original
	// snapshot (and DNS preference order) intact for the runtime.
	s.Facts.Addresses = slices.Clone(s.Facts.Addresses)
	slices.Sort(s.Facts.Addresses)
	s.Facts.Addresses = slices.Compact(s.Facts.Addresses)
	data, _ := json.Marshal(s)
	return string(data)
}

type vpnRun struct {
	protector    *runProtector
	intent       *recovery.ConnectionController
	request      preparation
	initial      session
	identity     string
	validated    bool
	fd           int
	device       tunnel
	stopExpected atomic.Bool
}

func newRun(p preparation, s session, link snapshot) *vpnRun {
	if p.protector == nil {
		p.protector = &runProtector{}
	}
	r := &vpnRun{protector: p.protector, intent: recovery.NewConnectionController(), request: p, initial: s, identity: link.identity(), validated: link.Validated}
	r.protector.network.Store(int32(p.NetID))
	r.intent.RequestConnection(true)
	r.intent.ObserveUnderlay(r.identity)
	return r
}

func (r *vpnRun) reconcile(link snapshot, now func() int64, stop func() error, start func(preparation, session) error) error {
	key := link.identity()
	if key != r.identity {
		r.intent.ObserveUnderlay(key)
		r.initial = session{}
		if err := r.stopEngine(stop); err != nil {
			return errors.New("cannot retire VPN session")
		}
		r.protector.network.Store(0)
		r.identity = key
	} else if link.Validated && !r.validated {
		r.intent.NetworkBecameReachable()
	}
	r.validated = link.Validated
	epoch := r.intent.NextAttempt(now())
	if epoch == 0 {
		return nil
	}
	r.request.NetID, r.request.DNS = link.NetID, link.DNS
	r.protector.network.Store(int32(link.NetID))
	prepared := r.initial
	r.initial = session{}
	err := start(r.request, prepared)
	retry := errors.Is(err, errExitNotReady) || recovery.IsTransient(err)
	r.intent.CompleteAttempt(epoch, err == nil, retry, now())
	if err != nil {
		if stopErr := r.stopEngine(stop); stopErr != nil {
			return errors.New("cannot retire VPN session")
		}
		if !retry {
			return sessionFailure(err)
		}
	}
	return nil
}

func (r *vpnRun) stopEngine(stop func() error) error {
	r.stopExpected.Store(true)
	err := stop()
	r.stopExpected.Store(false)
	return err
}

// rearmStoppedEngine turns a fatal engine stop into an explicit recovery
// attempt. The engine callback marks the user's intent disabled when it stops,
// while this health check re-enables it before driving the existing recovery
// controller. This keeps a stale connected UI state from pinning recovery.
func rearmStoppedEngine(r *vpnRun, core *libbox.Libbox, allow bool) {
	if !allow || core == nil || core.IsRunning() || r.intent.RetryAfter(monotonicMS()) > 0 {
		return
	}
	r.intent.RequestConnection(false)
	r.intent.RequestConnection(true)
}

func (r *vpnRun) drive(core *libbox.Libbox, link snapshot, live func() bool) error {
	return r.reconcile(link, monotonicMS, core.Stop, func(p preparation, s session) error {
		if !live() {
			return errors.New("VPN handle released")
		}
		if s.compiled == "" {
			prepared, device, err := prepare(core, p)
			if err != nil {
				return fmt.Errorf("%w: %w", errPrepare, err)
			}
			if !r.device.matches(device) {
				return errPrepare
			}
			s = prepared
		}
		if err := startSession(core, s, r.fd, live); err != nil {
			return err
		}
		refreshRules(core, p)
		return nil
	})
}

func (t tunnel) matches(other tunnel) bool {
	return t.MTU == other.MTU && slices.Equal(t.Addresses, other.Addresses) &&
		slices.Equal(t.DNS, other.DNS) && slices.Equal(t.Routes, other.Routes)
}

// Release can cancel a worker without holding the registry lock across Stop,
// preparation, candidate readiness or retirement.
func activeCall(id uint32, fn func(*vpnRun, *libbox.Libbox, snapshot, func() bool) error) error {
	registry.Lock()
	r, link := runs[id], links[id]
	if r == nil || inflight[id] != nil || r.fd <= 0 {
		registry.Unlock()
		return errors.New("invalid active VPN handle")
	}
	core, done, err := claim(id)
	registry.Unlock()
	if err != nil {
		return err
	}
	defer close(done)
	err = fn(r, core, link, alive(id, core))
	registry.Lock()
	live := finish(id, core)
	registry.Unlock()
	if !live {
		core.Stop()
		return errors.New("VPN handle released")
	}
	return err
}

// A capability refresh on the same underlay is not a network switch.
func (r *vpnRun) applyNetworkPreference(link snapshot, allow bool) {
	if !allow && link.identity() != r.identity {
		r.intent.RequestConnection(false)
	}
}

//export XDialRecover
func XDialRecover(handle C.uint, allow C.int, status **C.char) *C.char {
	if status == nil {
		return result(errors.New("missing status"))
	}
	var data []byte
	err := activeCall(uint32(handle), func(r *vpnRun, core *libbox.Libbox, link snapshot, live func() bool) error {
		r.applyNetworkPreference(link, allow != 0)
		rearmStoppedEngine(r, core, allow != 0)
		if err := r.drive(core, link, live); err != nil {
			return err
		}
		var err error
		data, err = json.Marshal(struct {
			State     json.RawMessage `json:"state"`
			Scenarios scenarioView    `json:"scenarios"`
			Delay     int64           `json:"delay"`
		}{json.RawMessage(r.intent.Snapshot()), scenarioSummary(r.request.Profile), r.intent.RetryAfter(monotonicMS())})
		return err
	})
	if err != nil {
		return result(err)
	}
	*status = C.CString(string(data))
	return nil
}
