package monitoring

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	fleetTrafficRetention = 30 * 24 * time.Hour
	fleetFineRetention    = 24 * time.Hour
	fleetFineBucket       = time.Duration(MidRollupSeconds) * time.Second
	// The middle tier keeps five-minute totals as long as per-server
	// five-minute rollups exist, for multi-day charts.
	fleetMidRetention = 7 * 24 * time.Hour
	fleetMidBucket    = time.Duration(MidRollupSeconds) * time.Second
	// Saved buckets missing servers are revisited for at least this long and
	// at least 24 buckets, so servers whose samples arrive late still join.
	fleetRevisionWindow = 2 * time.Hour
	// Buckets under five minutes are built from raw samples. A sample this far outside
	// the scanned range can still bound an interval that crosses into it.
	fleetSampleMargin = 5 * time.Minute
)

// ValidFleetFineSeconds reports whether seconds is a supported fine-resolution
// bucket: 15, 20 or 30 seconds, one minute, or the default five minutes.
func ValidFleetFineSeconds(seconds int) bool {
	switch seconds {
	case 15, 20, 30, 60, MidRollupSeconds:
		return true
	}
	return false
}

type FleetTrafficHour struct {
	Start           time.Time `json:"start"`
	DownloadBytes   *string   `json:"download_bytes"`
	UploadBytes     *string   `json:"upload_bytes"`
	DownloadServers int       `json:"download_servers"`
	UploadServers   int       `json:"upload_servers"`
	ServerCount     int       `json:"server_count"`
	Seconds         int       `json:"seconds"`
}

type FleetTrafficHistory struct {
	Enabled       bool               `json:"enabled"`
	End           time.Time          `json:"end"`
	Hours         []FleetTrafficHour `json:"hours"`
	FiveMinuteEnd *time.Time         `json:"five_minute_end,omitempty"`
	// FiveMinutes holds the fine-resolution points. Each point's Seconds is
	// its own length; FineSeconds is the length new points are saved with.
	FiveMinutes []FleetTrafficHour `json:"five_minutes,omitempty"`
	FineSeconds int                `json:"fine_seconds"`
	Tags        []string           `json:"tags,omitempty"`
	// Mid holds five-minute points from the 7-day tier, only when requested.
	MidEnd *time.Time         `json:"mid_end,omitempty"`
	Mid    []FleetTrafficHour `json:"mid,omitempty"`
}

func (s *Store) FleetTrafficEnabled(ctx context.Context) (bool, error) {
	var enabled bool
	err := s.readDB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM fleet_traffic_settings)`).Scan(&enabled)
	return enabled, err
}

// FleetTrafficFineSeconds is the length of new fine-resolution buckets.
func (s *Store) FleetTrafficFineSeconds(ctx context.Context) (int, error) {
	var seconds int
	err := s.readDB().QueryRowContext(ctx, `SELECT COALESCE((SELECT fine_seconds FROM fleet_traffic_settings), ?)`, MidRollupSeconds).Scan(&seconds)
	if err == nil && !ValidFleetFineSeconds(seconds) {
		seconds = MidRollupSeconds
	}
	return seconds, err
}

// SetFleetTrafficFineSeconds changes the fine-resolution bucket length while
// recording is on. New buckets start at the next boundary of the new length
// after the last saved one, so lengths never overlap.
func (s *Store) SetFleetTrafficFineSeconds(ctx context.Context, seconds int) error {
	if !ValidFleetFineSeconds(seconds) {
		return errors.New("unsupported fleet traffic resolution")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var cursor string
	err = tx.QueryRowContext(ctx, `SELECT next_five_minutes FROM fleet_traffic_settings WHERE singleton=1`).Scan(&cursor)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("fleet traffic recording is off")
	}
	if err != nil {
		return err
	}
	if cursor != "" {
		next, err := time.Parse(time.RFC3339Nano, cursor)
		if err != nil {
			return err
		}
		cursor = FormatPersistedTime(nextFleetBucket(next, time.Duration(seconds)*time.Second))
	}
	if _, err := tx.ExecContext(ctx, `UPDATE fleet_traffic_settings SET fine_seconds=?,next_five_minutes=? WHERE singleton=1`, seconds, cursor); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) SetFleetTrafficEnabled(ctx context.Context, enabled bool, now time.Time) error {
	if !enabled {
		_, err := s.db.ExecContext(ctx, `DELETE FROM fleet_traffic_settings WHERE singleton=1`)
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO fleet_traffic_settings (singleton,next_hour,next_five_minutes,next_mid) VALUES (1,?,?,?)`,
		FormatPersistedTime(nextFleetBucket(now, time.Hour)), FormatPersistedTime(nextFleetBucket(now, fleetFineBucket)), FormatPersistedTime(nextFleetBucket(now, fleetMidBucket)))
	return err
}

func nextFleetBucket(now time.Time, duration time.Duration) time.Time {
	start := now.UTC().Truncate(duration)
	if start.Before(now) {
		return start.Add(duration)
	}
	return start
}

func (s *Store) FleetTrafficHistory(ctx context.Context, now time.Time) (FleetTrafficHistory, error) {
	return s.FleetTrafficHistoryByTag(ctx, now, "")
}

func (s *Store) FleetTrafficHistoryByTag(ctx context.Context, now time.Time, tag string) (FleetTrafficHistory, error) {
	return s.FleetTrafficHistoryDetail(ctx, now, tag, 0)
}

// FleetTrafficHistoryDetail also returns the last midHours (up to 168) of
// the five-minute tier.
func (s *Store) FleetTrafficHistoryDetail(ctx context.Context, now time.Time, tag string, midHours int) (FleetTrafficHistory, error) {
	end := now.UTC().Truncate(time.Hour)
	result := FleetTrafficHistory{End: end, Hours: []FleetTrafficHour{}}
	var err error
	if result.Enabled, err = s.FleetTrafficEnabled(ctx); err != nil {
		return result, err
	}
	if tag == "" {
		rows, err := s.readDB().QueryContext(ctx, `SELECT DISTINCT tag FROM fleet_traffic_tag_hours
			WHERE bucket_start>=? AND bucket_start<? ORDER BY tag`,
			FormatPersistedTime(end.Add(-fleetTrafficRetention)), FormatPersistedTime(end))
		if err != nil {
			return result, err
		}
		for rows.Next() {
			var label string
			if err := rows.Scan(&label); err != nil {
				rows.Close()
				return result, err
			}
			result.Tags = append(result.Tags, label)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return result, err
		}
	}
	if result.FineSeconds, err = s.FleetTrafficFineSeconds(ctx); err != nil {
		return result, err
	}
	query := `SELECT bucket_start,download_bytes,upload_bytes,download_servers,upload_servers,server_count,3600 FROM `
	args := []any{FormatPersistedTime(end.Add(-fleetTrafficRetention)), FormatPersistedTime(end)}
	if tag == "" {
		query += "fleet_traffic_hours WHERE "
	} else {
		query += "fleet_traffic_tag_hours WHERE tag=? AND "
		args = append([]any{strings.ToLower(tag)}, args...)
	}
	result.Hours, err = s.readFleetTrafficPoints(ctx, query+"bucket_start>=? AND bucket_start<? ORDER BY bucket_start", args...)
	if err != nil {
		return result, err
	}
	fineEnd := now.UTC().Truncate(time.Duration(result.FineSeconds) * time.Second)
	result.FiveMinutes, err = s.readFleetTrafficPoints(ctx, `SELECT bucket_start,download_bytes,upload_bytes,download_servers,upload_servers,server_count,bucket_seconds
		FROM fleet_traffic_five_minutes WHERE tag=? AND bucket_start>=? AND bucket_start<? ORDER BY bucket_start`,
		strings.ToLower(tag), FormatPersistedTime(fineEnd.Add(-fleetFineRetention)), FormatPersistedTime(fineEnd))
	if len(result.FiveMinutes) > 0 {
		result.FiveMinuteEnd = &fineEnd
	}
	if err != nil || midHours <= 0 {
		return result, err
	}
	midEnd := now.UTC().Truncate(fleetMidBucket)
	window := min(time.Duration(midHours)*time.Hour, fleetMidRetention)
	result.Mid, err = s.readFleetTrafficPoints(ctx, `SELECT bucket_start,download_bytes,upload_bytes,download_servers,upload_servers,server_count,bucket_seconds
		FROM fleet_traffic_mid WHERE tag=? AND bucket_start>=? AND bucket_start<? ORDER BY bucket_start`,
		strings.ToLower(tag), FormatPersistedTime(midEnd.Add(-window)), FormatPersistedTime(midEnd))
	if len(result.Mid) > 0 {
		result.MidEnd = &midEnd
	}
	return result, err
}

// startFleetMidTier begins the five-minute tier of a hub that recorded fleet
// traffic before the tier existed. Per-server rollups outlive raw samples, so
// it backfills from the first hourly record of the last 7 days.
func (s *Store) startFleetMidTier(ctx context.Context, now time.Time) error {
	cutoff := FormatPersistedTime(now.UTC().Truncate(fleetMidBucket).Add(-fleetMidRetention))
	_, err := s.db.ExecContext(ctx, `UPDATE fleet_traffic_settings SET next_mid=COALESCE(
		(SELECT MIN(bucket_start) FROM fleet_traffic_hours WHERE bucket_start>=?), ?) WHERE singleton=1 AND next_mid=''`,
		cutoff, FormatPersistedTime(nextFleetBucket(now, fleetMidBucket)))
	return err
}

func (s *Store) readFleetTrafficPoints(ctx context.Context, query string, args ...any) ([]FleetTrafficHour, error) {
	rows, err := s.readDB().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	points := []FleetTrafficHour{}
	for rows.Next() {
		var point FleetTrafficHour
		var start string
		if err := rows.Scan(&start, &point.DownloadBytes, &point.UploadBytes, &point.DownloadServers, &point.UploadServers, &point.ServerCount, &point.Seconds); err != nil {
			return nil, err
		}
		point.Start, err = time.Parse(persistedTimeLayout, start)
		if err != nil {
			return nil, err
		}
		points = append(points, point)
	}
	return points, rows.Err()
}

// fleetChangeTracker remembers what the previous capture pass already saw.
// Buckets missing servers are rebuilt only when samples stored since then, or
// rollups rebuilt or still queued since then, can add to them. Rebuilding them
// on every pass rescanned hours of raw samples twice a minute whenever a node
// never reports traffic, which keeps those buckets partial for good.
type fleetChangeTracker struct {
	mu sync.Mutex
	// fullAt is when every revisable bucket was last rebuilt; zero forces it.
	fullAt time.Time
	// rowid is the newest metric_samples row the previous pass saw.
	rowid int64
	// pending is the oldest rollup bucket still queued after that pass.
	pending time.Time
	// midStarted is set once the five-minute tier's cursor was checked.
	midStarted bool

	touchedMu sync.Mutex
	// touched is the oldest rollup bucket written since the previous pass.
	touched time.Time
}

// fleetFullRevision bounds how long a change this process cannot observe,
// such as rollups written by another process, waits to be revisited.
const fleetFullRevision = 30 * time.Minute

func (t *fleetChangeTracker) touch(start time.Time) {
	t.touchedMu.Lock()
	if t.touched.IsZero() || start.Before(t.touched) {
		t.touched = start
	}
	t.touchedMu.Unlock()
}

func (t *fleetChangeTracker) takeTouched() time.Time {
	t.touchedMu.Lock()
	defer t.touchedMu.Unlock()
	touched := t.touched
	t.touched = time.Time{}
	return touched
}

// fleetChangedSince reports the oldest time new data can affect, whether any
// change exists, and the newest sample row. A zero time with changed set
// means everything may have changed.
func (s *Store) fleetChangedSince(ctx context.Context, now time.Time) (time.Time, bool, int64, error) {
	tracker := &s.fleetChanges
	touched := tracker.takeTouched()
	var newest int64
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(rowid),0) FROM metric_samples`).Scan(&newest); err != nil {
		return time.Time{}, false, 0, err
	}
	// A deleted newest row lets SQLite reuse row ids; start over then.
	if tracker.fullAt.IsZero() || now.Sub(tracker.fullAt) >= fleetFullRevision || now.Before(tracker.fullAt) || newest < tracker.rowid {
		return time.Time{}, true, newest, nil
	}
	var observed sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT MIN(observed_at) FROM metric_samples WHERE rowid>? AND rowid<=?`, tracker.rowid, newest).Scan(&observed); err != nil {
		return time.Time{}, false, 0, err
	}
	queued, err := s.oldestQueuedRollup(ctx, now)
	if err != nil {
		return time.Time{}, false, 0, err
	}
	var from time.Time
	changed := false
	for _, at := range []time.Time{tracker.pending, touched} {
		if !at.IsZero() && (!changed || at.Before(from)) {
			from, changed = at, true
		}
	}
	for _, value := range []string{observed.String, queued} {
		if value == "" {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			return time.Time{}, true, newest, nil
		}
		if !changed || at.Before(from) {
			from, changed = at, true
		}
	}
	return from, changed, newest, nil
}

// oldestQueuedRollup ignores unfinished hours: the worker keeps them queued
// between paced rebuilds, and fleet totals never read an unfinished hour.
func (s *Store) oldestQueuedRollup(ctx context.Context, now time.Time) (string, error) {
	var oldest string
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MIN(bucket_start),'') FROM rollup_rebuild_queue WHERE NOT (bucket_seconds=? AND bucket_start>?)`,
		HourRollupSeconds, FormatPersistedTime(now.UTC().Add(-time.Hour))).Scan(&oldest)
	return oldest, err
}

func (s *Store) captureFleetTraffic(ctx context.Context, now time.Time) error {
	fine, err := s.FleetTrafficFineSeconds(ctx)
	if err != nil {
		return err
	}
	tracker := &s.fleetChanges
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	changedFrom, changed, newest, err := s.fleetChangedSince(ctx, now)
	if err != nil {
		return err
	}
	if !tracker.midStarted {
		if err := s.startFleetMidTier(ctx, now); err != nil {
			return err
		}
		tracker.midStarted = true
	}
	if err := errors.Join(
		s.captureFleetTrafficBuckets(ctx, now, time.Duration(fine)*time.Second, time.Minute, fleetFineRetention,
			"next_five_minutes", "fleet_traffic_five_minutes", "fleet_traffic_five_minutes", changedFrom, changed),
		s.captureFleetTrafficBuckets(ctx, now, time.Hour, 5*time.Minute, fleetTrafficRetention,
			"next_hour", "fleet_traffic_hours", "fleet_traffic_tag_hours", changedFrom, changed),
		s.captureFleetTrafficBuckets(ctx, now, fleetMidBucket, time.Minute, fleetMidRetention,
			"next_mid", "fleet_traffic_mid", "fleet_traffic_mid", changedFrom, changed),
	); err != nil {
		// Revisit everything next time rather than lose this pass's changes.
		tracker.fullAt = time.Time{}
		return err
	}
	// Rollups still queued change after this pass, so the next one revisits them.
	queued, err := s.oldestQueuedRollup(ctx, now)
	if err != nil {
		tracker.fullAt = time.Time{}
		return err
	}
	tracker.pending = time.Time{}
	if queued != "" {
		if tracker.pending, err = time.Parse(time.RFC3339Nano, queued); err != nil {
			tracker.fullAt = time.Time{}
			return err
		}
	}
	if changed && changedFrom.IsZero() {
		tracker.fullAt = now
	}
	tracker.rowid = newest
	return nil
}

func (s *Store) captureFleetTrafficBuckets(ctx context.Context, now time.Time, bucket, grace, retention time.Duration, cursor, fleetTable, tagTable string, changedFrom time.Time, changed bool) error {
	end := now.UTC().Add(-grace).Truncate(bucket)
	endText := FormatPersistedTime(end)
	cutoff := FormatPersistedTime(now.UTC().Truncate(bucket).Add(-retention))
	reviseFrom := FormatPersistedTime(end.Add(-max(fleetRevisionWindow, 24*bucket)))
	if reviseFrom < cutoff {
		reviseFrom = cutoff
	}
	// Saved buckets can only gain servers from data stored since the last
	// pass. A changed sample also bounds intervals reaching into earlier buckets.
	if !changed {
		reviseFrom = endText
	} else if !changedFrom.IsZero() {
		if from := FormatPersistedTime(changedFrom.UTC().Add(-fleetSampleMargin - bucket).Truncate(bucket)); from > reviseFrom {
			reviseFrom = from
		}
	}
	// The fine table holds buckets of more than one length. Only buckets of
	// the length being captured are revisited.
	fleetRows, sameLength := "", ""
	if fleetTable == tagTable {
		fleetRows = "tag='' AND "
		sameLength = fmt.Sprintf("bucket_seconds=%d AND ", int(bucket/time.Second))
	}
	partial := `SELECT bucket_start FROM ` + fleetTable + ` WHERE ` + fleetRows + sameLength + `bucket_start>=? AND bucket_start<?
		AND (download_servers<server_count OR upload_servers<server_count)`
	var due bool
	err := s.readDB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM fleet_traffic_settings WHERE `+cursor+`<?)
		OR EXISTS(SELECT 1 FROM `+fleetTable+` WHERE bucket_start<?) OR EXISTS(`+partial+`)`,
		endText, cutoff, reviseFrom, endText).Scan(&due)
	if err != nil || !due {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM `+fleetTable+` WHERE bucket_start<?`, cutoff); err != nil {
		return err
	}
	if tagTable != fleetTable {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+tagTable+` WHERE bucket_start<?`, cutoff); err != nil {
			return err
		}
	}
	// An existing opt-in predates the fine-resolution cursor. Start with the
	// next full bucket because the old settings do not retain the opt-in time.
	if _, err := tx.ExecContext(ctx, `UPDATE fleet_traffic_settings SET `+cursor+`=? WHERE `+cursor+`=''`,
		FormatPersistedTime(nextFleetBucket(now, bucket))); err != nil {
		return err
	}
	var start string
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT MAX(`+cursor+`, ?) FROM fleet_traffic_settings), '')`, cutoff).Scan(&start); err != nil {
		return err
	}
	if start == "" {
		return tx.Commit()
	}
	// Only buckets saved while recording was enabled are revisited.
	revisable := make(map[string]bool)
	scanStart := start
	saved, err := tx.QueryContext(ctx, partial, reviseFrom, start)
	if err != nil {
		return err
	}
	for saved.Next() {
		var label string
		if err := saved.Scan(&label); err != nil {
			saved.Close()
			return err
		}
		revisable[label] = true
		scanStart = min(scanStart, label)
	}
	saved.Close()
	if err := saved.Err(); err != nil {
		return err
	}
	batchEnd := start
	if start < endText {
		first, err := time.Parse(time.RFC3339Nano, start)
		if err != nil {
			return err
		}
		// Bound catch-up work per pass so ingestion can continue between batches.
		batchEnd = endText
		if limit := FormatPersistedTime(first.Add(24 * bucket)); limit < batchEnd {
			batchEnd = limit
		}
	}
	if scanStart >= batchEnd {
		return tx.Commit()
	}
	var serverCount int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM servers`).Scan(&serverCount); err != nil {
		return err
	}
	// Snapshot the tags independently of server lifetime. An old hour keeps
	// the same totals and coverage even when a server is renamed or removed.
	serverTags := make(map[string][]string)
	tagCounts := make(map[string]int)
	tags, err := tx.QueryContext(ctx, `SELECT server_id,tag FROM server_tags`)
	if err != nil {
		return err
	}
	for tags.Next() {
		var id, label string
		if err := tags.Scan(&id, &label); err != nil {
			tags.Close()
			return err
		}
		tag := strings.ToLower(label)
		serverTags[id] = append(serverTags[id], tag)
		tagCounts[tag]++
	}
	tags.Close()
	if err := tags.Err(); err != nil {
		return err
	}
	type totals struct {
		bytes [2]big.Int
		count [2]int
	}
	type pointKey struct{ bucket, tag string }
	points := make(map[pointKey]*totals)
	add := func(key pointKey, direction int, value *big.Int) {
		point := points[key]
		if point == nil {
			point = &totals{}
			points[key] = point
		}
		point.bytes[direction].Add(&point.bytes[direction], value)
		point.count[direction]++
	}
	var deltas []fleetDelta
	if bucket%(time.Duration(MidRollupSeconds)*time.Second) == 0 {
		deltas, err = fleetRollupDeltas(ctx, tx, bucket, scanStart, batchEnd)
	} else {
		deltas, err = fleetSampleDeltas(ctx, tx, bucket, scanStart, batchEnd)
	}
	if err != nil {
		return err
	}
	for _, delta := range deltas {
		if delta.bucket < start && !revisable[delta.bucket] {
			continue
		}
		add(pointKey{bucket: delta.bucket}, delta.direction, delta.bytes)
		for _, tag := range serverTags[delta.server] {
			add(pointKey{bucket: delta.bucket, tag: tag}, delta.direction, delta.bytes)
		}
	}
	// Save every new bucket, even an empty one, so it can be revisited.
	for label := start; label < batchEnd; {
		if points[pointKey{bucket: label}] == nil {
			points[pointKey{bucket: label}] = &totals{}
		}
		next, err := time.Parse(time.RFC3339Nano, label)
		if err != nil {
			return err
		}
		label = FormatPersistedTime(next.Add(bucket))
	}
	// A direction is replaced only when more servers report it now.
	upsert := func(table string, tagged bool) string {
		columns, values, conflict := "bucket_start,", "?,", "bucket_start"
		if tagged {
			columns, values, conflict = "bucket_start,tag,", "?,?,", "tag,bucket_start"
		}
		if table == fleetTable && fleetTable == tagTable {
			columns, values = columns+"bucket_seconds,", values+fmt.Sprintf("%d,", int(bucket/time.Second))
		}
		replace := func(direction string) string {
			saved, next := table+"."+direction, "excluded."+direction
			return direction + `_bytes=CASE WHEN ` + next + `_servers>` + saved + `_servers THEN ` + next + `_bytes ELSE ` + saved + `_bytes END, ` +
				direction + `_servers=MAX(` + saved + `_servers,` + next + `_servers)`
		}
		return `INSERT INTO ` + table + ` (` + columns + `download_bytes,upload_bytes,download_servers,upload_servers,server_count) VALUES (` + values + `?,?,?,?,?)
			ON CONFLICT(` + conflict + `) DO UPDATE SET ` + replace("download") + `, ` + replace("upload") + `,
			server_count=MAX(` + table + `.server_count,excluded.server_count)
			WHERE excluded.download_servers>` + table + `.download_servers OR excluded.upload_servers>` + table + `.upload_servers`
	}
	for key, point := range points {
		var bytes [2]any
		for direction, count := range point.count {
			if count > 0 {
				bytes[direction] = point.bytes[direction].String()
			}
		}
		count := serverCount
		if key.tag != "" {
			count = tagCounts[key.tag]
		}
		query := upsert(tagTable, true)
		args := []any{key.bucket, key.tag, bytes[0], bytes[1], point.count[0], point.count[1], count}
		if key.tag == "" && fleetTable != tagTable {
			query = upsert(fleetTable, false)
			args = append(args[:1], args[2:]...)
		}
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE fleet_traffic_settings SET `+cursor+`=? WHERE singleton=1 AND `+cursor+`<?`, batchEnd, batchEnd); err != nil {
		return err
	}
	return tx.Commit()
}

type fleetDelta struct {
	server, bucket string
	direction      int
	bytes          *big.Int
}

// fleetRollupDeltas reads each server's billed bytes from its complete rollups.
func fleetRollupDeltas(ctx context.Context, tx *sql.Tx, bucket time.Duration, from, to string) ([]fleetDelta, error) {
	rows, err := tx.QueryContext(ctx, `SELECT s.id,r.bucket_start,r.metric,r.counter_delta
		FROM servers s CROSS JOIN metric_rollups r
		WHERE r.server_id=s.id AND r.bucket_seconds=? AND r.bucket_start>=? AND r.bucket_start<?
		  AND r.metric IN ('net.billing.rx_bytes','net.billing.tx_bytes') AND r.coverage='complete' AND r.counter_delta<>''
		  AND NOT EXISTS (SELECT 1 FROM rollup_rebuild_queue q WHERE q.server_id=r.server_id
		    AND q.bucket_start=r.bucket_start AND q.bucket_seconds=r.bucket_seconds)`, int(bucket/time.Second), from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var deltas []fleetDelta
	for rows.Next() {
		var delta fleetDelta
		var metric, raw string
		if err := rows.Scan(&delta.server, &delta.bucket, &metric, &raw); err != nil {
			return nil, err
		}
		if !decimalCounter(raw) {
			continue
		}
		if metric == "net.billing.tx_bytes" {
			delta.direction = 1
		}
		delta.bytes, _ = new(big.Int).SetString(raw, 10)
		deltas = append(deltas, delta)
	}
	return deltas, rows.Err()
}

// fleetSampleDeltas builds buckets shorter than a rollup from raw samples.
// Each counter interval is split across the buckets it overlaps in proportion
// to time, and a server counts for a bucket only when valid intervals cover
// all of it. Intervals follow the rollup rules: consecutive sequences of one
// collector run, valid readings, a trusted clock and no counter reset.
func fleetSampleDeltas(ctx context.Context, tx *sql.Tx, bucket time.Duration, from, to string) ([]fleetDelta, error) {
	first, err := time.Parse(time.RFC3339Nano, from)
	if err != nil {
		return nil, err
	}
	last, err := time.Parse(time.RFC3339Nano, to)
	if err != nil {
		return nil, err
	}
	known := make(map[string]bool)
	servers, err := tx.QueryContext(ctx, `SELECT id FROM servers`)
	if err != nil {
		return nil, err
	}
	for servers.Next() {
		var id string
		if err := servers.Scan(&id); err != nil {
			servers.Close()
			return nil, err
		}
		known[id] = true
	}
	servers.Close()
	if err := servers.Err(); err != nil {
		return nil, err
	}
	type reading struct {
		epoch      string
		sequence   uint64
		observed   time.Time
		uncertain  bool
		counter    [2]uint64
		usable     [2]bool
		sequenceOK bool
	}
	// Sorting by server in SQL would make SQLite scan the full history.
	rows, err := tx.QueryContext(ctx, `SELECT server_id,collector_epoch,sequence,observed_at,COALESCE(timestamp_uncertainty,''),
		json_extract(counters_json,'$."net.billing.rx_bytes"'),json_extract(counters_json,'$."net.billing.tx_bytes"'),
		COALESCE(json_extract(validity_json,'$."net.billing.rx_bytes"'),''),COALESCE(json_extract(validity_json,'$."net.billing.tx_bytes"'),'')
		FROM metric_samples INDEXED BY metric_samples_retention WHERE observed_at>=? AND observed_at<?`,
		FormatPersistedTime(first.Add(-fleetSampleMargin)), FormatPersistedTime(last.Add(fleetSampleMargin)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	readings := make(map[string][]reading)
	for rows.Next() {
		var server, epoch, sequence, observed, uncertainty string
		var counters [2]sql.NullString
		var validity [2]string
		if err := rows.Scan(&server, &epoch, &sequence, &observed, &uncertainty, &counters[0], &counters[1], &validity[0], &validity[1]); err != nil {
			return nil, err
		}
		if !known[server] {
			continue
		}
		item := reading{epoch: epoch, uncertain: timestampUncertain(uncertainty)}
		var err error
		item.sequence, err = strconv.ParseUint(sequence, 10, 64)
		item.sequenceOK = err == nil
		if item.observed, err = time.Parse(persistedTimeLayout, observed); err != nil {
			continue
		}
		for direction := range counters {
			value, err := strconv.ParseUint(counters[direction].String, 10, 64)
			state := validity[direction]
			item.counter[direction] = value
			item.usable[direction] = counters[direction].Valid && err == nil && state != "unavailable" && state != "stale" && state != "uncertain"
		}
		readings[server] = append(readings[server], item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	type share struct {
		bytes   big.Int
		covered time.Duration
		broken  bool
	}
	var deltas []fleetDelta
	for server, list := range readings {
		sort.Slice(list, func(i, j int) bool {
			if list[i].observed.Equal(list[j].observed) {
				return list[i].sequence < list[j].sequence
			}
			return list[i].observed.Before(list[j].observed)
		})
		for direction := range 2 {
			shares := make(map[time.Time]*share)
			for index := 1; index < len(list); index++ {
				before, after := list[index-1], list[index]
				span := after.observed.Sub(before.observed)
				if span <= 0 || !after.observed.After(first) || !before.observed.Before(last) {
					continue
				}
				valid := before.epoch == after.epoch && before.sequenceOK && after.sequenceOK && after.sequence == before.sequence+1 &&
					!before.uncertain && !after.uncertain && before.usable[direction] && after.usable[direction] &&
					after.counter[direction] >= before.counter[direction]
				total := new(big.Int).SetUint64(after.counter[direction] - before.counter[direction])
				for start := before.observed.Truncate(bucket); start.Before(after.observed); start = start.Add(bucket) {
					if start.Before(first) || !start.Before(last) {
						continue
					}
					since, until := start, start.Add(bucket)
					if before.observed.After(since) {
						since = before.observed
					}
					if after.observed.Before(until) {
						until = after.observed
					}
					overlap := until.Sub(since)
					if overlap <= 0 {
						continue
					}
					item := shares[start]
					if item == nil {
						item = &share{}
						shares[start] = item
					}
					if !valid {
						item.broken = true
						continue
					}
					part := new(big.Int).Mul(total, big.NewInt(int64(overlap)))
					item.bytes.Add(&item.bytes, part.Quo(part, big.NewInt(int64(span))))
					item.covered += overlap
				}
			}
			for start, item := range shares {
				if item.broken || item.covered < bucket {
					continue
				}
				deltas = append(deltas, fleetDelta{server: server, bucket: FormatPersistedTime(start), direction: direction, bytes: &item.bytes})
			}
		}
	}
	return deltas, nil
}
