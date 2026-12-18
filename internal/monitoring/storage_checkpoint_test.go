package monitoring

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openDiskStoreForWAL(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "payesh.db")
	store, err := OpenStore(context.Background(), path, StoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if _, err := store.db.Exec(`CREATE TABLE wal_probe(id INTEGER PRIMARY KEY, payload TEXT)`); err != nil {
		t.Fatal(err)
	}
	return store, path
}

func writeWALProbeRows(t *testing.T, store *Store, count int) {
	t.Helper()
	payload := strings.Repeat("x", 2048)
	for i := 0; i < count; i++ {
		if _, err := store.db.Exec(`INSERT INTO wal_probe(payload) VALUES (?)`, payload); err != nil {
			t.Fatal(err)
		}
	}
}

func walSize(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path + "-wal")
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatal(err)
	}
	return info.Size()
}

func TestCheckpointForStorageAdvancesWALUnderConcurrentReader(t *testing.T) {
	store, path := openDiskStoreForWAL(t)
	ctx := context.Background()
	writeWALProbeRows(t, store, 50)

	// An open read transaction pins its snapshot, so TRUNCATE cannot finish.
	tx, err := store.readDB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM wal_probe`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	writeWALProbeRows(t, store, 200)

	reclaimed, err := store.checkpointForStorage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if reclaimed {
		t.Fatal("checkpoint reported a full reclaim while a reader pins the WAL")
	}
	// The pinned reader still sees its snapshot, and PASSIVE advanced frames
	// the reader does not need so later checkpoints start from there.
	var busy, frames, checkpointed int
	if err := store.db.QueryRow(`PRAGMA wal_checkpoint(PASSIVE)`).Scan(&busy, &frames, &checkpointed); err != nil {
		t.Fatal(err)
	}
	if checkpointed == 0 {
		t.Fatalf("no WAL frames were checkpointed (frames=%d)", frames)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	reclaimed, err = store.checkpointForStorage(ctx)
	if err != nil || !reclaimed {
		t.Fatalf("reclaimed=%v err=%v after the reader closed", reclaimed, err)
	}
	if size := walSize(t, path); size != 0 {
		t.Fatalf("wal size = %d, want 0 after TRUNCATE", size)
	}
	// The normal write policy must be restored.
	var timeout int
	if err := store.db.QueryRow(`PRAGMA busy_timeout`).Scan(&timeout); err != nil {
		t.Fatal(err)
	}
	if timeout == 0 {
		t.Fatal("busy_timeout was not restored")
	}
}

func TestCheckpointForStorageBoundsWALWithContinuousReaders(t *testing.T) {
	store, path := openDiskStoreForWAL(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			var n int
			_ = store.readDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM wal_probe`).Scan(&n)
		}
	}()
	for i := 0; i < 20; i++ {
		writeWALProbeRows(t, store, 25)
		if _, err := store.checkpointForStorage(ctx); err != nil {
			t.Fatal(err)
		}
	}
	cancel()
	<-done
	if reclaimed, err := store.checkpointForStorage(context.Background()); err != nil || !reclaimed {
		t.Fatalf("reclaimed=%v err=%v once readers stopped", reclaimed, err)
	}
	if size := walSize(t, path); size != 0 {
		t.Fatalf("wal size = %d, want 0", size)
	}
}

func TestReaderPoolReadAfterWriteVisibility(t *testing.T) {
	store, _ := openDiskStoreForWAL(t)
	if store.reader == nil {
		t.Fatal("expected a separate reader pool for a disk store")
	}
	if got := store.reader.Stats().MaxOpenConnections; got != readerConnections {
		t.Fatalf("max reader connections = %d", got)
	}
	// Fill the pool so every pooled connection has served a query.
	for i := 0; i < readerConnections; i++ {
		var n int
		if err := store.readDB().QueryRow(`SELECT COUNT(*) FROM wal_probe`).Scan(&n); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 100; i++ {
		if _, err := store.db.Exec(`INSERT INTO wal_probe(id,payload) VALUES (?,?)`, i, "v"); err != nil {
			t.Fatal(err)
		}
		var payload string
		if err := store.readDB().QueryRow(`SELECT payload FROM wal_probe WHERE id=?`, i).Scan(&payload); err != nil {
			t.Fatalf("row %d not visible right after commit: %v", i, err)
		}
	}
}

func TestReaderPoolRecyclesConnections(t *testing.T) {
	store, _ := openDiskStoreForWAL(t)
	if readerConnMaxLifetime <= 0 || readerConnMaxLifetime > 5*time.Minute {
		t.Fatalf("reader lifetime %v must be bounded", readerConnMaxLifetime)
	}
	store.reader.SetConnMaxLifetime(20 * time.Millisecond)
	var n int
	if err := store.readDB().QueryRow(`SELECT COUNT(*) FROM wal_probe`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	time.Sleep(60 * time.Millisecond)
	if err := store.readDB().QueryRow(`SELECT COUNT(*) FROM wal_probe`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if closed := store.reader.Stats().MaxLifetimeClosed; closed == 0 {
		t.Fatal("expired reader connection was not recycled")
	}
}
