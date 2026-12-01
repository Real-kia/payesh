package monitoring

import (
	"context"
	"errors"
	"net/netip"
	"strconv"
	"time"

	"github.com/Real-kia/payesh/internal/contracts"
)

// IPTrafficObservation stores the latest per-IP byte/packet totals and rates.
type IPTrafficObservation struct {
	ServerID   contracts.ServerID `json:"server_id"`
	IP         string             `json:"ip"`
	Family     string             `json:"family"`
	RxBytes    uint64             `json:"rx_bytes"`
	TxBytes    uint64             `json:"tx_bytes"`
	RxPackets  uint64             `json:"rx_packets"`
	TxPackets  uint64             `json:"tx_packets"`
	RxBps      float64            `json:"rx_bps"`
	TxBps      float64            `json:"tx_bps"`
	Generation string             `json:"generation"`
	ObservedAt time.Time          `json:"observed_at"`
	Continuity string             `json:"continuity"`
	Reason     string             `json:"reason,omitempty"`
}

// UpsertIPTrafficObservations replaces the current active IP observations for
// a server in one transaction so removed IPs do not linger as stale rows.
func (s *Store) UpsertIPTrafficObservations(ctx context.Context, serverID contracts.ServerID, values []IPTrafficObservation) error {
	if s == nil || !validStoreServerID(serverID) || len(values) > MaxNodeAddresses {
		return errors.New("invalid ip traffic observations")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `DELETE FROM ip_traffic_observations WHERE server_id=?`, string(serverID)); err != nil {
		return err
	}
	now := FormatPersistedTime(time.Now().UTC())
	for _, value := range values {
		addr, parseErr := netip.ParseAddr(value.IP)
		if parseErr != nil || (value.Family != "ipv4" && value.Family != "ipv6") || value.Generation == "" || value.ObservedAt.IsZero() || value.Continuity == "" {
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
	return tx.Commit()
}

// ListIPTrafficObservations returns all recorded per-IP observations for a server.
func (s *Store) ListIPTrafficObservations(ctx context.Context, serverID contracts.ServerID) ([]IPTrafficObservation, error) {
	if s == nil || !validStoreServerID(serverID) {
		return nil, errors.New("invalid ip traffic observation server")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT ip,family,rx_bytes,tx_bytes,rx_packets,tx_packets,rx_bps,tx_bps,generation,observed_at,continuity,reason FROM ip_traffic_observations WHERE server_id=? ORDER BY ip`, string(serverID))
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
