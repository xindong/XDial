package main

import (
	"encoding/json"
	"net/netip"
	"testing"
)

func TestPreparedSceneResources(t *testing.T) {
	r := sceneResources{Hosts: map[string][]netip.Addr{"proxy.example": {netip.MustParseAddr("1.2.3.4")}}, Rules: map[string][]byte{"rule": []byte("data")}}
	data, err := r.encode("profile")
	var got sceneResources
	if err != nil || json.Unmarshal(data, &got) != nil || !got.matches("profile") || got.matches("changed") {
		t.Fatal("wrong snapshot")
	}
	pins, err := resolveProxyServers(t.Context(), proxyEndpoints{hosts: []string{"proxy.example"}}, got.lookup)
	if err != nil || len(pins.servers) != 1 || pins.servers[0].String() != "1.2.3.4" {
		t.Fatal("proxy pin lost", err)
	}
	if _, err = resolveProxyServers(t.Context(), proxyEndpoints{hosts: []string{"other.example"}}, got.lookup); err == nil {
		t.Fatal("missing DNS accepted")
	}
	if b, err := got.fetch("rule", 4); err != nil || string(b) != "data" {
		t.Fatal("lost rules")
	}
	if _, err = got.fetch("rule", 3); err == nil {
		t.Fatal("oversize rule")
	}
	if _, err = got.fetch("missing", 10); err == nil {
		t.Fatal("missing rule")
	}
}
