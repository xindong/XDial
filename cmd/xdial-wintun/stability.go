package main

import (
	"errors"
	"net/netip"
	"time"
)

var (
	errOffline = errors.New("original network unavailable; reconnect manually")
	errMoved   = errors.New("VPN uplink changed; reconnect manually")
)

// A change in automatic metric alone does not move a bound socket.
type networkPath struct {
	luid        uint64
	network     string
	source, hop netip.Addr
}

func (p networkPath) valid() bool {
	return p.luid != 0 && p.source.Is4() && !p.source.IsUnspecified() && p.hop.Is4()
}

// Socket creation and the direct session monitor must agree on whether
// the original physical interface still owns the bound IPv4 address.
type uplinkBinding struct {
	source netip.Addr
	read   func() (netip.Addr, error)
}

func (b uplinkBinding) check() error {
	current, err := b.read()
	if err != nil || !b.source.Is4() || current != b.source {
		return errOffline
	}
	return nil
}

func (b uplinkBinding) checkDirect(luid uint64, path networkPath) error {
	if luid == 0 || path.luid != luid || path.source != b.source {
		return errOffline
	}
	return b.check()
}

const recoveryWindow = 8 * time.Second

// The monitor never opens a socket. The owner continues to check transport
// closure, cancellation and tunnel route ownership throughout the grace period.
type pathMonitor struct {
	original       networkPath
	last, deadline time.Time
	matches        int
}

func (m *pathMonitor) pending() bool { return !m.deadline.IsZero() }

func (m *pathMonitor) check(now time.Time, current networkPath, wake bool) error {
	gap := !m.last.IsZero() && (now.Sub(m.last) > 3*time.Second || now.Unix()-m.last.Unix() > 3)
	m.last = now
	if !m.original.valid() {
		return errOffline
	}
	if current.valid() && current != m.original {
		return errMoved
	}
	if !m.pending() && (wake || gap || !current.valid()) {
		m.deadline = now.Add(recoveryWindow)
	}
	if !m.pending() {
		return nil
	}
	if !now.Before(m.deadline) {
		return errOffline
	}
	if current != m.original || gap || wake {
		m.matches = 0
	}
	if current == m.original {
		m.matches++
		if m.matches >= 2 {
			m.deadline = time.Time{}
			m.matches = 0
		}
	}
	return nil
}
