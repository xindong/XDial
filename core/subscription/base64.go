package subscription

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/kafeifei/xdial/core/config"
)

func parseBase64(content string) (*ParseResult, error) {
	decoded := tryBase64Decode(strings.TrimSpace(content))
	textLines := strings.Split(decoded, "\n")

	var results []config.Line
	var warnings []config.SubscriptionRule
	for _, line := range textLines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		ln, ok := uriToLine(line)
		if ok {
			results = append(results, ln)
		} else {
			protocol := unsupportedURIProtocol(line)
			warnings = append(warnings, unsupportedProxyWarning(protocol, protocol))
		}
	}
	if len(results) == 0 {
		return nil, fmt.Errorf("no supported URIs found")
	}
	return &ParseResult{Lines: results, ImportWarnings: warnings}, nil
}

func unsupportedURIProtocol(line string) string {
	if !strings.Contains(line, "://") {
		return "unsupported"
	}
	protocol := strings.TrimSpace(strings.SplitN(line, "://", 2)[0])
	if i := strings.IndexByte(protocol, ':'); i >= 0 {
		protocol = protocol[:i]
	}
	for _, r := range protocol {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return "unsupported"
		}
	}
	if protocol == "" {
		return "unsupported"
	}
	return strings.ToLower(protocol)
}

func tryBase64Decode(s string) string {
	// try standard base64
	if decoded, err := base64.StdEncoding.DecodeString(s); err == nil {
		return string(decoded)
	}
	// try URL-safe base64
	if decoded, err := base64.URLEncoding.DecodeString(s); err == nil {
		return string(decoded)
	}
	// try without padding
	if decoded, err := base64.RawStdEncoding.DecodeString(s); err == nil {
		return string(decoded)
	}
	if decoded, err := base64.RawURLEncoding.DecodeString(s); err == nil {
		return string(decoded)
	}
	return s
}

func uriToLine(uri string) (config.Line, bool) {
	switch {
	case strings.HasPrefix(uri, "ss://"):
		return parseSS(uri)
	case strings.HasPrefix(uri, "vmess://"):
		return parseVMess(uri)
	case strings.HasPrefix(uri, "trojan://"):
		return parseTrojan(uri)
	case strings.HasPrefix(uri, "anytls://"):
		return parseAnyTLS(uri)
	default:
		return config.Line{}, false
	}
}

// ss://base64(method:password)@server:port#name
// or ss://base64(method:password@server:port)#name
func parseSS(uri string) (config.Line, bool) {
	uri = strings.TrimPrefix(uri, "ss://")

	name := ""
	if i := strings.LastIndex(uri, "#"); i >= 0 {
		name, _ = url.QueryUnescape(uri[i+1:])
		uri = uri[:i]
	}

	var method, password, server string
	var port int

	if i := strings.Index(uri, "@"); i >= 0 {
		userInfoEncoded, err := url.PathUnescape(uri[:i])
		if err != nil {
			return config.Line{}, false
		}
		userInfo := decodeSSUserInfo(userInfoEncoded)
		hostPort, err := url.PathUnescape(uri[i+1:])
		if err != nil {
			return config.Line{}, false
		}
		parts := strings.SplitN(userInfo, ":", 2)
		if len(parts) != 2 {
			return config.Line{}, false
		}
		method = parts[0]
		password = parts[1]
		server, port = parseHostPort(hostPort)
	} else {
		encoded, err := url.PathUnescape(uri)
		if err != nil {
			return config.Line{}, false
		}
		decoded := decodeSSUserInfo(encoded)
		if i := strings.Index(decoded, "@"); i >= 0 {
			parts := strings.SplitN(decoded[:i], ":", 2)
			if len(parts) != 2 {
				return config.Line{}, false
			}
			method = parts[0]
			password = parts[1]
			server, port = parseHostPort(decoded[i+1:])
		} else {
			return config.Line{}, false
		}
	}

	if server == "" || port == 0 {
		return config.Line{}, false
	}
	if name == "" {
		name = server
	}

	return config.Line{
		ID:       shortID(),
		Name:     name,
		Type:     config.LineTypeShadowsocks,
		Enabled:  true,
		SSServer: server,
		SSPort:   port,
		SSMethod: method,
		SSPass:   password,
	}, true
}

func decodeSSUserInfo(encoded string) string {
	if strings.Contains(encoded, ":") {
		return encoded
	}
	return tryBase64Decode(encoded)
}

// vmess://base64(json)
// v2rayN format: {"v":"2","ps":"name","add":"server","port":"443","id":"uuid","aid":"0",...}
func parseVMess(uri string) (config.Line, bool) {
	encoded := strings.TrimPrefix(uri, "vmess://")
	decoded := tryBase64Decode(encoded)

	var obj map[string]interface{}
	if err := json.Unmarshal([]byte(decoded), &obj); err != nil {
		return config.Line{}, false
	}

	server := getString(obj, "add")
	portStr := getString(obj, "port")
	uuid := getString(obj, "id")
	name := getString(obj, "ps")

	port, _ := strconv.Atoi(portStr)
	if server == "" || port == 0 || uuid == "" {
		return config.Line{}, false
	}
	if name == "" {
		name = server
	}

	aid, _ := strconv.Atoi(getString(obj, "aid"))

	line := config.Line{
		ID:          shortID(),
		Name:        name,
		Type:        config.LineTypeVMess,
		Enabled:     true,
		VMessServer: server,
		VMessPort:   port,
		VMessUUID:   uuid,
		VMessAltID:  aid,
	}
	options := map[string]interface{}{}
	if getBool(obj, "tls") || getString(obj, "tls") == "tls" {
		tls := map[string]interface{}{"enabled": true}
		if serverName := getString(obj, "sni"); serverName != "" {
			tls["server_name"] = serverName
		}
		if getBool(obj, "skip-cert-verify") {
			tls["insecure"] = true
		}
		options["tls"] = tls
	}
	network := strings.ToLower(getString(obj, "net"))
	if network == "ws" {
		transport := map[string]interface{}{"type": "ws"}
		if path := getString(obj, "path"); path != "" {
			transport["path"] = path
		}
		if host := getString(obj, "host"); host != "" {
			transport["headers"] = map[string]string{"Host": host}
		}
		options["transport"] = transport
	} else if network == "grpc" {
		transport := map[string]interface{}{"type": "grpc"}
		if service := getString(obj, "serviceName"); service != "" {
			transport["service_name"] = service
		}
		options["transport"] = transport
	}
	line.NativeOptions = marshalNativeOptions(options)
	return line, true
}

// trojan://password@server:port?sni=xxx#name
func parseTrojan(uri string) (config.Line, bool) {
	u, err := url.Parse(uri)
	if err != nil {
		return config.Line{}, false
	}

	password := u.User.Username()
	server := u.Hostname()
	port, _ := strconv.Atoi(u.Port())
	name, _ := url.QueryUnescape(u.Fragment)
	sni := u.Query().Get("sni")

	if server == "" || port == 0 || password == "" {
		return config.Line{}, false
	}
	if sni == "" {
		sni = server
	}
	if name == "" {
		name = server
	}

	line := config.Line{
		ID:             shortID(),
		Name:           name,
		Type:           config.LineTypeTrojan,
		Enabled:        true,
		TrojanServer:   server,
		TrojanPort:     port,
		TrojanPassword: password,
		TrojanSNI:      sni,
	}
	query := u.Query()
	if query.Get("type") == "ws" {
		transport := map[string]interface{}{"type": "ws"}
		if path := query.Get("path"); path != "" {
			transport["path"] = path
		}
		if host := query.Get("host"); host != "" {
			transport["headers"] = map[string]string{"Host": host}
		}
		line.NativeOptions = marshalNativeOptions(map[string]interface{}{"transport": transport})
	}
	return line, true
}

// anytls://password@server:port?sni=xxx&insecure=1#name
func parseAnyTLS(uri string) (config.Line, bool) {
	u, err := url.Parse(uri)
	if err != nil || u.User == nil {
		return config.Line{}, false
	}

	password := u.User.Username()
	if password == "" {
		password, _ = u.User.Password()
	}
	server := u.Hostname()
	port, _ := strconv.Atoi(u.Port())
	name, _ := url.QueryUnescape(u.Fragment)
	query := u.Query()
	sni := firstQueryValue(query, "sni", "peer", "server_name", "servername")

	if server == "" || port == 0 || password == "" {
		return config.Line{}, false
	}
	if sni == "" {
		sni = server
	}
	if name == "" {
		name = server
	}

	fingerprint := normalizeAnyTLSFingerprint(firstQueryValue(
		query,
		"client-fingerprint",
		"client_fingerprint",
		"fingerprint",
		"fp",
	))
	alpn, ok := anyTLSQueryALPN(query)
	if !ok {
		return config.Line{}, false
	}

	line := config.Line{
		ID:                      shortID(),
		Name:                    name,
		Type:                    config.LineTypeAnyTLS,
		Enabled:                 true,
		AnyTLSServer:            server,
		AnyTLSPort:              port,
		AnyTLSPassword:          password,
		AnyTLSSNI:               sni,
		AnyTLSClientFingerprint: fingerprint,
		AnyTLSALPN:              alpn,
	}
	if value, exists := firstQueryEntry(
		query,
		"idle-session-check-interval",
		"idle_session_check_interval",
	); exists {
		seconds, valid := parseAnyTLSSessionSeconds(value)
		if !valid {
			return config.Line{}, false
		}
		line.AnyTLSIdleSessionCheckInterval = seconds
	}
	if value, exists := firstQueryEntry(
		query,
		"idle-session-timeout",
		"idle_session_timeout",
	); exists {
		seconds, valid := parseAnyTLSSessionSeconds(value)
		if !valid {
			return config.Line{}, false
		}
		line.AnyTLSIdleSessionTimeout = seconds
	}
	if value, exists := firstQueryEntry(
		query,
		"min-idle-session",
		"min_idle_session",
	); exists {
		count, valid := parseAnyTLSMinIdleSession(value)
		if !valid {
			return config.Line{}, false
		}
		line.AnyTLSMinIdleSession = count
	}

	line.AllowInsecure, ok = anyTLSQueryBool(
		query,
		"insecure",
		"allow_insecure",
		"allowInsecure",
		"skip-cert-verify",
	)
	if !ok {
		return config.Line{}, false
	}
	line.UDP, ok = anyTLSQueryBool(query, "udp", "udp-relay")
	if !ok {
		return config.Line{}, false
	}
	if !config.LineHasUsableOutbound(&line) {
		return config.Line{}, false
	}
	line.TFO, ok = anyTLSQueryBool(query, "tfo")
	if !ok {
		return config.Line{}, false
	}
	return line, true
}

func firstQueryValue(values url.Values, keys ...string) string {
	value, _ := firstQueryEntry(values, keys...)
	return value
}

func firstQueryEntry(values url.Values, keys ...string) (string, bool) {
	for _, key := range keys {
		if entries, exists := values[key]; exists && len(entries) > 0 {
			return entries[0], true
		}
	}
	return "", false
}

func anyTLSQueryBool(values url.Values, keys ...string) (bool, bool) {
	value, exists := firstQueryEntry(values, keys...)
	if !exists {
		return false, true
	}
	return parseOptionalBool(value)
}

func anyTLSQueryALPN(values url.Values) ([]string, bool) {
	rawValues, exists := values["alpn"]
	if !exists {
		return nil, true
	}
	var protocols []string
	for _, rawValue := range rawValues {
		items, valid := splitAnyTLSALPN(rawValue)
		if !valid {
			return nil, false
		}
		protocols = append(protocols, items...)
	}
	return normalizeAnyTLSALPN(protocols), true
}

func parseHostPort(s string) (string, int) {
	if host, port, err := net.SplitHostPort(s); err == nil {
		n, _ := strconv.Atoi(port)
		return strings.TrimPrefix(strings.TrimSuffix(host, "]"), "["), n
	}
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		return strings.TrimSuffix(strings.TrimPrefix(s, "["), "]"), 0
	}
	if i := strings.LastIndex(s, ":"); i >= 0 {
		host := s[:i]
		port, _ := strconv.Atoi(s[i+1:])
		return strings.TrimPrefix(strings.TrimSuffix(host, "]"), "["), port
	}
	return s, 0
}
