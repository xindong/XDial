package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/netip"
)

// Only the target's materialized rules and validated proxy addresses cross
// the process boundary. The worker reviews its own profile as usual.
const maxPreparedBytes = 64 << 20

type sceneResources struct {
	Profile [32]byte
	Hosts   map[string][]netip.Addr
	Rules   map[string][]byte
}

func (s *sceneResources) lookup(_ context.Context, _, host string) ([]netip.Addr, error) {
	if len(s.Hosts[host]) == 0 {
		return nil, errProxyResolve
	}
	return s.Hosts[host], nil
}
func (s *sceneResources) fetch(url string, limit int64) ([]byte, error) {
	b := s.Rules[url]
	if len(b) == 0 || int64(len(b)) > limit {
		return nil, errPacketRules
	}
	return b, nil
}
func (s *sceneResources) encode(raw string) ([]byte, error) {
	s.Profile = sha256.Sum256([]byte(raw))
	data, err := json.Marshal(s)
	if err != nil || len(data) > maxPreparedBytes {
		return nil, errPacketRules
	}
	return data, nil
}
func (s *sceneResources) matches(raw string) bool { return s.Profile == sha256.Sum256([]byte(raw)) }
