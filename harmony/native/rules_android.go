//go:build harmony && arm64

package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"

	"github.com/kafeifei/xdial/core/libbox"
)

// bundledRules hands one packaged file at a time to the shared seeder and
// records which files it still needs, so the host reads only those.
type bundledRules struct {
	manifest []byte
	name     string
	data     []byte
	missing  []string
}

func (b *bundledRules) ReadRuleAsset(name string, limit int64) []byte {
	content := b.data
	if name == "manifest.json" {
		content = b.manifest
	} else if name != b.name {
		b.missing = append(b.missing, name)
		return nil
	}
	if int64(len(content)) > limit {
		return nil
	}
	return content
}

// seedRules fills missing rule caches from the package. Call it without a file
// to list the needed names, then once per file. Existing copies always win.
func seedRules(raw, input string) (string, error) {
	var item struct{ Base, Manifest, Name, Data string }
	if json.Unmarshal([]byte(input), &item) != nil || item.Base == "" {
		return "", errors.New("invalid bundled rules")
	}
	data, err := base64.StdEncoding.DecodeString(item.Data)
	if err != nil {
		return "", errors.New("invalid bundled rules")
	}
	assets := &bundledRules{manifest: []byte(item.Manifest), name: item.Name, data: data, missing: []string{}}
	libbox.SeedAndroidRuleSets(raw, item.Base, assets)
	names, err := json.Marshal(assets.missing)
	return string(names), err
}

type ruleRefresher interface {
	RefreshAndroidRuleSets(profileJSON, systemDNSJSON, basePath string) (string, error)
}

// refreshRules updates stale copies after a session or scenario is committed.
// A failure keeps the valid cache and never affects the running connection.
// The core cancels it when the session stops or another scenario is prepared.
func refreshRules(core ruleRefresher, p preparation) {
	dns, _ := json.Marshal(systemDNS(p.DNS))
	go func() { _, _ = core.RefreshAndroidRuleSets(p.Profile, string(dns), p.Base) }()
}
