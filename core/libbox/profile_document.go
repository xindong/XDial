package libbox

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"unicode"

	"github.com/sagernet/sing-box/option"
	sbjson "github.com/sagernet/sing/common/json"

	"github.com/kafeifei/xdial/core/config"
	"github.com/kafeifei/xdial/core/subscription"
)

// ImportProfile has no system ingress or connection side effects. Downloads of
// referenced rule sources occur only in this explicitly requested import.
func ImportProfile(content, format, namespace string, nodesOnly bool) (string, error) {
	return importProfileDocument(content, format, namespace, nodesOnly, subscription.ExpandRulesetsStrict)
}

// importProfileDocument lets the caller own how referenced rule sources are
// downloaded; expand runs only for non-native, non-nodes-only documents.
func importProfileDocument(content, format, namespace string, nodesOnly bool, expand func(*subscription.ParseResult) error) (string, error) {
	var root map[string]json.RawMessage
	var profile *config.Profile
	var err error
	if json.Unmarshal([]byte(content), &root) == nil && (root["outbounds"] != nil || root["lines"] != nil || root["xdial"] != nil) {
		if nodesOnly {
			delete(root, "route")
			delete(root, "xdial")
			delete(root, "dns")
			delete(root, "experimental")
			delete(root, "inbounds")
			delete(root, "endpoints")
			var outbounds []map[string]interface{}
			if json.Unmarshal(root["outbounds"], &outbounds) != nil {
				return "", fmt.Errorf("lines-only import requires native outbounds")
			}
			var retained []map[string]interface{}
			var tags []string
			for _, outbound := range outbounds {
				if outbound["type"] == "selector" || outbound["type"] == "urltest" {
					continue
				}
				retained = append(retained, outbound)
				if tag, ok := outbound["tag"].(string); ok {
					tags = append(tags, tag)
				}
			}
			if len(tags) == 0 {
				return "", fmt.Errorf("no lines to import")
			}
			groupTag := "xdial-imported-lines"
			for _, tag := range tags {
				if tag == groupTag {
					return "", fmt.Errorf("reserved import group tag is already used")
				}
			}
			retained = append(retained, map[string]interface{}{"type": "selector", "tag": groupTag, "outbounds": tags})
			root["outbounds"], _ = json.Marshal(retained)
			root["route"], _ = json.Marshal(map[string]interface{}{"final": groupTag})
			encoded, _ := json.Marshal(root)
			content = string(encoded)
		}
		profile, err = config.ImportProfileDocument([]byte(content), namespace)
	} else {
		var parsed *subscription.ParseResult
		parsed, err = subscription.ParseStrict("", content, format)
		if err == nil && !nodesOnly {
			err = expand(parsed)
		}
		if err == nil {
			profile, err = config.ImportSubscriptionProfile(namespace, parsed.Lines, parsed.ProxyGroups, parsed.Rules, nodesOnly, parsed.ImportWarnings)
		}
	}
	if err != nil {
		return "", err
	}
	if err := validateProfileNativeOptions(profile); err != nil {
		return "", err
	}
	encoded, err := json.Marshal(profile)
	return string(encoded), err
}

func ExportProfile(profileJSON string) (string, error) {
	profile, err := config.ParseProfile([]byte(profileJSON))
	if err != nil {
		return "", fmt.Errorf("invalid Profile")
	}
	data, err := config.ExportProfileDocument(profile)
	if err != nil {
		return "", err
	}
	var value interface{}
	if err := json.Unmarshal(data, &value); err != nil {
		return "", err
	}
	redactDocumentSecrets(value)
	value.(map[string]interface{})["xdial"].(map[string]interface{})["requires_input"] = true
	data, err = json.MarshalIndent(value, "", "  ")
	return string(data), err
}

func redactDocumentSecrets(value interface{}) {
	switch value := value.(type) {
	case map[string]interface{}:
		for key, child := range value {
			lower := strings.ToLower(key)
			if lower == "path" {
				if path, ok := child.(string); ok {
					value[key] = redactPathQuery(path)
				}
				continue
			}
			if lower == "plugin_opts" {
				if options, ok := child.(string); ok {
					plugin, _ := value["plugin"].(string)
					value[key] = redactSIP003Options(plugin, options)
				}
				continue
			}
			if strings.Contains(lower, "password") || strings.Contains(lower, "private_key") || strings.Contains(lower, "auth_key") || strings.Contains(lower, "token") || lower == "key" || lower == "key_path" || lower == "certificate" || lower == "certificate_path" || lower == "headers" || lower == "username" || lower == "uuid" || lower == "vmess_uuid" {
				switch child.(type) {
				case map[string]interface{}:
					value[key] = map[string]interface{}{}
				case []interface{}:
					value[key] = []interface{}{}
				default:
					value[key] = ""
				}
				continue
			}
			// Source URLs can carry credentials in path, query or user info.
			if lower == "url" || strings.HasSuffix(lower, "_url") {
				switch child.(type) {
				case map[string]interface{}:
					value[key] = map[string]interface{}{}
				case []interface{}:
					value[key] = []interface{}{}
				default:
					value[key] = ""
				}
				continue
			}
			redactDocumentSecrets(child)
		}
	case []interface{}:
		for _, child := range value {
			redactDocumentSecrets(child)
		}
	}
}

// ParseQuery has already URL-decoded the name. Match credential names
// across vendor prefixes and separators without rewriting safe query keys.
func isCredentialQueryKey(key string) bool {
	name := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, key)
	switch name {
	case "key", "pass", "auth", "sign":
		return true
	}
	for _, field := range []string{
		"token", "password", "secret", "authorization", "signature", "credential",
		"privatekey", "apikey", "authkey", "accesskey", "signingkey", "sessionkey",
	} {
		if strings.Contains(name, field) {
			return true
		}
	}
	return false
}

func redactPathQuery(path string) string {
	// Fragments aren't sent to the server. If either part is malformed, keep
	// only the path, never the original query or a partially parsed result.
	path, _, _ = strings.Cut(path, "#")
	base, raw, found := strings.Cut(path, "?")
	if !found {
		return base
	}
	if _, err := url.Parse(path); err != nil {
		return base
	}
	query, err := url.ParseQuery(raw)
	if err != nil {
		return base
	}
	for key := range query {
		if isCredentialQueryKey(key) {
			query.Del(key)
		}
	}
	if safe := query.Encode(); safe != "" {
		return base + "?" + safe
	}
	return base
}

func redactSIP003Options(plugin, options string) string {
	values, err := config.DecodeSIP003Options(options)
	if err != nil || config.ValidateSIP003Options(plugin, values) != nil {
		return ""
	}
	if path, ok := values["path"]; ok {
		values["path"] = redactPathQuery(path)
	}
	return config.EncodeSIP003Options(values)
}

func ValidateProfileDocument(profileJSON string) error {
	profile, err := config.ParseProfile([]byte(profileJSON))
	if err != nil {
		return fmt.Errorf("invalid Profile")
	}
	if err := config.ValidateDocumentProfile(profile); err != nil {
		return err
	}
	return validateProfileNativeOptions(profile)
}

func ProfileStoragePath(profileJSON, basePath string) (string, error) {
	profile, err := config.ParseProfile([]byte(profileJSON))
	if err != nil {
		return "", fmt.Errorf("invalid Profile")
	}
	return config.ProfileDataPath(profile, basePath)
}

func CloneProfile(profileJSON, namespace string) (string, error) {
	profile, err := config.ParseProfile([]byte(profileJSON))
	if err != nil {
		return "", fmt.Errorf("invalid Profile")
	}
	result := config.CloneProfile(profile, namespace)
	encoded, err := json.Marshal(result)
	return string(encoded), err
}

// ReimportProfileScenario uses only app-owned saved content. No network, vault
// access or connection lifecycle is involved in this bridge.
func ReimportProfileScenario(profileJSON, scenarioID, namespace string) (string, error) {
	profile, err := config.ParseProfile([]byte(profileJSON))
	if err != nil {
		return "", err
	}
	result, err := config.ReimportScenario(profile, scenarioID, namespace)
	if err != nil {
		return "", err
	}
	if err := validateProfileNativeOptions(result); err != nil {
		return "", err
	}
	encoded, err := json.Marshal(result)
	return string(encoded), err
}

func validateProfileNativeOptions(profile *config.Profile) error {
	ctx := boxContext(context.Background())
	for _, line := range profile.Lines {
		if err := config.ValidateNativeLineOptions(&line); err != nil {
			return err
		}
		outbound := config.LineOutbound(&line)
		if outbound == nil {
			continue
		} // Draft credentials are checked before connection.
		data, err := json.Marshal(outbound)
		if err != nil {
			return fmt.Errorf("invalid native outbound")
		}
		if _, err := sbjson.UnmarshalExtendedContext[option.Outbound](ctx, data); err != nil {
			return fmt.Errorf("unsupported or invalid native options for %s: %w", line.Type, err)
		}
	}
	return nil
}

// CompactProfileRuleSets is a local, side-effect-free migration. Comparing the
// execution fingerprints protects ordering, DNS and application attribution.
func CompactProfileRuleSets(profileJSON string) (string, error) {
	profile, err := config.ParseProfile([]byte(profileJSON))
	if err != nil {
		return "", err
	}
	before, err := config.BuildConnectionPlan(profile)
	if err != nil {
		return "", err
	}
	compacted, err := config.CompactProfileRuleSets(profile)
	if err != nil {
		return "", err
	}
	after, err := config.BuildConnectionPlan(compacted)
	if err != nil {
		return "", err
	}
	if before.ConfigurationFingerprint != after.ConfigurationFingerprint {
		return "", fmt.Errorf("compaction would change runtime configuration")
	}
	encoded, err := json.Marshal(compacted)
	return string(encoded), err
}

// SeparateImportedRuleResources verifies all existing Scenarios, including local
// additions. It never opens a Line, downloads resources or accesses storage.
func SeparateImportedRuleResources(profileJSON string) (string, error) {
	profile, err := config.ParseProfile([]byte(profileJSON))
	if err != nil {
		return "", err
	}
	separated, err := config.SeparateImportedRuleResources(profile)
	if err != nil {
		return "", err
	}
	for _, scene := range profile.Scenarios {
		beforeProfile, afterProfile := *profile, *separated
		beforeProfile.ActiveScenarioID, afterProfile.ActiveScenarioID = scene.ID, scene.ID
		before, err := config.BuildConnectionPlan(&beforeProfile)
		if err != nil {
			return "", err
		}
		after, err := config.BuildConnectionPlan(&afterProfile)
		if err != nil {
			return "", err
		}
		if before.ConfigurationFingerprint != after.ConfigurationFingerprint {
			return "", fmt.Errorf("migration would change a Scenario's runtime configuration")
		}
	}
	encoded, err := json.Marshal(separated)
	return string(encoded), err
}

// GroupProfileRulesByDestination migrates the document, verifies every Scenario,
// and performs no network or storage operations.
func GroupProfileRulesByDestination(profileJSON, referenceScenarioID string) (string, error) {
	profile, err := config.ParseProfile([]byte(profileJSON))
	if err != nil {
		return "", err
	}
	grouped, err := config.GroupProfileRulesByDestination(profile, referenceScenarioID)
	if err != nil {
		return "", err
	}
	for _, scene := range profile.Scenarios {
		beforeProfile, afterProfile := *profile, *grouped
		beforeProfile.ActiveScenarioID, afterProfile.ActiveScenarioID = scene.ID, scene.ID
		before, err := config.BuildConnectionPlan(&beforeProfile)
		if err != nil {
			return "", err
		}
		after, err := config.BuildConnectionPlan(&afterProfile)
		if err != nil {
			return "", err
		}
		if before.ConfigurationFingerprint != after.ConfigurationFingerprint {
			return "", fmt.Errorf("grouping would change a Scenario's runtime configuration")
		}
	}
	encoded, err := json.Marshal(grouped)
	return string(encoded), err
}
