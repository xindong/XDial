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
