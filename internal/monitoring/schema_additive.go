package monitoring

import (
	"context"
	"fmt"
)

// Additive schema changes are applied on every open, whatever version the
// database is at. Use them for anything an older binary can safely ignore:
// a new table, a new nullable or defaulted column, or a new index. They do
// not bump CurrentSchemaVersion, so an older release can still open the
// database and a rollback keeps working.
//
// Anything that rewrites, renames, drops, or reinterprets existing data still
// needs a versioned SchemaStep (with its pre-migration backup).
//
// To add a change, append to the lists below. TestAdditiveSchemaUpgradesOldDatabases
// covers every entry automatically.

type additiveTable struct {
	name string
	ddl  string // must be CREATE TABLE IF NOT EXISTS <name> (...)
}

type additiveColumn struct {
	table  string
	column string
	ddl    string // must be ALTER TABLE <table> ADD COLUMN <column> ..., nullable or with a DEFAULT
	// backfill optionally fills the new column for existing rows. It runs
	// only when the column was just added.
	backfill string
}

type additiveIndex struct {
	name string
	ddl  string // must be CREATE INDEX IF NOT EXISTS <name> ...
}

var additiveTables = []additiveTable{
	{name: "ip_traffic_observations", ddl: `CREATE TABLE IF NOT EXISTS ip_traffic_observations (
  server_id TEXT NOT NULL,
  ip TEXT NOT NULL,
  family TEXT NOT NULL,
  rx_bytes TEXT NOT NULL,
  tx_bytes TEXT NOT NULL,
  rx_packets TEXT NOT NULL,
  tx_packets TEXT NOT NULL,
  rx_bps REAL NOT NULL DEFAULT 0,
  tx_bps REAL NOT NULL DEFAULT 0,
  generation TEXT NOT NULL,
  observed_at TEXT NOT NULL,
  continuity TEXT NOT NULL,
  reason TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  PRIMARY KEY (server_id, ip),
  FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE
)`},
	{name: "ip_traffic_history", ddl: `CREATE TABLE IF NOT EXISTS ip_traffic_history (
  server_id TEXT NOT NULL,
  ip TEXT NOT NULL,
  family TEXT NOT NULL,
  rx_bytes TEXT NOT NULL,
  tx_bytes TEXT NOT NULL,
  rx_packets TEXT NOT NULL,
  tx_packets TEXT NOT NULL,
  rx_bps REAL NOT NULL DEFAULT 0,
  tx_bps REAL NOT NULL DEFAULT 0,
  generation TEXT NOT NULL,
  observed_at TEXT NOT NULL,
  continuity TEXT NOT NULL,
  reason TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  PRIMARY KEY (server_id, observed_at, ip),
  FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE
)`},
	{name: "ip_traffic_snapshot_cursors", ddl: `CREATE TABLE IF NOT EXISTS ip_traffic_snapshot_cursors (
  server_id TEXT PRIMARY KEY,
  observed_at TEXT NOT NULL,
  received_at TEXT NOT NULL,
  FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE
)`},
	// Best-effort country lookups for display. Kept apart from servers so a
	// failed or disabled lookup never touches identity rows or their revision.
	{name: "server_locations", ddl: `CREATE TABLE IF NOT EXISTS server_locations (
  server_id TEXT PRIMARY KEY,
  country_code TEXT NOT NULL DEFAULT '',
  lookup_ip TEXT NOT NULL DEFAULT '',
  peer_ip TEXT NOT NULL DEFAULT '',
  attempts INTEGER NOT NULL DEFAULT 0,
  next_attempt_at TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE
)`},
	// Nodes acting as a CONNECT relay for servers the hub cannot reach.
	{name: "relay_nodes", ddl: `CREATE TABLE IF NOT EXISTS relay_nodes (
  server_id TEXT PRIMARY KEY,
  port INTEGER NOT NULL,
  updated_at TEXT NOT NULL,
  FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE
)`},
	// Operator-chosen labels for filtering servers.
	{name: "server_tags", ddl: `CREATE TABLE IF NOT EXISTS server_tags (
  server_id TEXT NOT NULL,
  tag TEXT NOT NULL,
  PRIMARY KEY (server_id, tag),
  FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE
)`},
	// Owner-configured alert notification destinations. Secrets, headers and
	// the destination URL live only in the encrypted secret_blob; config_json
	// holds the non-secret delivery options.
	{name: "alert_destinations", ddl: `CREATE TABLE IF NOT EXISTS alert_destinations (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  config_json TEXT NOT NULL,
  secret_blob BLOB NOT NULL DEFAULT x'',
  enabled INTEGER NOT NULL DEFAULT 1,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  last_attempt_at TEXT NOT NULL DEFAULT '',
  last_ok INTEGER NOT NULL DEFAULT 0,
  last_status TEXT NOT NULL DEFAULT '',
  last_error TEXT NOT NULL DEFAULT ''
)`},
	// Relay credentials. Only the password hash is stored; the plaintext lives
	// in the target node's configuration (node grants) or in memory for the
	// length of one installation (install grants).
	{name: "relay_grants", ddl: `CREATE TABLE IF NOT EXISTS relay_grants (
  relay_server_id TEXT NOT NULL,
  username TEXT NOT NULL,
  password_sha256 TEXT NOT NULL,
  destinations_json TEXT NOT NULL,
  expires_at TEXT NOT NULL DEFAULT '',
  target_server_id TEXT,
  created_at TEXT NOT NULL,
  PRIMARY KEY (relay_server_id, username),
  FOREIGN KEY (relay_server_id) REFERENCES relay_nodes(server_id) ON DELETE CASCADE,
  FOREIGN KEY (target_server_id) REFERENCES servers(id) ON DELETE CASCADE
)`},
	{name: "fleet_traffic_settings", ddl: `CREATE TABLE IF NOT EXISTS fleet_traffic_settings (
  singleton INTEGER PRIMARY KEY CHECK(singleton=1),
  next_hour TEXT NOT NULL
)`},
	{name: "fleet_traffic_hours", ddl: `CREATE TABLE IF NOT EXISTS fleet_traffic_hours (
  bucket_start TEXT PRIMARY KEY,
  download_bytes TEXT,
  upload_bytes TEXT,
  download_servers INTEGER NOT NULL,
  upload_servers INTEGER NOT NULL,
  server_count INTEGER NOT NULL
)`},
	{name: "fleet_traffic_tag_hours", ddl: `CREATE TABLE IF NOT EXISTS fleet_traffic_tag_hours (
  bucket_start TEXT NOT NULL,
  tag TEXT NOT NULL,
  download_bytes TEXT,
  upload_bytes TEXT,
  download_servers INTEGER NOT NULL,
  upload_servers INTEGER NOT NULL,
  server_count INTEGER NOT NULL,
  PRIMARY KEY (tag, bucket_start)
)`},
	{name: "fleet_traffic_five_minutes", ddl: `CREATE TABLE IF NOT EXISTS fleet_traffic_five_minutes (
  tag TEXT NOT NULL,
  bucket_start TEXT NOT NULL,
  download_bytes TEXT,
  upload_bytes TEXT,
  download_servers INTEGER NOT NULL,
  upload_servers INTEGER NOT NULL,
  server_count INTEGER NOT NULL,
  PRIMARY KEY (tag, bucket_start)
)`},
	// Five-minute fleet totals kept for 7 days, built from per-server rollups.
	// tag '' is the whole fleet; bucket_seconds is always 300.
	{name: "fleet_traffic_mid", ddl: `CREATE TABLE IF NOT EXISTS fleet_traffic_mid (
  tag TEXT NOT NULL,
  bucket_start TEXT NOT NULL,
  download_bytes TEXT,
  upload_bytes TEXT,
  download_servers INTEGER NOT NULL,
  upload_servers INTEGER NOT NULL,
  server_count INTEGER NOT NULL,
  bucket_seconds INTEGER NOT NULL DEFAULT 300,
  PRIMARY KEY (tag, bucket_start)
)`},
}

var additiveColumns = []additiveColumn{
	{table: "fleet_traffic_settings", column: "next_five_minutes", ddl: `ALTER TABLE fleet_traffic_settings ADD COLUMN next_five_minutes TEXT NOT NULL DEFAULT ''`},
	// Length of new fine-resolution fleet traffic buckets, in seconds (60 or 300).
	{table: "fleet_traffic_settings", column: "fine_seconds", ddl: `ALTER TABLE fleet_traffic_settings ADD COLUMN fine_seconds INTEGER NOT NULL DEFAULT 300`},
	// Next five-minute bucket of the 7-day tier; '' until the first capture backfills it.
	{table: "fleet_traffic_settings", column: "next_mid", ddl: `ALTER TABLE fleet_traffic_settings ADD COLUMN next_mid TEXT NOT NULL DEFAULT ''`},
	{table: "fleet_traffic_five_minutes", column: "bucket_seconds", ddl: `ALTER TABLE fleet_traffic_five_minutes ADD COLUMN bucket_seconds INTEGER NOT NULL DEFAULT 300`},
	// Days after which relay access a node no longer uses is removed; 0 keeps it.
	{table: "storage_settings", column: "relay_cleanup_days", ddl: `ALTER TABLE storage_settings ADD COLUMN relay_cleanup_days INTEGER NOT NULL DEFAULT 30`},
	// Lifetime of one-line join commands and pairing tokens in hours (default: 24 = 1 day).
	{table: "storage_settings", column: "join_command_expiry_hours", ddl: `ALTER TABLE storage_settings ADD COLUMN join_command_expiry_hours INTEGER NOT NULL DEFAULT 24`},
	{table: "storage_settings", column: "max_open_join_commands", ddl: `ALTER TABLE storage_settings ADD COLUMN max_open_join_commands INTEGER`},
	{table: "storage_settings", column: "max_open_join_links", ddl: `ALTER TABLE storage_settings ADD COLUMN max_open_join_links INTEGER`},
	{table: "storage_settings", column: "offline_node_cleanup_hours", ddl: `ALTER TABLE storage_settings ADD COLUMN offline_node_cleanup_hours INTEGER NOT NULL DEFAULT 0`},
	// When a node was last seen connecting through the relay.
	// Addresses the node reports on its own interfaces, separated by U+001F.
	{table: "server_locations", column: "addresses", ddl: `ALTER TABLE server_locations ADD COLUMN addresses TEXT NOT NULL DEFAULT ''`},
	{table: "relay_grants", column: "last_used_at", ddl: `ALTER TABLE relay_grants ADD COLUMN last_used_at TEXT NOT NULL DEFAULT ''`},
}

// Storage eviction walks the oldest rows across every server. The scoped
// read indexes start with server_id and cannot satisfy this global ordering.
// SQLite includes rowid in these indexes, also covering the eviction tie-break.
var additiveIndexes = []additiveIndex{
	{name: "ip_traffic_history_retention", ddl: `CREATE INDEX IF NOT EXISTS ip_traffic_history_retention ON ip_traffic_history(observed_at)`},
	{name: "fleet_traffic_five_minutes_retention", ddl: `CREATE INDEX IF NOT EXISTS fleet_traffic_five_minutes_retention ON fleet_traffic_five_minutes(bucket_start)`},
	{name: "fleet_traffic_mid_retention", ddl: `CREATE INDEX IF NOT EXISTS fleet_traffic_mid_retention ON fleet_traffic_mid(bucket_start)`},
	{name: "fleet_traffic_tag_hours_retention", ddl: `CREATE INDEX IF NOT EXISTS fleet_traffic_tag_hours_retention ON fleet_traffic_tag_hours(bucket_start)`},
	{name: "metric_samples_retention", ddl: `CREATE INDEX IF NOT EXISTS metric_samples_retention ON metric_samples(observed_at)`},
	{name: "metric_rollups_retention", ddl: `CREATE INDEX IF NOT EXISTS metric_rollups_retention ON metric_rollups(bucket_start)`},
	{name: "log_entries_retention", ddl: `CREATE INDEX IF NOT EXISTS log_entries_retention ON log_entries(timestamp)`},
	// Cascades must locate only the deleted server's rows, including rule history.
	{name: "alert_history_server", ddl: `CREATE INDEX IF NOT EXISTS alert_history_server ON alert_history(server_id)`},
	{name: "alert_history_alert", ddl: `CREATE INDEX IF NOT EXISTS alert_history_alert ON alert_history(alert_id)`},
	{name: "server_authority_transitions_server", ddl: `CREATE INDEX IF NOT EXISTS server_authority_transitions_server ON server_authority_transitions(server_id)`},
	{name: "relay_grants_target", ddl: `CREATE INDEX IF NOT EXISTS relay_grants_target ON relay_grants(target_server_id)`},
	// Every connected node polls for its queued actions each second. Without
	// this, the poll walks every unexpired job of every node.
	{name: "jobs_target_state", ddl: `CREATE INDEX IF NOT EXISTS jobs_target_state ON jobs(target_server_id, state)`},
}

// applyAdditiveSchema brings any database up to the additive layout in one
// transaction. It only inspects sqlite_master and table_info when nothing is
// missing, so it is cheap on every start.
func (s *Store) applyAdditiveSchema(ctx context.Context) error {
	return s.retryStartupSQLite(ctx, func(ctx context.Context) error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		for _, table := range additiveTables {
			if _, err := tx.ExecContext(ctx, table.ddl); err != nil {
				return fmt.Errorf("create table %s: %w", table.name, err)
			}
		}
		for _, column := range additiveColumns {
			var present int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info(?) WHERE name=?`, column.table, column.column).Scan(&present); err != nil {
				return fmt.Errorf("inspect %s.%s: %w", column.table, column.column, err)
			}
			if present > 0 {
				continue
			}
			if _, err := tx.ExecContext(ctx, column.ddl); err != nil {
				return fmt.Errorf("add column %s.%s: %w", column.table, column.column, err)
			}
			if column.backfill != "" {
				if _, err := tx.ExecContext(ctx, column.backfill); err != nil {
					return fmt.Errorf("backfill %s.%s: %w", column.table, column.column, err)
				}
			}
		}
		for _, index := range additiveIndexes {
			if _, err := tx.ExecContext(ctx, index.ddl); err != nil {
				return fmt.Errorf("create index %s: %w", index.name, err)
			}
		}
		return tx.Commit()
	})
}
