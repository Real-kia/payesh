package iptraffic

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Real-kia/payesh/internal/contracts"
	"github.com/Real-kia/payesh/internal/monitoring"
)

const DefaultRuntimeInterval = 15 * time.Second

var serverIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)

// Backend is the privileged nftables boundary used by Runtime.
type Backend interface {
	Apply(context.Context, []IPTarget, string) error
	Remove(context.Context) error
	Snapshot(context.Context) ([]Counter, error)
}

type RuntimeOptions struct {
	Store       *monitoring.Store
	Publish     func(context.Context, contracts.IPTrafficSnapshot) error
	ServerID    contracts.ServerID
	Backend     Backend
	DiscoverIPs func() []string
	Interval    time.Duration
	OnError     func(error)
}

type Runtime struct {
	Store       *monitoring.Store
	Publish     func(context.Context, contracts.IPTrafficSnapshot) error
	ServerID    contracts.ServerID
	Backend     Backend
	DiscoverIPs func() []string
	Interval    time.Duration
	OnError     func(error)

	mu         sync.Mutex
	generation string
	tracker    *Tracker
}

func NewRuntime(options RuntimeOptions) (*Runtime, error) {
	if (options.Store == nil && options.Publish == nil) || !serverIDPattern.MatchString(string(options.ServerID)) {
		return nil, errors.New("ip traffic runtime options are incomplete")
	}
	backend := options.Backend
	if backend == nil {
		backend = NftBackend{}
	}
	discover := options.DiscoverIPs
	if discover == nil {
		discover = monitoring.LocalInterfaceAddresses
	}
	interval := options.Interval
	if interval == 0 {
		interval = DefaultRuntimeInterval
	}
	if interval < time.Second {
		return nil, errors.New("ip traffic runtime interval is too short")
	}
	return &Runtime{
		Store:       options.Store,
		Publish:     options.Publish,
		ServerID:    options.ServerID,
		Backend:     backend,
		DiscoverIPs: discover,
		Interval:    interval,
		OnError:     options.OnError,
		tracker:     NewTracker(),
	}, nil
}

// Tick discovers all real local IPs, reconciles the owned nftables table if
// the IP set changed, snapshots byte/packet counters, and persists observations.
func (r *Runtime) Tick(ctx context.Context, now time.Time) error {
	if r == nil || (r.Store == nil && r.Publish == nil) || r.Backend == nil || r.DiscoverIPs == nil {
		return errors.New("ip traffic runtime is not configured")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	targets := NormalizeTargets(r.DiscoverIPs())
	if len(targets) == 0 {
		if err := r.Backend.Remove(ctx); err != nil {
			return err
		}
		r.generation = ""
		r.tracker = NewTracker()
		return r.persist(ctx, now, nil)
	}

	generation := targetsGeneration(targets)
	if generation != r.generation {
		if err := r.Backend.Apply(ctx, targets, generation); err != nil {
			return err
		}
		r.generation = generation
		r.tracker = NewTracker()
	}

	counters, err := r.Backend.Snapshot(ctx)
	if err != nil {
		// If the owned table was removed externally, re-apply on next tick.
		if errors.Is(err, ErrOwnedTableMissing) {
			r.generation = ""
		}
		return err
	}

	byIP := make(map[string]*monitoring.IPTrafficObservation, len(targets))
	for _, target := range targets {
		byIP[target.IP] = &monitoring.IPTrafficObservation{
			ServerID:   r.ServerID,
			IP:         target.IP,
			Family:     target.Family,
			Generation: generation,
			ObservedAt: now,
			Continuity: "continuous",
		}
	}

	for _, counter := range counters {
		obs, ok := byIP[counter.IP]
		if !ok {
			continue
		}
		if !counter.ObservedAt.IsZero() {
			obs.ObservedAt = counter.ObservedAt.UTC()
		}
		bps, continuity, reason := r.tracker.Observe(counter)
		if counter.Direction == Inbound {
			obs.RxBytes = counter.Bytes
			obs.RxPackets = counter.Packets
			obs.RxBps = bps
		} else {
			obs.TxBytes = counter.Bytes
			obs.TxPackets = counter.Packets
			obs.TxBps = bps
		}
		if continuity == "reset" {
			obs.Continuity = "reset"
			if obs.Reason == "" {
				obs.Reason = reason
			}
		}
	}

	observations := make([]monitoring.IPTrafficObservation, 0, len(byIP))
	for _, obs := range byIP {
		observations = append(observations, *obs)
	}
	sort.Slice(observations, func(i, j int) bool { return observations[i].IP < observations[j].IP })
	return r.persist(ctx, now, observations)
}

func (r *Runtime) persist(ctx context.Context, now time.Time, observations []monitoring.IPTrafficObservation) error {
	if r.Publish != nil {
		return r.Publish(ctx, contracts.IPTrafficSnapshot{ObservedAt: now, Observations: observations})
	}
	return r.Store.UpsertIPTrafficObservations(ctx, r.ServerID, observations)
}

func (r *Runtime) Start(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(r.Interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case tickAt := <-ticker.C:
				if err := r.Tick(ctx, tickAt); err != nil && r.OnError != nil {
					r.OnError(err)
				}
			}
		}
	}()
	return done
}

func (r *Runtime) Stop(ctx context.Context) error {
	if r == nil || r.Backend == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.generation = ""
	r.tracker = NewTracker()
	if err := r.Backend.Remove(ctx); err != nil {
		return err
	}
	if r.Publish != nil {
		return r.persist(ctx, time.Now().UTC(), nil)
	}
	return nil
}

func targetsGeneration(targets []IPTarget) string {
	ips := make([]string, len(targets))
	for i, target := range targets {
		ips[i] = target.IP
	}
	sort.Strings(ips)
	sum := sha256.Sum256([]byte(strings.Join(ips, ",")))
	return hex.EncodeToString(sum[:8])
}
