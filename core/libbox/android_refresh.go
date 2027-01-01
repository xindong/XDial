package libbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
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
	host := &androidRuleSession{
		resolver:    l.androidResolver,
		activeVPN:   l.activeAnyConnectCapability,
		vpnIdentity: l.anyConnectRuntimeIdentity,
	}
	l.runtimeUsers.Add(1)
	l.mu.Unlock()
	defer l.runtimeUsers.Done()
	defer func() { cancel(); l.mu.Lock(); l.androidRefreshCancel = nil; l.mu.Unlock() }()
	profile, err := config.ParseRuntimeProfile([]byte(profileJSON))
	if err != nil {
		return "", fmt.Errorf("rule refresh profile invalid")
	}
	var systemServers []string
	if json.Unmarshal([]byte(systemDNSJSON), &systemServers) != nil {
		return "", fmt.Errorf("invalid system DNS snapshot")
	}
	var activeConfig []byte
	if generated, generateErr := config.GenerateSingBoxAndroid(profile, basePath, systemServers); generateErr == nil {
		activeConfig = generated
	}
	activePaths := activeNERuleSetCachePaths(profile, basePath, activeConfig)
	pending, err := materializeNERuleSetsWithFetchForRule(profile, basePath, func(*config.RuleSet) neRuleSetFetcher { return nil }, nil)
	if err != nil {
		return "", fmt.Errorf("rule refresh cache unavailable")
	}
	totalBytes := activeNERuleSetCacheTotal(activePaths)
	var servers []string
	if err := json.Unmarshal([]byte(systemDNSJSON), &servers); err != nil {
		return "", fmt.Errorf("invalid system DNS snapshot")
	}
	result := refreshAndroidRuleCopiesWithBudgetAndPaths(parent, pending, func(item pendingNERuleSetRefresh) ([]byte, error) {
		// A refresh may overlap a switch. Only borrow an already active
		// AnyConnect session, never start a competing sslcon owner here.
		if line := profile.FindLine(item.FetchLineID); line != nil && line.Type == config.LineTypeVPN && host.activeVPN != nil {
			return l.fetchAndroidRule(parent, host, profile, item.FetchLineID, basePath, servers, item.URL, maxNERuleSetBytes)
		}
		return l.fetchAndroidRule(parent, host, profile, item.FetchLineID, basePath, servers, item.URL, maxNERuleSetBytes)
	}, func() bool { return l.probeGenerationIsCurrent(generation) }, totalBytes, activePaths)
	data, err := json.Marshal(result)
	return string(data), err
}

func refreshAndroidRuleCopies(ctx context.Context, pending []pendingNERuleSetRefresh, fetch func(pendingNERuleSetRefresh) ([]byte, error), current func() bool) androidRefreshReport {
	return refreshAndroidRuleCopiesWithBudget(ctx, pending, fetch, current, 0)
}

func refreshAndroidRuleCopiesWithBudget(ctx context.Context, pending []pendingNERuleSetRefresh, fetch func(pendingNERuleSetRefresh) ([]byte, error), current func() bool, totalBytes int64) androidRefreshReport {
	return refreshAndroidRuleCopiesWithBudgetAndPaths(ctx, pending, fetch, current, totalBytes, nil)
}

func refreshAndroidRuleCopiesWithBudgetAndPaths(ctx context.Context, pending []pendingNERuleSetRefresh, fetch func(pendingNERuleSetRefresh) ([]byte, error), current func() bool, totalBytes int64, activePaths []string) androidRefreshReport {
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
			if totalBytes > 0 {
				if activePaths == nil {
					oldSize := int64(0)
					if info, statErr := os.Stat(item.LocalPath); statErr == nil {
						oldSize = info.Size()
					}
					candidate := totalBytes - oldSize + int64(len(content))
					if candidate > maxNERuleSetBytes {
						err = fmt.Errorf("remote rule sets exceed the total size limit")
					} else {
						err = writeNERuleSetCache(item.LocalPath, content)
						if err == nil {
							totalBytes = candidate
						}
					}
				} else {
					err = writeNERuleSetCacheWithQuotaAndPaths(item.LocalPath, content, maxNERuleSetBytes, activePaths)
				}
			} else {
				err = writeNERuleSetCache(item.LocalPath, content)
			}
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
