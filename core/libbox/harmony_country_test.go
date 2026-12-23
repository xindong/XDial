//go:build harmony && !windows

package libbox

import (
	"context"
	"sync"
	"testing"

	"github.com/sagernet/sing-box/adapter"
)

func TestHarmonyDirectCountry(t *testing.T) {
	instance := New(nil)
	instance.platform.setDefaultInterface("test0", 1)
	if err := instance.StartStandalone(outboundProbeTestConfig); err != nil {
		t.Fatal(err)
	}
	defer instance.Stop()

	for _, tc := range []struct {
		trace, want string
		calls       int
	}{
		{"loc=SG\n", "SG", 1},
		{"loc=XX\n", "CN", 2},
	} {
		var calls []string
		var mu sync.Mutex
		instance.probeCountryFetchFunc = func(_ context.Context, out adapter.Outbound, ep outboundAddressProbeEndpoint, _ int) ([]byte, error) {
			if out.Tag() != "direct" || !ep.lineResolved || ep.destination.Port != 443 {
				t.Errorf("unexpected path: %s %+v", out.Tag(), ep)
			}
			mu.Lock()
			calls = append(calls, ep.url)
			mu.Unlock()
			switch ep.destination.Fqdn {
			case "www.cloudflare.com":
				return []byte(tc.trace), nil
			case "gspe1-ssl.ls.apple.com":
				return []byte("CN"), nil
			default:
				t.Errorf("unexpected region endpoint %s", ep.url)
				return nil, nil
			}
		}
		got, err := instance.ProbeHarmonyDirectCountry(6000)
		if err != nil || got != tc.want || len(calls) != tc.calls ||
			calls[0] != "https://www.cloudflare.com/cdn-cgi/trace" ||
			(len(calls) == 2 && calls[1] != "https://gspe1-ssl.ls.apple.com/pep/gcc") {
			t.Fatalf("country=%q error=%v calls=%v", got, err, calls)
		}
	}
}
