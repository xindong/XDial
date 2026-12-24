package main

import "context"

// Build the proposed selection entirely in memory. No adapter, library write
// or authentication is allowed until the caller accepts the result.
func prepareAutoScene(ctx context.Context, lib, target string, checkVPN func(context.Context, systemSelection) error, prepare func(string, bool) error) error {
	if target == "" || ctx.Err() != nil {
		return errChanged
	}
	next, err := editLibrary(lib, catalogEdit{op: "automatic", id: target, enabled: true})
	if err != nil {
		return err
	}
	c, err := projectLibrary(next)
	if err != nil || c.active != target || !c.automatic || !c.autoConsent {
		return errChanged
	}
	sc := c.scene(target)
	sel := c.systemSelection(false)
	switch {
	case sc.vpnID != "":
		if sel.server == "" || sel.temporary {
			return errChanged
		}
	case sc.routed:
		sel = c.proxySelection()
	default:
		sel = c.directSelection()
	}
	raw, err := packetProfile(next, sel)
	if err != nil {
		return err
	}
	if err = prepare(raw, sc.vpnID == "" && sc.routed); err != nil {
		return err
	}
	if _, err = reviewedLines(raw); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if sel.server != "" {
		if err = checkVPN(ctx, sel); err != nil {
			return err
		}
	}
	return ctx.Err()
}
