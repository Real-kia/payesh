package monitoring

import (
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/Real-kia/payesh/internal/contracts"
)

func TestFleetTrafficOptInAndHourlyCoverage(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "fleet.db")
	store, err := OpenStore(ctx, path, StoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	for _, id := range []string{"server-fleet-0001", "server-fleet-0002"} {
		server := testServer()
		server.ID = contracts.ServerID(id)
		server.Role = "node"
		if err := store.EnsureServer(ctx, server); err != nil {
			t.Fatal(err)
		}
		var rollups []Rollup
		for offset := 0; offset < 4; offset++ {
			rollups = append(rollups, Rollup{ServerID: server.ID, Metric: "net.billing.rx_bytes",
				BucketStart: base.Add(time.Duration(offset) * time.Hour), BucketSeconds: 3600,
				SampleCount: 2, CounterDelta: "18446744073709551615", Coverage: "complete"})
		}
		if err := store.PutRollups(ctx, rollups); err != nil {
			t.Fatal(err)
		}
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	taggedID := contracts.ServerID("server-fleet-0001")
	_, err = store.SetServerTags(ctx, taggedID, []string{"Edge", "West"})
	check(err)
	read := func(now time.Time) FleetTrafficHistory {
		t.Helper()
		history, err := store.FleetTrafficHistory(ctx, now)
		check(err)
		return history
	}
	check(store.captureFleetTraffic(ctx, base.Add(time.Hour)))
	if history := read(base.Add(time.Hour)); history.Enabled || len(history.Hours) != 0 {
		t.Fatalf("recorded before opt-in: %+v", history)
	}
	check(store.SetFleetTrafficEnabled(ctx, true, base.Add(time.Hour+time.Minute)))
	check(store.Close())
	store, err = OpenStore(ctx, path, StoreOptions{})
	check(err)

	now := base.Add(3*time.Hour + 5*time.Minute)
	check(store.captureFleetTraffic(ctx, now))
	check(store.captureFleetTraffic(ctx, now))
	history := read(now)
	if !history.Enabled || len(history.Hours) != 1 {
		t.Fatalf("expected a single hour after enabling: %+v", history)
	}
	hour := history.Hours[0]
	if !hour.Start.Equal(base.Add(2*time.Hour)) || hour.DownloadBytes == nil ||
		*hour.DownloadBytes != "36893488147419103230" || hour.DownloadServers != 2 ||
		hour.UploadBytes != nil || hour.UploadServers != 0 || hour.ServerCount != 2 {
		t.Fatalf("incorrect fleet totals or coverage: %+v", hour)
	}
	assertTag := func(now time.Time, tag string) {
		t.Helper()
		filtered, err := store.FleetTrafficHistoryByTag(ctx, now, tag)
		check(err)
		if len(filtered.Hours) != 1 {
			t.Fatalf("expected one saved hour for %s: %+v", tag, filtered)
		}
		point := filtered.Hours[0]
		if point.DownloadBytes == nil || *point.DownloadBytes != "18446744073709551615" ||
			point.DownloadServers != 1 || point.ServerCount != 1 || point.UploadBytes != nil {
			t.Fatalf("incorrect saved totals for %s: %+v", tag, point)
		}
	}
	assertTag(now, "EDGE")
	assertTag(now, "west")
	server, found, err := store.GetServer(ctx, taggedID)
	check(err)
	if !found {
		t.Fatal("tagged server missing before deletion")
	}
	check(store.DeleteServer(ctx, taggedID, server.ConfigurationRevision))
	assertTag(now, "edge")
	history = read(now)
	if len(history.Hours) != 1 || history.Hours[0].DownloadBytes == nil ||
		*history.Hours[0].DownloadBytes != "36893488147419103230" ||
		history.Hours[0].ServerCount != 2 || len(history.Tags) != 2 || history.Tags[0] != "edge" {
		t.Fatalf("server deletion changed saved history: %+v", history)
	}
	check(store.SetFleetTrafficEnabled(ctx, false, now))
	now = now.Add(time.Hour)
	check(store.captureFleetTraffic(ctx, now))
	if history := read(now); history.Enabled || len(history.Hours) != 1 {
		t.Fatalf("disabling should keep previous hours only: %+v", history)
	}
	now = now.Add(fleetTrafficRetention)
	check(store.captureFleetTraffic(ctx, now))
	if history := read(now); len(history.Hours) != 0 {
		t.Fatalf("expired history still returned: %+v", history)
	}
	filtered, err := store.FleetTrafficHistoryByTag(ctx, now, "edge")
	check(err)
	if len(filtered.Hours) != 0 || len(read(now).Tags) != 0 {
		t.Fatalf("expired tagged history still returned: %+v", filtered)
	}
}

func TestFleetTrafficFiveMinuteCoverageAndRetention(t *testing.T) {
	ctx := t.Context()
	store, err := OpenStore(ctx, filepath.Join(t.TempDir(), "fleet.db"), StoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	server := testServer()
	check(store.EnsureServer(ctx, server))
	_, err = store.SetServerTags(ctx, server.ID, []string{"Edge"})
	check(err)
	for _, start := range []time.Time{base, base.Add(5 * time.Minute), base.Add(10 * time.Minute)} {
		check(store.PutRollups(ctx, []Rollup{{
			ServerID: server.ID, Metric: "net.billing.rx_bytes", BucketStart: start,
			BucketSeconds: MidRollupSeconds, CounterDelta: "2700000000", SampleCount: 2, Coverage: "complete",
		}}))
	}
	check(store.SetFleetTrafficEnabled(ctx, true, base.Add(time.Minute)))
	read := func(now time.Time, tag string) FleetTrafficHistory {
		t.Helper()
		history, err := store.FleetTrafficHistoryByTag(ctx, now, tag)
		check(err)
		return history
	}
	now := base.Add(10 * time.Minute)
	check(store.captureFleetTraffic(ctx, now))
	if history := read(now, ""); len(history.FiveMinutes) != 0 {
		t.Fatalf("included a bucket before opt-in or before the grace period: %+v", history)
	}
	now = now.Add(time.Minute)
	check(store.captureFleetTraffic(ctx, now))
	check(store.captureFleetTraffic(ctx, now))
	for _, tag := range []string{"", "EDGE"} {
		history := read(now, tag)
		if len(history.Hours) != 0 || len(history.FiveMinutes) != 1 ||
			history.FiveMinuteEnd == nil || !history.FiveMinuteEnd.Equal(base.Add(10*time.Minute)) {
			t.Fatalf("expected one five-minute bucket for %q: %+v", tag, history)
		}
		point := history.FiveMinutes[0]
		if !point.Start.Equal(base.Add(5*time.Minute)) || point.DownloadBytes == nil ||
			*point.DownloadBytes != "2700000000" || point.DownloadServers != 1 ||
			point.ServerCount != 1 || point.UploadBytes != nil {
			t.Fatalf("incorrect fine-resolution point for %q: %+v", tag, point)
		}
	}
	check(store.SetFleetTrafficEnabled(ctx, false, now))
	now = now.Add(5 * time.Minute)
	check(store.captureFleetTraffic(ctx, now))
	if history := read(now, ""); history.Enabled || len(history.FiveMinutes) != 1 {
		t.Fatalf("disabling should keep the previously recorded bucket only: %+v", history)
	}
	now = now.Add(24 * time.Hour)
	check(store.captureFleetTraffic(ctx, now))
	if history := read(now, "edge"); len(history.FiveMinutes) != 0 {
		t.Fatalf("expired five-minute bucket was returned: %+v", history)
	}
	var saved int
	check(store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM fleet_traffic_five_minutes").Scan(&saved))
	if saved != 0 {
		t.Fatalf("retention left %d expired five-minute rows", saved)
	}
}

func TestFleetTrafficIncludesServerWhileItsNextIntervalIsActive(t *testing.T) {
	ctx := t.Context()
	store, err := OpenStore(ctx, ":memory:", StoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	server := testServer()
	check(store.EnsureServer(ctx, server))
	check(store.SetFleetTrafficEnabled(ctx, true, base))
	ingest := func(samples ...contracts.NodeMetricSample) {
		t.Helper()
		_, err := store.IngestNodeBatch(ctx, server.ID, samples, nil, samples[len(samples)-1].ObservedAt)
		check(err)
	}
	ingest(testNodeSample(1, base, 10, "100"),
		testNodeSample(2, base.Add(4*time.Minute), 10, "200"),
		testNodeSample(3, base.Add(5*time.Minute), 10, "300"))
	check(store.drainRollupQueue(ctx))

	now := base.Add(6 * time.Minute)
	ingest(testNodeSample(4, now, 10, "400"))
	check(store.captureFleetTraffic(ctx, now))
	history, err := store.FleetTrafficHistory(ctx, now)
	check(err)
	if len(history.FiveMinutes) != 1 || history.FiveMinutes[0].DownloadServers != 1 {
		t.Fatalf("newer sample dropped the server from its previous interval: %+v", history)
	}
}

func TestFleetTrafficRevisitsBucketsWhenLateServersReport(t *testing.T) {
	ctx := t.Context()
	store, err := OpenStore(ctx, ":memory:", StoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	ids := []contracts.ServerID{"server-fleet-0001", "server-fleet-0002"}
	for _, id := range ids {
		server := testServer()
		server.ID = id
		check(store.EnsureServer(ctx, server))
		_, err := store.SetServerTags(ctx, id, []string{"Edge"})
		check(err)
	}
	check(store.SetFleetTrafficEnabled(ctx, true, base.Add(-time.Minute)))
	put := func(id contracts.ServerID, start time.Time, seconds int, delta, coverage string) {
		t.Helper()
		check(store.PutRollups(ctx, []Rollup{{ServerID: id, Metric: "net.billing.rx_bytes", BucketStart: start,
			BucketSeconds: seconds, CounterDelta: delta, SampleCount: 2, Coverage: coverage}}))
	}
	assert := func(now time.Time, points func(FleetTrafficHistory) []FleetTrafficHour, bytes string, servers int) {
		t.Helper()
		tags := []string{"", "edge"}
		if servers == 0 {
			// Only the fleet keeps an empty bucket to revisit.
			tags = tags[:1]
		}
		for _, tag := range tags {
			history, err := store.FleetTrafficHistoryByTag(ctx, now, tag)
			check(err)
			saved := points(history)
			if len(saved) == 0 || !saved[0].Start.Equal(base) {
				t.Fatalf("missing first bucket for %q: %+v", tag, history)
			}
			point := saved[0]
			got := ""
			if point.DownloadBytes != nil {
				got = *point.DownloadBytes
			}
			if got != bytes || point.DownloadServers != servers || point.ServerCount != 2 {
				t.Fatalf("bucket for %q = %s from %d/%d servers, want %s from %d/2", tag, got, point.DownloadServers, point.ServerCount, bytes, servers)
			}
		}
	}
	fine := func(history FleetTrafficHistory) []FleetTrafficHour { return history.FiveMinutes }
	hourly := func(history FleetTrafficHistory) []FleetTrafficHour { return history.Hours }

	// Nothing has arrived when the first five-minute bucket is saved.
	now := base.Add(6 * time.Minute)
	check(store.captureFleetTraffic(ctx, now))
	assert(now, fine, "", 0)
	put(ids[0], base, MidRollupSeconds, "100", "complete")
	now = now.Add(30 * time.Second)
	check(store.captureFleetTraffic(ctx, now))
	assert(now, fine, "100", 1)
	put(ids[1], base, MidRollupSeconds, "200", "complete")
	now = now.Add(time.Hour)
	check(store.captureFleetTraffic(ctx, now))
	assert(now, fine, "300", 2)
	// A later gap never removes a server that was already counted.
	put(ids[1], base, MidRollupSeconds, "", "uncertain")
	check(store.captureFleetTraffic(ctx, now))
	assert(now, fine, "300", 2)

	put(ids[0], base, HourRollupSeconds, "1000", "complete")
	now = base.Add(time.Hour + 5*time.Minute)
	check(store.captureFleetTraffic(ctx, now))
	assert(now, hourly, "1000", 1)
	put(ids[1], base, HourRollupSeconds, "2000", "complete")
	now = now.Add(10 * time.Hour)
	check(store.captureFleetTraffic(ctx, now))
	assert(now, hourly, "3000", 2)
}

func TestFleetTrafficOneMinuteBucketsFromSamples(t *testing.T) {
	ctx := t.Context()
	store, err := OpenStore(ctx, ":memory:", StoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	server := testServer()
	check(store.EnsureServer(ctx, server))
	if err := store.SetFleetTrafficFineSeconds(ctx, 60); err == nil {
		t.Fatal("changed the resolution while recording was off")
	}
	check(store.SetFleetTrafficEnabled(ctx, true, base))
	if err := store.SetFleetTrafficFineSeconds(ctx, 120); err == nil {
		t.Fatal("accepted an unsupported resolution")
	}
	// The first five minutes are saved at the default length.
	var samples []contracts.NodeMetricSample
	for index := range 60 {
		// Samples sit 10 s past each 15 s step, so intervals cross minute
		// boundaries. 1500 bytes per 15 s is 6000 bytes per full minute.
		at := base.Add(time.Duration(index)*15*time.Second + 10*time.Second)
		samples = append(samples, testNodeSample(uint64(index+1), at, 1, strconv.Itoa(1000000+index*1500)))
	}
	_, err = store.IngestNodeBatch(ctx, server.ID, samples[:24], nil, samples[23].ObservedAt)
	check(err)
	check(store.drainRollupQueue(ctx))
	check(store.captureFleetTraffic(ctx, base.Add(6*time.Minute)))
	check(store.SetFleetTrafficFineSeconds(ctx, 60))

	_, err = store.IngestNodeBatch(ctx, server.ID, samples[24:], nil, samples[59].ObservedAt)
	check(err)
	check(store.drainRollupQueue(ctx))
	now := base.Add(15 * time.Minute)
	check(store.captureFleetTraffic(ctx, now))
	history, err := store.FleetTrafficHistory(ctx, now)
	check(err)
	if history.FineSeconds != 60 || history.FiveMinuteEnd == nil || !history.FiveMinuteEnd.Equal(now) {
		t.Fatalf("unexpected fine resolution: %+v", history)
	}
	var minutes []FleetTrafficHour
	for _, point := range history.FiveMinutes {
		if point.Seconds == MidRollupSeconds {
			if !point.Start.Equal(base) {
				t.Fatalf("unexpected five-minute bucket after switching: %+v", point)
			}
			continue
		}
		if point.Seconds != 60 {
			t.Fatalf("unexpected bucket length: %+v", point)
		}
		minutes = append(minutes, point)
	}
	// Samples end at 00:14:55, so minutes 5 through 13 are covered in full.
	if len(minutes) != 9 || !minutes[0].Start.Equal(base.Add(5*time.Minute)) {
		t.Fatalf("expected nine one-minute buckets from 00:05: %+v", minutes)
	}
	for _, point := range minutes {
		if point.DownloadBytes == nil || *point.DownloadBytes != "6000" || point.DownloadServers != 1 || point.UploadBytes != nil {
			t.Fatalf("one-minute bucket split the counter incorrectly: %+v", point)
		}
	}

	// Switching back starts at the next five-minute boundary.
	check(store.SetFleetTrafficFineSeconds(ctx, MidRollupSeconds))
	var cursor string
	check(store.db.QueryRowContext(ctx, `SELECT next_five_minutes FROM fleet_traffic_settings`).Scan(&cursor))
	if cursor != FormatPersistedTime(base.Add(15*time.Minute)) {
		t.Fatalf("cursor after switching back = %s", cursor)
	}
	check(store.captureFleetTraffic(ctx, now.Add(time.Hour)))
	history, err = store.FleetTrafficHistory(ctx, now.Add(time.Hour))
	check(err)
	for _, point := range history.FiveMinutes {
		if point.Seconds == 60 && (point.DownloadServers != 1 || *point.DownloadBytes != "6000") {
			t.Fatalf("five-minute capture changed a one-minute bucket: %+v", point)
		}
	}
}

func TestFleetTrafficFifteenSecondBucketsFromSamples(t *testing.T) {
	ctx := t.Context()
	store, err := OpenStore(ctx, ":memory:", StoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	server := testServer()
	check(store.EnsureServer(ctx, server))
	check(store.SetFleetTrafficEnabled(ctx, true, base))
	check(store.SetFleetTrafficFineSeconds(ctx, 15))
	var samples []contracts.NodeMetricSample
	for index := range 40 {
		// Samples sit 10 s past each 15 s step, so every interval crosses a
		// bucket boundary. Each full bucket still holds 1500 bytes.
		at := base.Add(time.Duration(index)*15*time.Second + 10*time.Second)
		samples = append(samples, testNodeSample(uint64(index+1), at, 1, strconv.Itoa(1000000+index*1500)))
	}
	_, err = store.IngestNodeBatch(ctx, server.ID, samples, nil, samples[39].ObservedAt)
	check(err)
	now := base.Add(11 * time.Minute)
	// Catch-up is bounded per pass, so run enough passes to reach the end.
	for range 3 {
		check(store.captureFleetTraffic(ctx, now))
	}
	history, err := store.FleetTrafficHistory(ctx, now)
	check(err)
	if history.FineSeconds != 15 {
		t.Fatalf("unexpected fine resolution: %d", history.FineSeconds)
	}
	var recorded []FleetTrafficHour
	for _, point := range history.FiveMinutes {
		if point.Seconds != 15 {
			t.Fatalf("unexpected bucket length: %+v", point)
		}
		if point.DownloadBytes != nil {
			recorded = append(recorded, point)
		}
	}
	// Samples run from 00:00:10 to 00:09:55, covering 00:00:15 to 00:09:45.
	if len(recorded) != 38 || !recorded[0].Start.Equal(base.Add(15*time.Second)) {
		t.Fatalf("expected 38 fifteen-second buckets from 00:00:15, got %d: %+v", len(recorded), recorded)
	}
	for _, point := range recorded {
		if *point.DownloadBytes != "1500" || point.DownloadServers != 1 {
			t.Fatalf("fifteen-second bucket split the counter incorrectly: %+v", point)
		}
	}
}

// Partial buckets are rebuilt only when stored data can change them; a late
// server's samples still revise them before the periodic full revision.
func TestFleetTrafficRevisesPartialBucketsOnlyAfterNewData(t *testing.T) {
	ctx := t.Context()
	store, err := OpenStore(ctx, ":memory:", StoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	ids := []contracts.ServerID{"server-fleet-0001", "server-fleet-0002"}
	for _, id := range ids {
		server := testServer()
		server.ID = id
		check(store.EnsureServer(ctx, server))
	}
	check(store.SetFleetTrafficEnabled(ctx, true, base))
	check(store.SetFleetTrafficFineSeconds(ctx, 60))
	ingest := func(id contracts.ServerID) {
		t.Helper()
		var samples []contracts.NodeMetricSample
		for index := range 40 {
			at := base.Add(time.Duration(index)*15*time.Second + 10*time.Second)
			sample := testNodeSample(uint64(index+1), at, 1, strconv.Itoa(1000000+index*1500))
			sample.ServerID = id
			samples = append(samples, sample)
		}
		_, err := store.IngestNodeBatch(ctx, id, samples, nil, samples[len(samples)-1].ObservedAt)
		check(err)
		check(store.drainRollupQueue(ctx))
	}
	firstMinute := func(now time.Time) FleetTrafficHour {
		t.Helper()
		history, err := store.FleetTrafficHistory(ctx, now)
		check(err)
		for _, point := range history.FiveMinutes {
			if point.Seconds == 60 && point.Start.Equal(base.Add(time.Minute)) {
				return point
			}
		}
		t.Fatalf("missing the 00:01 bucket: %+v", history.FiveMinutes)
		return FleetTrafficHour{}
	}

	ingest(ids[0])
	now := base.Add(12 * time.Minute)
	check(store.captureFleetTraffic(ctx, now))
	if point := firstMinute(now); point.DownloadServers != 1 || point.ServerCount != 2 {
		t.Fatalf("first pass = %+v, want 1 of 2 servers", point)
	}
	now = now.Add(30 * time.Second)
	store.fleetChanges.mu.Lock()
	_, changed, _, err := store.fleetChangedSince(ctx, now)
	store.fleetChanges.mu.Unlock()
	check(err)
	if changed {
		t.Fatal("a pass without new data would rescan partial buckets")
	}
	ingest(ids[1])
	check(store.captureFleetTraffic(ctx, now))
	if point := firstMinute(now); point.DownloadServers != 2 || point.DownloadBytes == nil || *point.DownloadBytes != "12000" {
		t.Fatalf("late server was not added: %+v", point)
	}
}

// The worker rebuilds an unfinished hour at most every few minutes, rebuilds
// it once the hour ends, and reads still see it current in between.
func TestRollupWorkerPacesUnfinishedHour(t *testing.T) {
	ctx := t.Context()
	store, err := OpenStore(ctx, ":memory:", StoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	if !ValidFleetFineSeconds(20) {
		t.Fatal("20-second fleet records are not accepted")
	}
	server := testServer()
	check(store.EnsureServer(ctx, server))
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	sequence := uint64(0)
	ingest := func(from, to time.Duration) {
		t.Helper()
		var samples []contracts.NodeMetricSample
		for at := from; at < to; at += 15 * time.Second {
			sequence++
			samples = append(samples, testNodeSample(sequence, base.Add(at), 1, strconv.FormatUint(1000000+sequence*1500, 10)))
		}
		_, err := store.IngestNodeBatch(ctx, server.ID, samples, nil, samples[len(samples)-1].ObservedAt)
		check(err)
	}
	queuedHour := func() bool {
		t.Helper()
		var queued bool
		check(store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM rollup_rebuild_queue WHERE server_id=? AND bucket_seconds=? AND bucket_start=?)`,
			string(server.ID), HourRollupSeconds, FormatPersistedTime(base)).Scan(&queued))
		return queued
	}
	hourSamples := func() int {
		t.Helper()
		var count int
		check(store.db.QueryRowContext(ctx, `SELECT sample_count FROM metric_rollups WHERE server_id=? AND metric='cpu.utilization' AND bucket_seconds=? AND bucket_start=?`,
			string(server.ID), HourRollupSeconds, FormatPersistedTime(base)).Scan(&count))
		return count
	}

	ingest(0, 10*time.Minute)
	check(store.drainRollupQueueAt(ctx, base.Add(10*time.Minute)))
	if queuedHour() || hourSamples() != 40 {
		t.Fatalf("first pass did not build the hour: queued=%v samples=%d", queuedHour(), hourSamples())
	}
	ingest(10*time.Minute, 12*time.Minute)
	check(store.drainRollupQueueAt(ctx, base.Add(12*time.Minute)))
	if !queuedHour() || hourSamples() != 40 {
		t.Fatalf("unfinished hour rebuilt again within the interval: queued=%v samples=%d", queuedHour(), hourSamples())
	}
	check(store.drainRollupQueueAt(ctx, base.Add(15*time.Minute)))
	if queuedHour() || hourSamples() != 48 {
		t.Fatalf("unfinished hour not rebuilt after the interval: queued=%v samples=%d", queuedHour(), hourSamples())
	}
	ingest(12*time.Minute, 60*time.Minute)
	check(store.drainRollupQueueAt(ctx, base.Add(16*time.Minute)))
	if !queuedHour() {
		t.Fatal("unfinished hour rebuilt again within the interval")
	}
	// A read rebuilds it on demand.
	rollups, _, _, err := store.QueryRollups(ctx, server.ID, base, base.Add(time.Hour), HourRollupSeconds, 100, "")
	check(err)
	if queuedHour() || hourSamples() != 240 || len(rollups) == 0 {
		t.Fatalf("read did not rebuild the queued hour: queued=%v samples=%d", queuedHour(), hourSamples())
	}
	// Once the hour ends it is rebuilt on the next pass, whatever the pacing.
	ingest(60*time.Minute, 61*time.Minute)
	check(store.drainRollupQueueAt(ctx, base.Add(61*time.Minute)))
	if queuedHour() {
		t.Fatal("finished hour left queued")
	}
}

func TestFleetTrafficMidTierBackfillsFromRollups(t *testing.T) {
	ctx := t.Context()
	store, err := OpenStore(ctx, filepath.Join(t.TempDir(), "fleet.db"), StoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 3, 10, 12, 0, 30, 0, time.UTC)
	server := testServer()
	check(store.EnsureServer(ctx, server))
	_, err = store.SetServerTags(ctx, server.ID, []string{"Edge"})
	check(err)
	old := now.Add(-9 * 24 * time.Hour).Truncate(fleetMidBucket)
	first := now.Add(-72 * time.Hour).Truncate(fleetMidBucket)
	later := now.Add(-48 * time.Hour).Truncate(fleetMidBucket)
	for _, start := range []time.Time{old, first, first.Add(fleetMidBucket), later} {
		check(store.PutRollups(ctx, []Rollup{{
			ServerID: server.ID, Metric: "net.billing.rx_bytes", BucketStart: start,
			BucketSeconds: MidRollupSeconds, CounterDelta: "300000", SampleCount: 2, Coverage: "complete",
		}}))
	}
	// A hub that recorded hourly totals before the tier existed has no tier cursor.
	check(store.SetFleetTrafficEnabled(ctx, true, now))
	recordedFrom := first.Truncate(time.Hour)
	_, err = store.db.ExecContext(ctx, `UPDATE fleet_traffic_settings SET next_mid=''`)
	check(err)
	_, err = store.db.ExecContext(ctx, `INSERT INTO fleet_traffic_hours (bucket_start,download_bytes,upload_bytes,download_servers,upload_servers,server_count) VALUES (?,NULL,NULL,0,0,1)`,
		FormatPersistedTime(recordedFrom))
	check(err)
	for i := 0; i < 100; i++ {
		check(store.captureFleetTraffic(ctx, now))
	}
	read := func(tag string, hours int) FleetTrafficHistory {
		t.Helper()
		history, err := store.FleetTrafficHistoryDetail(ctx, now, tag, hours)
		check(err)
		return history
	}
	for _, tag := range []string{"", "EDGE"} {
		history := read(tag, 168)
		if len(history.Mid) == 0 || history.MidEnd == nil || !history.MidEnd.Equal(now.Truncate(fleetMidBucket)) {
			t.Fatalf("expected five-minute points for %q: %+v", tag, history.MidEnd)
		}
		if !history.Mid[0].Start.Equal(recordedFrom) {
			t.Fatalf("backfill for %q started at %s, want the first hourly record %s", tag, history.Mid[0].Start, recordedFrom)
		}
		recorded := map[time.Time]string{}
		for _, point := range history.Mid {
			if point.Seconds != MidRollupSeconds {
				t.Fatalf("five-minute point has length %d", point.Seconds)
			}
			if point.DownloadBytes != nil {
				recorded[point.Start] = *point.DownloadBytes
			}
		}
		want := map[time.Time]string{first: "300000", first.Add(fleetMidBucket): "300000", later: "300000"}
		if len(recorded) != len(want) {
			t.Fatalf("recorded points for %q: %v, want %v", tag, recorded, want)
		}
		for start, bytes := range want {
			if recorded[start] != bytes {
				t.Fatalf("point %s for %q: %q", start, tag, recorded[start])
			}
		}
	}
	if day := read("", 24); len(day.Mid) == 0 || len(day.Mid) > 288 || day.Mid[0].Start.Before(now.Truncate(fleetMidBucket).Add(-24*time.Hour)) {
		t.Fatalf("a 24-hour request returned %d points from %s", len(day.Mid), day.Mid[0].Start)
	}
	if none := read("", 0); none.Mid != nil || none.MidEnd != nil {
		t.Fatalf("the five-minute tier should be omitted unless requested: %+v", none)
	}
	// Turning recording off and on starts again at the next bucket, without backfill.
	check(store.SetFleetTrafficEnabled(ctx, false, now))
	check(store.SetFleetTrafficEnabled(ctx, true, now))
	var cursor string
	check(store.db.QueryRowContext(ctx, `SELECT next_mid FROM fleet_traffic_settings`).Scan(&cursor))
	if cursor != FormatPersistedTime(now.Truncate(fleetMidBucket).Add(fleetMidBucket)) {
		t.Fatalf("re-enabled tier cursor %s", cursor)
	}
	later8 := now.Add(8 * 24 * time.Hour)
	check(store.captureFleetTraffic(ctx, later8))
	var expired int
	check(store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM fleet_traffic_mid WHERE bucket_start<?`,
		FormatPersistedTime(later8.Truncate(fleetMidBucket).Add(-fleetMidRetention))).Scan(&expired))
	if expired != 0 {
		t.Fatalf("retention left %d expired five-minute rows", expired)
	}
}
