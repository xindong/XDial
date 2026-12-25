package subscription

import (
	"fmt"
	"sort"
	"strings"
)

// normalizeSSPlugin converts subscription plugin syntax to the small, safe
// SIP003 subset that XDial can preserve. File paths, credentials and unknown
// plugin implementations are rejected instead of being forwarded to sing-box.
func normalizeSSPlugin(name string, raw interface{}) (string, string, bool) {
	name = strings.ToLower(strings.TrimSpace(name))
	switch name {
	case "obfs":
		name = "obfs-local"
	case "obfs-local", "v2ray-plugin":
	default:
		return "", "", false
	}

	values := map[string]string{}
	switch value := raw.(type) {
	case string:
		for _, part := range splitSIP003(value) {
			key, val, ok := strings.Cut(strings.TrimSpace(part), "=")
			if !ok || strings.TrimSpace(key) == "" {
				return "", "", false
			}
			values[strings.ToLower(strings.TrimSpace(key))] = strings.TrimSpace(val)
		}
	case map[string]interface{}:
		for key, value := range value {
			key = strings.ToLower(strings.TrimSpace(key))
			if boolean, ok := value.(bool); ok {
				if key == "tls" {
					if boolean {
						values[key] = "true"
					} else {
						values[key] = "false"
					}
				} else if boolean {
					values[key] = "1"
				} else {
					values[key] = "0"
				}
			} else {
				values[key] = fmt.Sprint(value)
			}
		}
	case nil:
	default:
		return "", "", false
	}

	converted := map[string]string{}
	for key, value := range values {
		key = strings.ReplaceAll(key, "_", "-")
		switch {
		case key == "cert" || key == "certificate" || key == "key" || key == "key-path" ||
			key == "cert-path" || key == "password" || key == "username" || key == "token":
			return "", "", false
		case name == "obfs-local" && key == "mode":
			converted["obfs"] = value
		case name == "obfs-local" && key == "host":
			converted["obfs-host"] = value
		case name == "obfs-local" && (key == "obfs" || key == "obfs-host"):
			converted[key] = value
		case name == "v2ray-plugin" && (key == "mode" || key == "host" || key == "path" || key == "mux"):
			if key == "mux" && (value == "true" || value == "false") {
				if value == "true" {
					value = "1"
				} else {
					value = "0"
				}
			}
			converted[key] = value
		case name == "v2ray-plugin" && key == "tls":
			if strings.EqualFold(value, "true") {
				converted[key] = "true"
			} else if !strings.EqualFold(value, "false") {
				return "", "", false
			}
			if strings.EqualFold(value, "false") {
				delete(converted, key)
			}
		default:
			return "", "", false
		}
	}
	parts := make([]string, 0, len(converted))
	for key, value := range converted {
		parts = append(parts, escapeSIP003(key)+"="+escapeSIP003(value))
	}
	sort.Strings(parts)
	return name, strings.Join(parts, ";"), true
}

func splitSIP003(value string) []string {
	parts := []string{}
	start := 0
	escaped := false
	for i, r := range value {
		if escaped {
			escaped = false
			continue
		}
		if r == '\\' {
			escaped = true
			continue
		}
		if r == ';' || r == '|' {
			parts = append(parts, value[start:i])
			start = i + 1
		}
	}
	return append(parts, value[start:])
}

func escapeSIP003(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `;`, `\;`)
	return strings.ReplaceAll(value, `=`, `\=`)
}
