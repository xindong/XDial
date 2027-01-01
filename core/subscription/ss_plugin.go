package subscription

import (
	"fmt"
	"strings"

	"github.com/kafeifei/xdial/core/config"
)

// normalizeSSPlugin converts subscription syntax to sing-box SIP003 options.
func normalizeSSPlugin(name string, raw interface{}) (string, string, bool) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "obfs" {
		name = "obfs-local"
	}

	values := map[string]string{}
	switch value := raw.(type) {
	case string:
		// Surge also uses pipes to separate options.
		var err error
		values, err = config.DecodeSIP003Options(strings.ReplaceAll(value, "|", ";"))
		if err != nil {
			return "", "", false
		}
	case map[string]interface{}:
		for key, v := range value {
			switch v.(type) {
			case string, bool, int:
				values[key] = fmt.Sprint(v)
			default:
				return "", "", false
			}
		}
	case nil:
	default:
		return "", "", false
	}

	converted := map[string]string{}
	for key, value := range values {
		key = strings.ReplaceAll(strings.ToLower(strings.TrimSpace(key)), "_", "-")
		switch name {
		case "obfs-local":
			switch key {
			case "mode":
				key = "obfs"
			case "host":
				key = "obfs-host"
			}
		case "v2ray-plugin":
			switch key {
			case "mux":
				if strings.EqualFold(value, "true") {
					value = "1"
				} else if strings.EqualFold(value, "false") {
					value = "0"
				}
			case "tls":
				if strings.EqualFold(value, "false") {
					continue // sing-box enables TLS on presence.
				}
				if strings.EqualFold(value, "true") || value == "1" {
					value = "true"
				}
			}
		}
		if _, duplicate := converted[key]; duplicate {
			return "", "", false
		}
		converted[key] = value
	}
	if config.ValidateSIP003Options(name, converted) != nil {
		return "", "", false
	}
	return name, config.EncodeSIP003Options(converted), true
}
