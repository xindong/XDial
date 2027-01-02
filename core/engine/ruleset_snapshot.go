package engine

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/kafeifei/xdial/core/config"
)

// sing-box watches local rule files, including atomic replacements. Give this
// process its own files until Stop, leaving user-supplied file URLs alone.
func (s *SingBoxProcess) pinRuleSetSnapshots(source, prepared *config.Profile) error {
	cacheDir := ruleSetCacheDirectory(s.statePath)
	for _, target := range ruleSetPrefetchTargets(source, source.ActiveScenario()) {
		original := source.FindRuleSet(target.ruleSetID)
		format := ruleSetFormat(original)
		cache := ruleSetCachePath(cacheDir, original, format)
		rs := prepared.FindRuleSet(target.ruleSetID)
		if rs == nil || rs.URL != "file://"+cache {
			return fmt.Errorf("规则集 %q 缺少本地缓存", target.ruleSetID)
		}
		data, err := readValidatedRuleSetCache(cache, format)
		if err != nil {
			return err
		}
		if s.ruleSetSnapshotDir == "" {
			s.ruleSetSnapshotDir, err = os.MkdirTemp(cacheDir, "session-")
			if err != nil {
				return err
			}
		}
		path := filepath.Join(s.ruleSetSnapshotDir, filepath.Base(cache))
		if err := os.WriteFile(path, data, 0o400); err != nil {
			return err
		}
		rs.URL = "file://" + path
	}
	return nil
}

type stagedRuleSet struct {
	path, cache string
}

// The native resolver and per-destination routes are available only before
// takeover. Share a short budget across stale Direct rules and join all work
// before starting TUN. Unpublished files are discarded by Stop on rollback.
func (s *SingBoxProcess) stageDirectRuleSets(ctx context.Context, tasks []ruleSetRefreshTask, fetcher *ruleSetFetcher) []stagedRuleSet {
	if len(tasks) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	var pending []stagedRuleSet
	for i, task := range tasks {
		if ctx.Err() != nil {
			break
		}
		cache := task.localPath
		task.localPath = filepath.Join(s.ruleSetSnapshotDir, "next-"+filepath.Base(cache))
		attempt, stop := context.WithTimeout(ctx, time.Until(deadline)/time.Duration(len(tasks)-i))
		err := fetcher.materialize(attempt, task)
		ok := err == nil && attempt.Err() == nil
		stop()
		if !ok {
			slog.Warn("deferring direct rule set refresh", "rule_set", task.ruleSetID)
			continue
		}
		pending = append(pending, stagedRuleSet{path: task.localPath, cache: cache})
	}
	return pending
}

// Only publish after the connection commits. The live session reads its own
// copy even when a later connection refreshes the same cache.
func publishDirectRuleSets(pending []stagedRuleSet) {
	for _, item := range pending {
		if err := os.Rename(item.path, item.cache); err != nil {
			slog.Warn("cannot publish direct rule set refresh", "err", err)
		}
	}
}
