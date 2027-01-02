package engine

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kafeifei/xdial/core/config"
)

// All sockets terminate on loopback. The strict client still verifies the
// original hostname or IP, follows redirects and checks every resolved address.
func newRuleSetTLSOrigin(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{"rules.example", "cdn.example"},
		IPAddresses: []net.IP{net.ParseIP("93.184.216.34")},
		NotBefore:   time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/redirect":
			http.Redirect(w, req, "https://cdn.example/policy.srs", http.StatusFound)
		case "/policy.json":
			w.Write([]byte(snapshotPolicyB))
		case "/policy.srs":
			w.Write(srsPayload())
		default:
			http.NotFound(w, req)
		}
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	server.StartTLS()
	t.Cleanup(server.Close)
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	old := http.DefaultTransport
	transport := old.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: roots}
	http.DefaultTransport = transport
	t.Cleanup(func() {
		http.DefaultTransport = old
		transport.CloseIdleConnections()
	})
	return server.Listener.Addr().String()
}

func TestStrictDirectUsesSplitDNSBeforeTUNAndDefersAfterCommit(t *testing.T) {
	origin := newRuleSetTLSOrigin(t)
	fetcher := newStrictRuleSetFetcher(nil, nil)
	// The system sends rules.example to the split VPN and the redirect to
	// the default network. Neither choice can be inferred from one interface.
	var lookups, dials atomic.Int32
	fetcher.directLookup = func(_ context.Context, _, host string) ([]netip.Addr, error) {
		lookups.Add(1)
		switch host {
		case "rules.example":
			return []netip.Addr{netip.MustParseAddr("192.0.2.10")}, nil
		case "cdn.example":
			return []netip.Addr{netip.MustParseAddr("192.0.2.20")}, nil
		}
		return nil, fmt.Errorf("unexpected lookup %q", host)
	}
	fetcher.directDial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		want := fmt.Sprintf("192.0.2.%d:443", dials.Add(1)*10)
		if addr != want {
			return nil, fmt.Errorf("wrong destination %s, want %s", addr, want)
		}
		return (&net.Dialer{}).DialContext(ctx, network, origin)
	}
	profile := remotePolicyProfile("https://rules.example/redirect", directRuleSetLine(), config.RuleBinding{LineID: "direct"})
	profile.Lines = append(profile.Lines, ruleFetchProxy("default-proxy"))
	profile.Scenarios[0].DefaultLineID = "default-proxy"
	dir := t.TempDir()
	prepared, _, tasks, err := prepareRuleSetsWithRefresh(t.Context(), profile, dir, fetcher)
	if err != nil || len(tasks) != 0 || lookups.Load() != 2 || dials.Load() != 2 {
		t.Fatalf("strict initial acquisition: %v, lookups=%d dials=%d", err, lookups.Load(), dials.Load())
	}
	cache := strings.TrimPrefix(prepared.RuleSets[0].URL, "file://")
	expireRuleSetCache(t, cache)
	prepared, _, tasks, err = prepareRuleSetsWithRefresh(t.Context(), profile, dir, fetcher)
	if err != nil || len(tasks) != 1 || prepared.RuleSets[0].URL != "file://"+cache {
		t.Fatalf("stale Direct cache: %v, tasks=%v", err, tasks)
	}
	initial, direct, background := splitRuleSetRefreshTasks(prepared, tasks)
	if len(direct) != 1 || len(initial)+len(background) != 0 {
		t.Fatal("Direct refresh must wait for a safe Underlay")
	}
	if err := (&Engine{}).refreshRuleSet(t.Context(), 0, tasks[0], ruleSetRefreshCredential{}, fetcher); err == nil {
		t.Fatal("Direct refresh bypassed deferral")
	}
	if lookups.Load() != 2 || dials.Load() != 2 || !cachedRuleSetIsUsable(cache, "binary") {
		t.Fatal("post-commit refresh touched the network or lost the cache")
	}
}

func TestStrictAnyConnectWithoutDNSChecksEveryHop(t *testing.T) {
	origin := newRuleSetTLSOrigin(t)
	for _, tc := range []struct {
		url       string
		wantDials int32
		ok        bool
	}{
		{"https://93.184.216.34/policy.srs", 1, true},
		{"https://rules.example/policy.srs", 0, false},
		{"https://93.184.216.34/redirect", 1, false},
		{"https://10.0.0.1/policy.srs", 0, false},
		{"https://[2001:db8::1]/policy.srs", 0, false},
	} {
		t.Run(tc.url, func(t *testing.T) {
			var calls, fallback atomic.Int32
			f := newStrictRuleSetFetcher(nil, nil)
			f.vpnLineID, f.vpn = "vpn", &http.Client{}
			f.vpnDial = func(ctx context.Context, addr string) (net.Conn, error) {
				calls.Add(1)
				if addr != "93.184.216.34:443" {
					return nil, fmt.Errorf("unexpected tunnel address %s", addr)
				}
				return (&net.Dialer{}).DialContext(ctx, "tcp", origin)
			}
			f.directLookup = func(context.Context, string, string) ([]netip.Addr, error) {
				fallback.Add(1)
				return nil, fmt.Errorf("unexpected system DNS")
			}
			f.directDial = func(context.Context, string, string) (net.Conn, error) {
				fallback.Add(1)
				return nil, fmt.Errorf("unexpected Direct dial")
			}
			got, err := f.download(t.Context(), tc.url, true, "vpn", "binary")
			if (err == nil) != tc.ok || calls.Load() != tc.wantDials || fallback.Load() != 0 || (tc.ok && !bytes.Equal(got, srsPayload())) {
				t.Fatalf("err=%v, tunnel calls=%d, fallback=%d", err, calls.Load(), fallback.Load())
			}
		})
	}
}
