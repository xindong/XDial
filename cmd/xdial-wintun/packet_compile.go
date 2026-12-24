//go:build windows

package main

import (
	"context"
	"encoding/base64"
	"net"
	"sync"
	"time"

	"github.com/kafeifei/xdial/core/libbox"
	"github.com/kafeifei/xdial/core/subscription"
)

// The packet engine is built only for the Windows client, so it never enters
// another platform's Libbox build.
const packetCompiler = true

// Nil keeps compilation offline: only the bundled employee rules are used.
// The public worker sets it before sign-in, so URL rule sets are fetched
// directly over the original network, once per worker process. Stopping the
// worker cancels ctx and any download in progress.
var packetFetch func(string, int64) ([]byte, error)

// packetShare is the reviewed local SOCKS5 port of this worker's dial, or 0.
// Only the home worker sets it, after the request passed review.
var packetShare int

func ruleDownloader(ctx context.Context, cache map[string][]byte) func(string, int64) ([]byte, error) {
	dial := (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	var mu sync.Mutex
	var total int64
	return func(url string, limit int64) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		if data, ok := cache[url]; ok && int64(len(data)) <= limit {
			return data, nil
		}
		data, e := subscription.FetchStrictBytesWithNetworkContext(ctx, url, limit, net.DefaultResolver.LookupNetIP, dial)
		if e != nil {
			return nil, e
		}
		total += int64(len(data))
		if total > maxPreparedBytes/2 {
			return nil, errPacketRules
		}
		cache[url] = data
		return data, nil
	}
}

func compilePacket(raw, dir, name string, dns []string, mtu int, resources map[string]string) (string, error) {
	return compileWithFetch(raw, dir, name, dns, mtu, resources, packetFetch)
}
func compileWithFetch(raw, dir, name string, dns []string, mtu int, resources map[string]string, fetch func(string, int64) ([]byte, error)) (string, error) {
	data := make(map[string][]byte)
	for u, encoded := range resources {
		v, e := base64.StdEncoding.DecodeString(encoded)
		if e != nil {
			return "", errPacketRules
		}
		data[u] = v
	}
	generated, e := libbox.CompileWintunPacket(raw, dir, name, mtu, dns, data, fetch)
	if e != nil {
		return "", errPacketRules
	}
	if packetShare != 0 {
		if generated, e = shareSOCKS(generated, packetShare); e != nil {
			return "", errPacketRules
		}
	}
	return generated, nil
}
