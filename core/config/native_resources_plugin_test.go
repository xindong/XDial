package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestValidateNativeLineOptionsRejectsUnsafeSSPluginOptions(t *testing.T) {
	base := Line{Type: LineTypeShadowsocks}
	for _, raw := range []string{
		`{"plugin":"obfs-local","plugin_opts":"cert=/tmp/client.crt"}`,
		`{"plugin":"obfs-local","plugin_opts":"obfs=http;obfs-host=cdn.example"}`,
		`{"plugin":"v2ray-plugin","plugin_opts":"tls=false;mode=websocket"}`,
	} {
		line := base
		line.NativeOptions = json.RawMessage(raw)
		err := ValidateNativeLineOptions(&line)
		if strings.Contains(raw, "obfs-host") {
			if err != nil {
				t.Fatalf("safe plugin options rejected: %v", err)
			}
		} else if err == nil {
			t.Fatalf("unsafe plugin options accepted: %s", raw)
		}
	}
}

func TestValidateNativeLineOptionsRejectsPluginOnOtherProtocols(t *testing.T) {
	line := Line{Type: LineTypeVMess, NativeOptions: json.RawMessage(`{"plugin":"obfs-local","plugin_opts":"obfs=http"}`)}
	if err := ValidateNativeLineOptions(&line); err == nil {
		t.Fatal("Shadowsocks plugin accepted on VMess")
	}
}

func TestCachedSubscriptionOmitsV2RayPluginQUICOutbound(t *testing.T) {
	websocket := Line{
		ID: "ws", Name: "WebSocket", Enabled: true, Type: LineTypeShadowsocks,
		SSServer: "ss.example", SSPort: 443, SSMethod: "aes-128-gcm", SSPass: "fixture",
		NativeOptions: json.RawMessage(`{"plugin":"v2ray-plugin","plugin_opts":"mode=websocket"}`),
	}
	quic := websocket
	quic.ID, quic.Name = "quic", "QUIC"
	quic.NativeOptions = json.RawMessage(`{"plugin":"v2ray-plugin","plugin_opts":"mode=quic"}`)
	subscription := Subscription{
		ID: "cached", Enabled: true, Strategy: "selector",
		Lines: []Line{quic, websocket},
		ProxyGroups: []ProxyGroup{{
			Name: "Proxy", Type: "select", Proxies: []string{"QUIC", "WebSocket"}, Selected: "QUIC",
		}},
	}
	outbounds, mainTag, _ := buildSubscriptionOutbounds(&subscription, PlatformNE)
	if len(outbounds) != 2 || outbounds[0]["tag"] != "proxy-cached-ws" || outbounds[1]["tag"] != mainTag {
		t.Fatal("expected a WebSocket outbound and its selector")
	}
	members, ok := outbounds[1]["outbounds"].([]string)
	if !ok || len(members) != 1 || members[0] != "proxy-cached-ws" || outbounds[1]["default"] == "proxy-cached-quic" {
		t.Fatalf("selector did not omit QUIC: %+v", outbounds[1])
	}
}
