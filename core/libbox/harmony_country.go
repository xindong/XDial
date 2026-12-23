//go:build harmony

package libbox

import M "github.com/sagernet/sing/common/metadata"

// Resolve both hostnames on Direct. Numeric Cloudflare trace can time out
// even on networks where the hostname works.
var harmonyCountryEndpoints = []outboundCountryProbeEndpoint{
	{
		outboundAddressProbeEndpoint: outboundAddressProbeEndpoint{
			url:          "https://www.cloudflare.com/cdn-cgi/trace",
			destination:  M.ParseSocksaddrHostPortStr("www.cloudflare.com", "443"),
			lineResolved: true,
		},
		label: "cloudflare-trace",
		parse: parseCloudflareCountryCode,
	},
	appleCountryEndpoint,
}

// ProbeHarmonyDirectCountry uses the same staggered race as the Apple clients.
func (l *Libbox) ProbeHarmonyDirectCountry(timeoutMS int) (string, error) {
	evidence, err := l.probeOutboundCountry("direct", timeoutMS, harmonyCountryEndpoints)
	return evidence.Code, err
}
