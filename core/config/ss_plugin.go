package config

import (
	"fmt"
	"sort"
	"strings"

	"github.com/sagernet/sing-box/transport/sip003"
)

// DecodeSIP003Options uses the same escaping rules as the outbound. Never
// propagate parser errors containing the original (possibly secret) input.
func DecodeSIP003Options(raw string) (map[string]string, error) {
	args, err := sip003.ParsePluginOptions(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid Shadowsocks plugin options")
	}
	values := make(map[string]string, len(args))
	for key, list := range args {
		if len(list) != 1 {
			return nil, fmt.Errorf("duplicate Shadowsocks plugin option")
		}
		values[key] = list[0]
	}
	return values, nil
}

var sip003Escaper = strings.NewReplacer("\\", "\\\\", ";", "\\;", "=", "\\=")

func EncodeSIP003Options(values map[string]string) string {
	parts := make([]string, 0, len(values))
	for key, value := range values {
		parts = append(parts, sip003Escaper.Replace(key)+"="+sip003Escaper.Replace(value))
	}
	sort.Strings(parts)
	return strings.Join(parts, ";")
}

// ValidateSIP003Options only allows built-in plugin modes and options supported by XDial.
func ValidateSIP003Options(plugin string, values map[string]string) error {
	switch plugin {
	case "obfs-local":
		for key, val := range values {
			if key != "obfs-host" && !(key == "obfs" && (val == "http" || val == "tls")) {
				return fmt.Errorf("unsupported obfs-local option")
			}
		}
	case "v2ray-plugin":
		for key, val := range values {
			switch key {
			case "host", "path":
				continue
			case "mode":
				// XDial builds omit sing-box's with_quic tag.
				if val == "websocket" {
					continue
				}
			case "tls":
				if val == "true" {
					continue
				}
			case "mux":
				if val == "0" || val == "1" {
					continue
				}
			}
			return fmt.Errorf("unsupported v2ray-plugin option")
		}
	default:
		return fmt.Errorf("unsupported Shadowsocks plugin")
	}
	return nil
}
