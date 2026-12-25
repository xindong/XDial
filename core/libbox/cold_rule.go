package libbox

import (
	"context"
	"fmt"

	"github.com/kafeifei/xdial/core/config"
	"github.com/sagernet/sing/service"
)

// sslcon owns one session per process. A temporary session belongs to one
// rule only. The caller retains ownership of a borrowed traffic session.
// Formal and temporary sessions share this lease, so a scene switch cannot
// tear down a newly created temporary tunnel while the previous one drains.
var coldVPNLease = make(chan struct{}, 1)

func acquireAnyConnectSession(ctx context.Context) error {
	select {
	case coldVPNLease <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func releaseAnyConnectSession() { <-coldVPNLease }

func fetchAppleColdRule(profile *config.Profile, lineID, basePath, url string, limit int64) ([]byte, error) {
	data, err := config.GenerateAppleColdRuleAcquisition(profile, lineID, basePath, appleResourceDNS())
	if err != nil {
		return nil, err
	}
	return fetchColdRule(boxContext(context.Background()), data, profile.FindLine(lineID), url, limit, nil,
		func(_ context.Context, _ *Libbox, server string) (string, error) { return ResolveServerIPv4(server) })
}

func fetchColdRule(parent context.Context, data []byte, line *config.Line, url string, limit int64,
	borrowed *anyConnectLineRuntime, prepareVPN func(context.Context, *Libbox, string) (string, error),
) ([]byte, error) {
	outbound, resolver, err := resourceAcquisitionTags(data)
	if err != nil {
		return nil, err
	}
	if line == nil {
		return nil, fmt.Errorf("rule-set download Line is unavailable")
	}
	ctx, cancel := context.WithTimeout(parent, lineProfileSourceTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch line.Type {
	case config.LineTypeVPN:
		if borrowed != nil {
			ctx = service.ContextWith[*anyConnectLineRuntime](ctx, borrowed)
			break
		}
		if line.VPNUsername == "" || line.VPNPassword == "" {
			return nil, fmt.Errorf("rule-set download AnyConnect credentials are missing")
		}
		owner := New(nil)
		ip, err := prepareVPN(ctx, owner, line.VPNServer)
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		vpn, err := owner.createAnyConnectRuntimeCapabilityContext(ctx, startVPNConfig(
			line.VPNServer, ip, line.VPNUsername, line.VPNPassword, line.AllowInsecure,
		))
		if err != nil {
			return nil, redactedFailure{"rule-set download AnyConnect connection failed", err}
		}
		defer vpn.stop()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		ctx = service.ContextWith[*anyConnectLineRuntime](ctx, vpn.line)
	case config.LineTypeTailscale:
		locks, err := acquireTailscaleStateLocks(string(data))
		if err != nil {
			return nil, err
		}
		defer releaseTailscaleStateLocks(locks)
	}

	resource, err := newResourceBox(ctx, data, outbound, resolver)
	if err != nil {
		return nil, err
	}
	defer resource.instance.Close()
	if line.Type == config.LineTypeTailscale {
		if err := resource.waitForRuleExitNode(outbound, line.TailscaleExitNode, line.TailscaleMagicDNS); err != nil {
			return nil, err
		}
	}
	return resource.fetch(url, limit)
}
