// Package iptraffic implements per-IP network traffic and bandwidth accounting
// for the optional IP Traffic module using kernel nftables counters.
package iptraffic

import (
	"net/netip"
	"sort"
	"time"
)

const (
	ModuleID   = "ip-traffic"
	OwnedTable = "payesh_ip_traffic"
	MaxTargets = 32
)

type Direction string

const (
	Inbound  Direction = "inbound"
	Outbound Direction = "outbound"
)

// IPTarget is one real (non-virtual, non-loopback, non-link-local) local IP
// address tracked by the IP Traffic module.
type IPTarget struct {
	IP     string `json:"ip"`
	Family string `json:"family"` // "ipv4" or "ipv6"
}

// NormalizeTargets validates, deduplicates, sorts (public before private, IPv4
// before IPv6, ascending address), and bounds local IP targets.
func NormalizeTargets(addresses []string) []IPTarget {
	seen := make(map[netip.Addr]struct{}, len(addresses))
	var public, private []netip.Addr
	for _, raw := range addresses {
		addr, err := netip.ParseAddr(raw)
		if err != nil {
			continue
		}
		addr = addr.Unmap().WithZone("")
		if _, dup := seen[addr]; dup {
			continue
		}
		if addr.IsLoopback() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
			continue
		}
		seen[addr] = struct{}{}
		if addr.IsPrivate() {
			private = append(private, addr)
		} else {
			public = append(public, addr)
		}
	}
	sortAddrs := func(list []netip.Addr) {
		sort.Slice(list, func(i, j int) bool {
			if list[i].Is4() != list[j].Is4() {
				return list[i].Is4()
			}
			return list[i].Less(list[j])
		})
	}
	sortAddrs(public)
	sortAddrs(private)
	ordered := append(public, private...)
	if len(ordered) > MaxTargets {
		ordered = ordered[:MaxTargets]
	}
	out := make([]IPTarget, 0, len(ordered))
	for _, addr := range ordered {
		family := "ipv6"
		if addr.Is4() {
			family = "ipv4"
		}
		out = append(out, IPTarget{IP: addr.String(), Family: family})
	}
	return out
}

// Counter is one directional kernel counter snapshot for an IP.
type Counter struct {
	IP         string
	Direction  Direction
	Bytes      uint64
	Packets    uint64
	Generation string
	ObservedAt time.Time
}

type counterKey struct {
	ip        string
	direction Direction
}

type previousSample struct {
	bytes      uint64
	generation string
	observedAt time.Time
}

// Tracker computes byte-per-second rates and continuity across snapshots.
type Tracker struct {
	prev map[counterKey]previousSample
}

func NewTracker() *Tracker {
	return &Tracker{prev: make(map[counterKey]previousSample)}
}

// Observe records a counter snapshot and returns its rate in bytes/sec along
// with continuity ("continuous" or "reset") and optional reset reason.
func (t *Tracker) Observe(c Counter) (bps float64, continuity, reason string) {
	key := counterKey{ip: c.IP, direction: c.Direction}
	prev, ok := t.prev[key]
	t.prev[key] = previousSample{
		bytes:      c.Bytes,
		generation: c.Generation,
		observedAt: c.ObservedAt,
	}
	if !ok {
		return 0, "reset", "initial_observation"
	}
	if prev.generation != c.Generation {
		return 0, "reset", "ruleset_reapplied"
	}
	if c.Bytes < prev.bytes {
		return 0, "reset", "counter_decreased"
	}
	seconds := c.ObservedAt.Sub(prev.observedAt).Seconds()
	if seconds <= 0 {
		return 0, "continuous", ""
	}
	return float64(c.Bytes-prev.bytes) / seconds, "continuous", ""
}
