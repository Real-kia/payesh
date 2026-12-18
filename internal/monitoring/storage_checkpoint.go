package monitoring

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// checkpointForStorage reclaims journal space before pressure deletes history.
// A reader can pin a WAL snapshot indefinitely. Waiting for it with SQLite's
// normal write timeout blocks the single writer, and deleting more rows only
// grows that pinned journal. Advance the WAL with a non-blocking PASSIVE
// checkpoint, then truncate it when no reader remains, and report contention
// immediately instead of waiting.
func (s *Store) checkpointForStorage(ctx context.Context) (reclaimed bool, err error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Close()
	var timeout int
	if err := conn.QueryRowContext(ctx, `PRAGMA busy_timeout`).Scan(&timeout); err != nil {
		return false, err
	}
	if _, err := conn.ExecContext(ctx, `PRAGMA busy_timeout=0`); err != nil {
		return false, err
	}
	defer func() {
		// The caller may cancel during checkpointing. Always restore the normal
		// write policy before this pooled connection is used by another caller.
		restoreCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_, restoreErr := conn.ExecContext(restoreCtx, fmt.Sprintf("PRAGMA busy_timeout=%d", timeout))
		err = errors.Join(err, restoreErr)
	}()
	var busy, frames, checkpointed int
	// PASSIVE never blocks and advances the WAL as far as readers allow, so
	// frames keep being copied even while a reader is active.
	if err := conn.QueryRowContext(ctx, `PRAGMA wal_checkpoint(PASSIVE)`).Scan(&busy, &frames, &checkpointed); err != nil {
		if IsBusyError(err) {
			return false, nil
		}
		return false, err
	}
	if frames == checkpointed {
		// Everything is in the database file. Try to reset the log; TRUNCATE
		// reports busy instead of waiting when a reader still blocks it.
		if err := conn.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &frames, &checkpointed); err != nil {
			if IsBusyError(err) {
				return false, nil
			}
			return false, err
		}
		return busy == 0, nil
	}
	return false, nil
}
