//go:build harmony && arm64

package main

import "C"

import (
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/kafeifei/xdial/core/config"
)

const maxEgressProbeLines = 8

type egressProbeTarget struct {
	tag  string
	kind config.LineType
}

type egressProbeReading struct {
	Kind      config.LineType `json:"kind"`
	Address   string          `json:"address,omitempty"`
	ElapsedMS int64           `json:"elapsed_ms"`
}

func egressProbeTargets(profile *config.Profile) ([]egressProbeTarget, error) {
	plan, err := config.BuildConnectionPlan(profile)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	var targets []egressProbeTarget
	for _, task := range plan.Tasks {
		if task.Kind != config.ConnectionTaskLine {
			continue
		}
		var tag string
		switch config.LineType(task.ResourceType) {
		case config.LineTypeDirect:
			tag = "direct"
		case config.LineTypeVPN:
			tag = "vpn"
		case config.LineTypeShadowsocks:
			if line := profile.FindLine(task.ResourceID); line != nil {
				tag, _ = config.LineOutbound(line)["tag"].(string)
			}
		}
		if tag != "" && !seen[tag] {
			seen[tag] = true
			targets = append(targets, egressProbeTarget{tag: tag, kind: config.LineType(task.ResourceType)})
		}
	}
	return targets, nil
}

// Snapshot only the committed profile. Never reserve the connection transaction
// for the duration of HTTPS requests: Libbox leases and cancels its own probes.
func probeHandle(id uint32, country bool) ([]byte, error) {
	registry.Lock()
	run, core := runs[id], registry.cores[id]
	if run == nil || core == nil || inflight[id] != nil || run.fd <= 0 || run.identity == "" || links[id].identity() != run.identity {
		registry.Unlock()
		return nil, errors.New("no active session")
	}
	raw := run.request.Profile
	registry.Unlock()
	if country {
		code, err := core.ProbeHarmonyDirectCountry(6000)
		return []byte(code), err
	}
	return probeEgress(raw, core.ProbeOutboundIP)
}

func probeEgress(raw string, probe func(string, int) (string, error)) ([]byte, error) {
	profile, err := config.ParseRuntimeProfile([]byte(raw))
	if err != nil {
		return nil, err
	}
	targets, err := egressProbeTargets(profile)
	if err != nil {
		return nil, err
	}
	total := len(targets)
	targets = targets[:min(total, maxEgressProbeLines)]
	readings := make([]egressProbeReading, len(targets))
	var workers sync.WaitGroup
	for i, target := range targets {
		workers.Go(func() {
			start := time.Now()
			address, err := probe(target.tag, 6000)
			if err != nil {
				address = ""
			}
			// The shared probe validates a public IP and uses fixed HTTPS endpoints.
			// Never expose its raw network errors, tags or profile fields to the UI.
			readings[i] = egressProbeReading{Kind: target.kind, Address: address, ElapsedMS: time.Since(start).Milliseconds()}
		})
	}
	workers.Wait()
	return json.Marshal(map[string]any{"readings": readings, "omitted": total - len(targets)})
}

//export XDialProbeEgress
func XDialProbeEgress(handle C.uint, output **C.char) *C.char {
	data, err := probeHandle(uint32(handle), false)
	if err != nil || output == nil {
		return C.CString("egress probe unavailable")
	}
	*output = C.CString(string(data))
	return nil
}

//export XDialProbeCountry
func XDialProbeCountry(handle C.uint, output **C.char) *C.char {
	data, err := probeHandle(uint32(handle), true)
	if err != nil || output == nil {
		return C.CString("country unavailable")
	}
	*output = C.CString(string(data))
	return nil
}
