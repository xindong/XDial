package libbox

import (
	"fmt"
	"strings"

	"github.com/kafeifei/xdial/core/config"
	"github.com/kafeifei/xdial/core/engine"
)

// StartAndroidSession selects the effective protocol from the shared Profile.
// The host supplies TUN/protection/interface facts before calling it. Credentials
// remain in memory; no platform UI duplicates active-Line selection rules.
func (l *Libbox) StartAndroidSession(profileJSON, configJSON string, resolver AndroidServerResolver) error {
	l.mu.Lock()
	l.androidResolver = resolver
	l.mu.Unlock()
	profile, err := config.ParseRuntimeProfile([]byte(profileJSON))
	if err != nil {
		return err
	}
	plan, err := config.BuildConnectionPlan(profile)
	if err != nil {
		return err
	}
	line := profile.ActiveVPNLine()
	tail, err := config.ActiveTailscaleLine(profile)
	if err != nil {
		return err
	}
	tailID, tailIdentity := "", ""
	if tail != nil {
		tailID = tail.ID
		tailIdentity, err = lineRuntimeIdentity(profile, tail)
		if err != nil {
			return err
		}
	}
	if tail != nil {
		if err = validateAndroidTailscaleTransport(configJSON, tailID, tailIdentity); err != nil {
			return err
		}
	}
	var vpn *engine.VPNConfig
	var identity string
	if line != nil {
		if strings.TrimSpace(line.VPNServer) == "" || strings.TrimSpace(line.VPNUsername) == "" || line.VPNPassword == "" {
			return fmt.Errorf("AnyConnect credentials are missing")
		}
		address, err := l.resolveAndroidServer(line.VPNServer, resolver)
		if err != nil {
			return err
		}
		identity, err = lineRuntimeIdentity(profile, line)
		if err != nil {
			return err
		}
		value := startVPNConfig(line.VPNServer, address, line.VPNUsername, line.VPNPassword, line.AllowInsecure)
		vpn = &value
	}
	g, err := l.androidNetworkGeneration(profile, plan, configJSON, false)
	if err != nil {
		return err
	}
	return l.coldStart(configJSON, vpn, identity, tailID, tailIdentity, g)
}

func (l *Libbox) StartAndroidSessionResult(profileJSON, configJSON string, resolver AndroidServerResolver) *StartupResult {
	return androidStartupResult("", l.StartAndroidSession(profileJSON, configJSON, resolver))
}
