package libbox

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	M "github.com/sagernet/sing/common/metadata"
)

var outboundCountryProbeStagger = 1500 * time.Millisecond

type outboundCountryProbeEndpoint struct {
	outboundAddressProbeEndpoint
	// label names the service in diagnostics; it carries no address.
	label string
	parse func(body []byte) (string, error)
}

// outboundCountryEvidence explains where a region code came from: which
// service answered, after which failed attempts, and how long it took.
type outboundCountryEvidence struct {
	Code       string   `json:"code,omitempty"`
	Endpoint   string   `json:"endpoint,omitempty"`
	Attempts   []string `json:"attempts,omitempty"`
	DurationMS int64    `json:"duration_ms"`
}

var appleCountryEndpoint = outboundCountryProbeEndpoint{
	outboundAddressProbeEndpoint: outboundAddressProbeEndpoint{
		url:          "https://gspe1-ssl.ls.apple.com/pep/gcc",
		destination:  M.ParseSocksaddrHostPortStr("gspe1-ssl.ls.apple.com", "443"),
		lineResolved: true,
	},
	label: "apple-gcc",
	parse: parseAppleCountryCode,
}

// Keep the Apple platforms' original order and DNS-independent fallback.
var outboundCountryProbeEndpoints = []outboundCountryProbeEndpoint{
	appleCountryEndpoint,
	{
		outboundAddressProbeEndpoint: outboundAddressProbeEndpoint{
			url:         "https://1.1.1.1/cdn-cgi/trace",
			destination: M.ParseSocksaddrHostPortStr("1.1.1.1", "443"),
		},
		label: "cloudflare-trace",
		parse: parseCloudflareCountryCode,
	},
}

// ProbeOutboundCountry returns the two-letter country or region code of the
// public exit seen through one exact running outbound.
//
// iOS asks this for the Direct Line to pick a Scenario while connected: the
// app's own requests are routed by the active Scenario and its DNS belongs to
// the tunnel, so only the engine can ask where the local network exits.
// Endpoints are fixed; callers cannot supply a URL.
func (l *Libbox) ProbeOutboundCountry(outboundTag string, timeoutMS int) (string, error) {
	evidence, err := l.probeOutboundCountry(outboundTag, timeoutMS, outboundCountryProbeEndpoints)
	return evidence.Code, err
}

// ProbeOutboundCountryEvidence is ProbeOutboundCountry with its evidence as
// JSON: the code (when found), the service that answered, each failed attempt
// as "service:code", and the duration. Failures still return the evidence.
func (l *Libbox) ProbeOutboundCountryEvidence(outboundTag string, timeoutMS int) (string, error) {
	evidence, err := l.probeOutboundCountry(outboundTag, timeoutMS, outboundCountryProbeEndpoints)
	data, encodeErr := json.Marshal(evidence)
	if encodeErr != nil {
		return "", encodeErr
	}
	return string(data), err
}

func (l *Libbox) probeOutboundCountry(outboundTag string, timeoutMS int, endpoints []outboundCountryProbeEndpoint) (outboundCountryEvidence, error) {
	started := time.Now()
	var evidence outboundCountryEvidence
	finish := func() { evidence.DurationMS = time.Since(started).Milliseconds() }
	outbound, ctx, release, generation, err := l.borrowRunningOutbound(outboundTag, timeoutMS)
	if err != nil {
		finish()
		return evidence, err
	}
	defer release()

	l.mu.Lock()
	fetch := l.probeCountryFetchFunc
	l.mu.Unlock()
	if fetch == nil {
		fetch = fetchOutboundProbe
	}

	staggerDelay := outboundCountryProbeStagger
	if budget := time.Until(deadlineFromContext(ctx)); budget > 0 && staggerDelay > budget/3 {
		staggerDelay = budget / 3
	}

	raceCtx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	type attemptResult struct {
		index   int
		code    string
		errCode string
	}
	results := make(chan attemptResult, len(endpoints))
	start := func(index int) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			endpoint := endpoints[index]
			// Each endpoint receives the remaining overall budget so high-latency
			// networks (such as in-flight satellite Wi-Fi) are not cut off at half
			// the timeout before Apple's region service can answer.
			body, fetchErr := fetch(raceCtx, outbound, endpoint.outboundAddressProbeEndpoint, 1)
			if fetchErr != nil {
				results <- attemptResult{index: index, errCode: outboundAddressProbeSafeCode(fetchErr)}
				return
			}
			code, parseErr := endpoint.parse(body)
			if parseErr != nil {
				results <- attemptResult{index: index, errCode: "invalid-country"}
				return
			}
			results <- attemptResult{index: index, code: code}
		}()
	}

	var timer *time.Timer
	var stagger <-chan time.Time
	stopTimer := func() {
		if timer != nil {
			timer.Stop()
			stagger = nil
		}
	}
	defer stopTimer()

	startedCount := 0
	finishedCount := 0
	errCodes := make([]string, len(endpoints))
	if len(endpoints) > 0 {
		start(0)
		startedCount = 1
		if len(endpoints) > 1 {
			timer = time.NewTimer(staggerDelay)
			stagger = timer.C
		}
	}

	winnerIndex := -1
	winnerCode := ""
	for finishedCount < len(endpoints) {
		select {
		case <-ctx.Done():
			finishedCount = len(endpoints)
		case <-stagger:
			if startedCount < len(endpoints) {
				start(startedCount)
				startedCount++
				if startedCount < len(endpoints) {
					timer.Reset(staggerDelay)
				} else {
					stagger = nil
				}
			}
		case res := <-results:
			finishedCount++
			if res.errCode == "" && ctx.Err() == nil {
				winnerIndex = res.index
				winnerCode = res.code
				finishedCount = len(endpoints)
				break
			}
			if res.errCode != "" {
				errCodes[res.index] = res.errCode
			}
			// Start the fallback immediately when an endpoint fails early.
			if startedCount < len(endpoints) {
				stopTimer()
				start(startedCount)
				startedCount++
				if startedCount < len(endpoints) {
					timer = time.NewTimer(staggerDelay)
					stagger = timer.C
				}
			}
		}
	}
	cancel()
	workers.Wait()

	if !l.probeGenerationIsCurrent(generation) {
		finish()
		return evidence, fmt.Errorf("connection changed during exit country probe")
	}
	if winnerIndex >= 0 {
		evidence.Code = winnerCode
		evidence.Endpoint = endpoints[winnerIndex].label
		for i, code := range errCodes {
			if i != winnerIndex && code != "" {
				evidence.Attempts = append(evidence.Attempts, endpoints[i].label+":"+code)
			}
		}
		finish()
		return evidence, nil
	}

	for {
		select {
		case res := <-results:
			if res.errCode != "" && errCodes[res.index] == "" {
				errCodes[res.index] = res.errCode
			}
		default:
			goto summarize
		}
	}
summarize:
	var probeErrors []string
	for i := 0; i < startedCount; i++ {
		code := errCodes[i]
		if code == "" {
			code = outboundAddressProbeSafeCode(ctx.Err())
		}
		probeErrors = append(probeErrors, endpoints[i].destination.String()+": "+code)
		evidence.Attempts = append(evidence.Attempts, endpoints[i].label+":"+code)
	}
	finish()
	return evidence, fmt.Errorf("exit country probe failed: %s", strings.Join(probeErrors, "; "))
}

func parseAppleCountryCode(body []byte) (string, error) {
	return validateCountryCode(string(body))
}

func parseCloudflareCountryCode(body []byte) (string, error) {
	for _, line := range strings.Split(string(body), "\n") {
		if value, found := strings.CutPrefix(strings.TrimSpace(line), "loc="); found {
			return validateCountryCode(value)
		}
	}
	return "", fmt.Errorf("trace has no loc line")
}

func validateCountryCode(raw string) (string, error) {
	code := strings.ToUpper(strings.TrimSpace(raw))
	// XX and T1 are Cloudflare's "unknown" and Tor placeholders.
	if len(code) != 2 || code == "XX" || code == "T1" {
		return "", fmt.Errorf("not a region code")
	}
	for _, character := range code {
		if character < 'A' || character > 'Z' {
			return "", fmt.Errorf("not a region code")
		}
	}
	return code, nil
}
