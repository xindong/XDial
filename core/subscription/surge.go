package subscription

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/kafeifei/xdial/core/config"
)

func parseSurge(content string) (*ParseResult, error) {
	lines := strings.Split(content, "\n")
	sections := extractSurgeSections(lines)

	proxyLines := sections["Proxy"]
	if len(proxyLines) == 0 {
		return nil, fmt.Errorf("no [Proxy] section found")
	}

	var results []config.Line
	var warnings []config.SubscriptionRule
	rejectedPlugins := map[string]bool{}
	for index, line := range proxyLines {
		ln, ok := surgeLineToLine(line)
		if ok {
			results = append(results, ln)
		} else {
			if ln.Name != "" {
				rejectedPlugins[ln.Name] = true
			}
			// An invalid entry may be a URI or a credential containing "=".
			name := fmt.Sprintf("line %d", index+1)
			warnings = append(warnings, unsupportedProxyWarning(name, "surge-proxy"))
		}
	}
	if len(results) == 0 {
		return nil, fmt.Errorf("no supported proxies found")
	}

	var groups []config.ProxyGroup
	for _, line := range sections["Proxy Group"] {
		g, ok := surgeLineToGroup(line)
		if ok {
			groups = append(groups, g)
		}
	}
	pruneUnsupportedPluginMembers(results, groups, rejectedPlugins)

	var rules []config.SubscriptionRule
	for _, line := range sections["Rule"] {
		r, ok := surgeLineToRule(line)
		if ok {
			rules = append(rules, r)
		}
	}

	return &ParseResult{Lines: results, ProxyGroups: groups, Rules: rules, ImportWarnings: warnings}, nil
}

func extractSurgeSections(lines []string) map[string][]string {
	sections := map[string][]string{}
	currentSection := ""

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			currentSection = trimmed[1 : len(trimmed)-1]
			continue
		}
		if currentSection == "" {
			continue
		}
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "//") {
			continue
		}
		sections[currentSection] = append(sections[currentSection], trimmed)
	}
	return sections
}

// Surge Proxy Group: Name = type, member1, member2, ...
// e.g. Netflix = select, Hong Kong 01, USA San Jose 01, url = http://...
func surgeLineToGroup(line string) (config.ProxyGroup, bool) {
	eqIdx := strings.Index(line, "=")
	if eqIdx < 0 {
		return config.ProxyGroup{}, false
	}
	name := strings.TrimSpace(line[:eqIdx])
	rest := strings.TrimSpace(line[eqIdx+1:])

	parts := splitSurgeFields(rest)
	if len(parts) < 2 {
		return config.ProxyGroup{}, false
	}

	typ := strings.ToLower(surgeFieldTokenValue(parts[0]))
	g := config.ProxyGroup{
		Name: name,
		Type: typ,
	}

	for _, p := range parts[1:] {
		p = surgeFieldTokenValue(p)
		if p == "" {
			continue
		}
		// key=value 参数（url, interval 等）
		if i := strings.Index(p, "="); i > 0 {
			k := strings.TrimSpace(p[:i])
			v := surgeFieldValue(p[i+1:])
			switch strings.ToLower(k) {
			case "url":
				g.URL = v
			case "interval":
				if n, err := strconv.Atoi(v); err == nil {
					g.Interval = n
				}
			}
			continue
		}
		g.Proxies = append(g.Proxies, p)
	}

	return g, len(g.Proxies) > 0
}

// Surge Rule: TYPE,value,group[,options]
// e.g. RULE-SET,https://...,Netflix,update-interval=86400
// e.g. DOMAIN-SUFFIX,google.com,Proxies
// e.g. GEOIP,CN,Direct
// e.g. FINAL,Final
func surgeLineToRule(line string) (config.SubscriptionRule, bool) {
	parts := strings.SplitN(line, ",", 4)
	if len(parts) < 2 {
		return config.SubscriptionRule{}, false
	}

	typ := strings.TrimSpace(parts[0])
	switch typ {
	case "FINAL":
		group := strings.TrimSpace(parts[1])
		return config.SubscriptionRule{Type: typ, Group: group}, true
	default:
		if len(parts) < 3 {
			return config.SubscriptionRule{}, false
		}
		value := strings.TrimSpace(parts[1])
		group := strings.TrimSpace(parts[2])
		options := ""
		if len(parts) == 4 {
			options = strings.TrimSpace(parts[3])
		}
		return config.SubscriptionRule{Type: typ, Value: value, Group: group, Options: options}, true
	}
}

// Surge format: Name = type, server, port, key=value, key=value, ...
func surgeLineToLine(line string) (config.Line, bool) {
	eqIdx := strings.Index(line, "=")
	if eqIdx < 0 {
		return config.Line{}, false
	}
	name := strings.TrimSpace(line[:eqIdx])
	rest := strings.TrimSpace(line[eqIdx+1:])

	parts := splitSurgeFields(rest)
	if len(parts) == 1 && strings.EqualFold(strings.TrimSpace(parts[0]), "direct") {
		return config.Line{ID: shortID(), Name: name, Type: config.LineTypeDirect, Enabled: true}, true
	}
	if len(parts) < 3 {
		return config.Line{}, false
	}

	typ := strings.ToLower(surgeFieldTokenValue(parts[0]))
	server := surgeFieldTokenValue(parts[1])
	portNum, err := strconv.Atoi(surgeFieldTokenValue(parts[2]))
	if err != nil || server == "" {
		return config.Line{}, false
	}

	kvs := make(map[string]string)
	if len(parts) > 3 {
		lastKey := ""
		for _, kv := range parts[3:] {
			// 普通分隔空格可以去掉；制表符等控制字符必须保留下来，交给
			// AnyTLS 的同源 ALPN 校验拒绝，不能清洗成另一个合法协议名。
			kv = strings.Trim(kv, " ")
			if i := strings.Index(kv, "="); i > 0 {
				lastKey = strings.ToLower(strings.TrimSpace(kv[:i]))
				kvs[lastKey] = surgeFieldValue(kv[i+1:])
			} else if lastKey == "alpn" {
				// Surge 风格是逗号分隔参数；兼容 alpn=h2,http/1.1 时，
				// 没有 "=" 的紧邻项只能是上一项 ALPN 列表的延续。
				kvs[lastKey] += "," + kv
			}
		}
	}

	base := config.Line{
		ID:      shortID(),
		Name:    name,
		Enabled: true,
	}

	switch typ {
	case "ss", "shadowsocks", "custom":
		base.Type = config.LineTypeShadowsocks
		base.SSServer = server
		base.SSPort = portNum
		base.SSMethod = kvs["encrypt-method"]
		base.SSPass = kvs["password"]
		if plugin := kvs["plugin"]; plugin != "" {
			name, options, ok := normalizeSSPlugin(plugin, kvs["plugin-opts"])
			if !ok {
				return base, false // Retain the declared name for group reference cleanup.
			}
			base.NativeOptions = marshalNativeOptions(map[string]interface{}{"plugin": name, "plugin_opts": options})
		}
		return base, true

	case "vmess":
		base.Type = config.LineTypeVMess
		base.VMessServer = server
		base.VMessPort = portNum
		base.VMessUUID = kvs["username"]
		if kvs["vmess-aead"] == "true" {
			base.VMessAltID = 0
		}
		base.TFO = kvs["tfo"] == "true"
		// Surge's udp-relay enables UDP for the node. It is not sing-box's
		// udp_over_tcp transport and must not be translated to that option.
		base.NativeOptions = surgeVMessNativeOptions(kvs)
		return base, true

	case "trojan":
		base.Type = config.LineTypeTrojan
		base.TrojanServer = server
		base.TrojanPort = portNum
		base.TrojanPassword = kvs["password"]
		sni := kvs["sni"]
		if sni == "" {
			sni = server
		}
		base.TrojanSNI = sni
		base.TFO = kvs["tfo"] == "true"
		base.NativeOptions = surgeTrojanNativeOptions(kvs)
		return base, true

	case "anytls":
		base.Type = config.LineTypeAnyTLS
		base.AnyTLSServer = server
		base.AnyTLSPort = portNum
		base.AnyTLSPassword = kvs["password"]
		sni := kvs["sni"]
		if sni == "" {
			sni = kvs["server-name"]
		}
		if sni == "" {
			sni = kvs["servername"]
		}
		if sni == "" {
			sni = server
		}
		base.AnyTLSSNI = sni

		base.AnyTLSClientFingerprint = normalizeAnyTLSFingerprint(kvs["client-fingerprint"])
		rawALPN, valid := splitAnyTLSALPN(kvs["alpn"])
		if !valid {
			return config.Line{}, false
		}
		base.AnyTLSALPN = normalizeAnyTLSALPN(rawALPN)

		if value, exists := kvs["idle-session-check-interval"]; exists {
			seconds, valid := parseAnyTLSSessionSeconds(value)
			if !valid {
				return config.Line{}, false
			}
			base.AnyTLSIdleSessionCheckInterval = seconds
		}
		if value, exists := kvs["idle-session-timeout"]; exists {
			seconds, valid := parseAnyTLSSessionSeconds(value)
			if !valid {
				return config.Line{}, false
			}
			base.AnyTLSIdleSessionTimeout = seconds
		}
		if value, exists := kvs["min-idle-session"]; exists {
			count, valid := parseAnyTLSMinIdleSession(value)
			if !valid {
				return config.Line{}, false
			}
			base.AnyTLSMinIdleSession = count
		}

		var ok bool
		base.AllowInsecure, ok = surgeOptionalBool(kvs, "skip-cert-verify")
		if !ok {
			return config.Line{}, false
		}
		base.UDP, ok = surgeOptionalBool(kvs, "udp", "udp-relay")
		if !ok {
			return config.Line{}, false
		}
		if !config.LineHasUsableOutbound(&base) {
			return config.Line{}, false
		}
		base.TFO, ok = surgeOptionalBool(kvs, "tfo")
		if !ok {
			return config.Line{}, false
		}
		return base, true

	default:
		return config.Line{}, false
	}
}

func surgeVMessNativeOptions(kvs map[string]string) []byte {
	options := map[string]interface{}{}
	if kvs["tls"] == "true" {
		tls := map[string]interface{}{"enabled": true}
		if kvs["sni"] != "" {
			tls["server_name"] = kvs["sni"]
		}
		if kvs["skip-cert-verify"] == "true" {
			tls["insecure"] = true
		}
		options["tls"] = tls
	}
	if kvs["network"] == "ws" {
		transport := map[string]interface{}{"type": "ws"}
		if kvs["ws-path"] != "" {
			transport["path"] = kvs["ws-path"]
		}
		if headers := surgeWSHeaders(kvs["ws-headers"]); len(headers) > 0 {
			transport["headers"] = headers
		}
		options["transport"] = transport
	} else if kvs["network"] == "grpc" {
		transport := map[string]interface{}{"type": "grpc"}
		if kvs["grpc-service-name"] != "" {
			transport["service_name"] = kvs["grpc-service-name"]
		}
		options["transport"] = transport
	}
	return marshalNativeOptions(options)
}

func surgeTrojanNativeOptions(kvs map[string]string) []byte {
	if kvs["network"] != "ws" {
		return nil
	}
	transport := map[string]interface{}{"type": "ws"}
	if kvs["ws-path"] != "" {
		transport["path"] = kvs["ws-path"]
	}
	if headers := surgeWSHeaders(kvs["ws-headers"]); len(headers) > 0 {
		transport["headers"] = headers
	}
	return marshalNativeOptions(map[string]interface{}{"transport": transport})
}

func surgeWSHeaders(value string) map[string]string {
	result := map[string]string{}
	for _, entry := range strings.FieldsFunc(value, func(r rune) bool { return r == ';' || r == '|' }) {
		key, val, ok := strings.Cut(strings.TrimSpace(entry), ":")
		if ok && strings.TrimSpace(key) != "" {
			result[strings.TrimSpace(key)] = strings.TrimSpace(val)
		}
	}
	return result
}

// splitSurgeFields separates comma-delimited fields while preserving commas
// inside quoted values, such as password="part one,part two".
func splitSurgeFields(value string) []string {
	var fields []string
	start := 0
	var quote rune
	escaped := false
	fieldStarted := false
	seenEquals := false
	valueStarted := false
	for i, r := range value {
		if escaped {
			escaped = false
			continue
		}
		if quote != 0 && r == '\\' {
			escaped = true
			continue
		}
		if r == '\'' || r == '"' {
			if quote == 0 && (!fieldStarted || (seenEquals && !valueStarted)) {
				quote = r
				if seenEquals {
					valueStarted = true
				} else {
					fieldStarted = true
				}
			} else if quote == r {
				quote = 0
			}
			continue
		}
		if r == ',' && quote == 0 {
			fields = append(fields, value[start:i])
			start = i + 1
			fieldStarted = false
			seenEquals = false
			valueStarted = false
			continue
		}
		if r == '=' && quote == 0 && !seenEquals {
			seenEquals = true
			continue
		}
		if r != ' ' {
			fieldStarted = true
			if seenEquals {
				valueStarted = true
			}
		}
	}
	return append(fields, value[start:])
}

func surgeFieldValue(value string) string {
	value = strings.Trim(value, " ")
	if len(value) >= 2 && ((value[0] == '"' && value[len(value)-1] == '"') ||
		(value[0] == '\'' && value[len(value)-1] == '\'')) {
		if unquoted, err := strconv.Unquote(value); err == nil {
			return unquoted
		}
		return value[1 : len(value)-1]
	}
	return value
}

func surgeFieldTokenValue(value string) string {
	value = strings.TrimSpace(value)
	if len(value) >= 2 && ((value[0] == '"' && value[len(value)-1] == '"') ||
		(value[0] == '\'' && value[len(value)-1] == '\'')) {
		if unquoted, err := strconv.Unquote(value); err == nil {
			return unquoted
		}
		return value[1 : len(value)-1]
	}
	return value
}

func surgeOptionalBool(values map[string]string, keys ...string) (bool, bool) {
	for _, key := range keys {
		if value, exists := values[key]; exists {
			return parseOptionalBool(value)
		}
	}
	return false, true
}
