package monitoring

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"net/netip"
	"strconv"
	"time"

	"github.com/Real-kia/payesh/internal/contracts"
)

type IPTrafficObservation = contracts.IPTrafficObservation

// UpsertIPTrafficObservations replaces the current active IP observations for
// a server in one transaction so removed IPs do not linger as stale rows.
func (s *Store) UpsertIPTrafficObservations(ctx context.Context, serverID contracts.ServerID, values []IPTrafficObservation) error {
	if s == nil || !validStoreServerID(serverID) || len(values) > MaxNodeAddresses {
		return errors.New("invalid ip traffic observations")
	}
	return s.writeIPTraffic(ctx, serverID, values, time.Time{}, time.Now())
}

// RecordNodeIPTrafficSnapshot accepts complete replacement snapshots in node
// timestamp order, including empty snapshots when the module stops.
func (s *Store) RecordNodeIPTrafficSnapshot(ctx context.Context, serverID contracts.ServerID, snapshot contracts.IPTrafficSnapshot, now time.Time) (bool, error) {
	if s == nil || !validStoreServerID(serverID) || len(snapshot.Observations) > MaxNodeAddresses || snapshot.ObservedAt.Before(now.Add(-time.Minute)) || snapshot.ObservedAt.After(now.Add(time.Minute)) {
		return false, errors.New("invalid IP traffic snapshot")
	}
	for _, row := range snapshot.Observations {
		if row.ObservedAt.Before(now.Add(-time.Minute)) || row.ObservedAt.After(now.Add(time.Minute)) {
			return false, errors.New("invalid IP traffic observation time")
		}
	}
	err := s.writeIPTraffic(ctx, serverID, snapshot.Observations, snapshot.ObservedAt, now)
	if errors.Is(err, errIPTrafficRateLimited) {
		return false, nil
	}
	return err == nil, err
}

var errIPTrafficRateLimited = errors.New("IP traffic snapshot arrived too soon")

func (s *Store) writeIPTraffic(ctx context.Context, serverID contracts.ServerID, values []IPTrafficObservation, snapshotAt, receivedAt time.Time) error {
	if err := s.ensureDerivedWritable(ctx); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if err := requireServerIngestAuthorityTx(ctx, tx, serverID); err != nil {
		return err
	}
	now := FormatPersistedTime(receivedAt)
	if !snapshotAt.IsZero() {
		var previous, received string
		stamp := FormatPersistedTime(snapshotAt)
		err := tx.QueryRowContext(ctx, `SELECT observed_at,received_at FROM ip_traffic_snapshot_cursors WHERE server_id=?`, serverID).Scan(&previous, &received)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if previous >= stamp {
			return nil
		}
		if received > FormatPersistedTime(receivedAt.Add(-10*time.Second)) {
			return errIPTrafficRateLimited
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO ip_traffic_snapshot_cursors(server_id,observed_at,received_at) VALUES(?,?,?)
            ON CONFLICT(server_id) DO UPDATE SET observed_at=excluded.observed_at,received_at=excluded.received_at`, serverID, stamp, now); err != nil {
			return err
		}
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM ip_traffic_observations WHERE server_id=?`, string(serverID)); err != nil {
		return err
	}
	for _, value := range values {
		addr, parseErr := netip.ParseAddr(value.IP)
		if parseErr != nil || (value.Family != "ipv4" && value.Family != "ipv6") || value.Generation == "" || value.ObservedAt.IsZero() || value.Continuity == "" || addr.Unmap().Is4() != (value.Family == "ipv4") || !validIPRate(value.RxBps) || !validIPRate(value.TxBps) || len(value.Generation) > 128 || len(value.Continuity) > 64 || len(value.Reason) > 256 || value.ObservedAt.After(receivedAt.Add(time.Minute)) {
			return errors.New("invalid ip traffic observation")
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO ip_traffic_observations(server_id,ip,family,rx_bytes,tx_bytes,rx_packets,tx_packets,rx_bps,tx_bps,generation,observed_at,continuity,reason,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			string(serverID),
			addr.Unmap().WithZone("").String(),
			value.Family,
			strconv.FormatUint(value.RxBytes, 10),
			strconv.FormatUint(value.TxBytes, 10),
			strconv.FormatUint(value.RxPackets, 10),
			strconv.FormatUint(value.TxPackets, 10),
			value.RxBps,
			value.TxBps,
			value.Generation,
			FormatPersistedTime(value.ObservedAt),
			value.Continuity,
			value.Reason,
			now,
		); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO ip_traffic_history SELECT * FROM ip_traffic_observations WHERE server_id=? AND observed_at>=?`, serverID, FormatPersistedTime(receivedAt.Add(-time.Hour))); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM ip_traffic_history WHERE server_id=? AND observed_at<?`, serverID, FormatPersistedTime(receivedAt.Add(-time.Hour))); err != nil {
		return err
	}
	return tx.Commit()
}

func validIPRate(rate float64) bool {
	return rate >= 0 && !math.IsInf(rate, 0)
}

// ListIPTrafficObservations returns all recorded per-IP observations for a server.
func (s *Store) ListIPTrafficObservations(ctx context.Context, serverID contracts.ServerID) ([]IPTrafficObservation, error) {
	return s.QueryIPTrafficObservations(ctx, serverID, time.Time{})
}

// QueryIPTrafficObservations averages continuous rate samples and returns the latest counters per IP in the window.
func (s *Store) QueryIPTrafficObservations(ctx context.Context, serverID contracts.ServerID, since time.Time) ([]IPTrafficObservation, error) {
	if s == nil || !validStoreServerID(serverID) {
		return nil, errors.New("invalid ip traffic observation server")
	}
	const fields = "ip,family,rx_bytes,tx_bytes,rx_packets,tx_packets,rx_bps,tx_bps,generation,observed_at,continuity,reason"
	query := "SELECT " + fields + " FROM ip_traffic_observations WHERE server_id=? ORDER BY ip"
	args := []any{serverID}
	if !since.IsZero() {
		query = `WITH ranked AS (
            SELECT ip,family,rx_bytes,tx_bytes,rx_packets,tx_packets,generation,observed_at,continuity,reason,
              COALESCE(AVG(rx_bps) FILTER (WHERE continuity='continuous') OVER (PARTITION BY ip),0) AS rx_bps,
              COALESCE(AVG(tx_bps) FILTER (WHERE continuity='continuous') OVER (PARTITION BY ip),0) AS tx_bps,
              ROW_NUMBER() OVER (PARTITION BY ip ORDER BY observed_at DESC) AS position
            FROM ip_traffic_history WHERE server_id=? AND observed_at>=? AND observed_at<=?
        ) SELECT ` + fields + ` FROM ranked WHERE position=1 ORDER BY ip`
		args = append(args, FormatPersistedTime(since), FormatPersistedTime(time.Now()))
	}
	rows, err := s.readDB().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]IPTrafficObservation, 0)
	for rows.Next() {
		var item IPTrafficObservation
		var rxB, txB, rxP, txP, observedAt string
		if err := rows.Scan(&item.IP, &item.Family, &rxB, &txB, &rxP, &txP, &item.RxBps, &item.TxBps, &item.Generation, &observedAt, &item.Continuity, &item.Reason); err != nil {
			return nil, err
		}
		var err error
		if item.RxBytes, err = strconv.ParseUint(rxB, 10, 64); err != nil {
			return nil, err
		}
		if item.TxBytes, err = strconv.ParseUint(txB, 10, 64); err != nil {
			return nil, err
		}
		if item.RxPackets, err = strconv.ParseUint(rxP, 10, 64); err != nil {
			return nil, err
		}
		if item.TxPackets, err = strconv.ParseUint(txP, 10, 64); err != nil {
			return nil, err
		}
		if item.ObservedAt, err = time.Parse(persistedTimeLayout, observedAt); err != nil {
			return nil, err
		}
		item.ServerID = serverID
		result = append(result, item)
	}
	return result, rows.Err()
}
