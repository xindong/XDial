package libbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/kafeifei/xdial/core/config"
)

type androidRefreshReport struct {
	Updated  int      `json:"updated"`
	Failed   int      `json:"failed"`
	Deferred int      `json:"deferred"`
	Expired  []string `json:"expired_rule_sets,omitempty"`
}

// RefreshAndroidRuleSets is called only after traffic readiness/commit. It
// keeps the router's loaded snapshot, retires with that runtime generation and
// never substitutes a failed acquisition Line. Results contain only counts.
func (l *Libbox) RefreshAndroidRuleSets(profileJSON, systemDNSJSON, basePath string) (string, error) {
	l.mu.Lock()
	if !l.running || l.cleaning || l.runtimeCtx == nil || l.switchCommitInProgress || l.switchPreparing || l.preparedSwitch != nil || l.androidSwitchCancel != nil || l.androidRefreshCancel != nil {
		l.mu.Unlock()
		return "", fmt.Errorf("rule refresh requires a committed connection")
	}
	parent, cancel := context.WithTimeout(l.runtimeCtx, 60*time.Second)
	l.androidRefreshCancel = cancel
	generation := l.boxGeneration
	host := &androidRuleSession{activeVPN: l.activeAnyConnectCapability, vpnIdentity: l.anyConnectRuntimeIdentity}
	l.runtimeUsers.Add(1)
	l.mu.Unlock()
	defer l.runtimeUsers.Done()
	defer func() { cancel(); l.mu.Lock(); l.androidRefreshCancel = nil; l.mu.Unlock() }()
	profile, err := config.ParseRuntimeProfile([]byte(profileJSON))
	if err != nil {
		return "", fmt.Errorf("rule refresh profile invalid")
	}
	pending, err := materializeNERuleSetsWithFetchForRule(profile, basePath, func(*config.RuleSet) neRuleSetFetcher { return nil }, nil)
	if err != nil {
		return "", fmt.Errorf("rule refresh cache unavailable")
	}
	result := refreshAndroidRuleCopies(parent, pending, func(item pendingNERuleSetRefresh) ([]byte, error) {
		// A refresh may overlap a switch. Only borrow an already active
		// AnyConnect session, never start a competing sslcon owner here.
		if line := profile.FindLine(item.FetchLineID); line != nil && line.Type == config.LineTypeVPN {
			if host.activeVPN == nil {
				return nil, config.ErrAndroidAcquisitionProtocolNeedsLease
			}
			var servers []string
			if json.Unmarshal([]byte(systemDNSJSON), &servers) != nil {
				return nil, fmt.Errorf("invalid system DNS snapshot")
			}
			return l.fetchAndroidRule(parent, host, profile, item.FetchLineID, basePath, servers, item.URL, maxNERuleSetBytes)
		}
		return l.fetchAndroidRule(parent, host, profile, item.FetchLineID, basePath, nil, item.URL, maxNERuleSetBytes)
	}, func() bool { return l.probeGenerationIsCurrent(generation) })
	data, err := json.Marshal(result)
	return string(data), err
}

func refreshAndroidRuleCopies(ctx context.Context, pending []pendingNERuleSetRefresh, fetch func(pendingNERuleSetRefresh) ([]byte, error), current func() bool) androidRefreshReport {
	var result androidRefreshReport
	for index, item := range pending {
		if ctx.Err() != nil || !current() {
			result.Deferred += len(pending) - index
			for _, rest := range pending[index:] {
				appendExpiredRuleSet(&result, rest.RuleSetID)
			}
			break
		}
		content, err := fetch(item)
		if errors.Is(err, config.ErrAndroidAcquisitionProtocolNeedsLease) {
			result.Deferred++
			appendExpiredRuleSet(&result, item.RuleSetID)
			continue
		}
		if err == nil && item.InputFormat == "text" {
			content, err = convertTextRuleSet(content)
		}
		if err == nil {
			_, err = validateNERuleSet(content, item.StoredFormat, maxNERuleSetBytes)
		}
		if ctx.Err() != nil || !current() {
			result.Deferred += len(pending) - index
			for _, rest := range pending[index:] {
				appendExpiredRuleSet(&result, rest.RuleSetID)
			}
			break
		}
		if err == nil {
			err = writeNERuleSetCache(item.LocalPath, content)
		}
		if err != nil {
			result.Failed++
			appendExpiredRuleSet(&result, item.RuleSetID)
		} else {
			result.Updated++
		}
	}
	return result
}

func appendExpiredRuleSet(report *androidRefreshReport, id string) {
	for _, existing := range report.Expired {
		if existing == id {
			return
		}
	}
	report.Expired = append(report.Expired, id)
}
