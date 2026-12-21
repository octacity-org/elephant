package zova

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	native "github.com/ata-sesli/zova/bindings/go"

	"elephant/internal/model"
	"elephant/internal/storage"
)

// testdata/format11.zova was written by Elephant 0.3.0 (Zova 1.0.0-rc.2,
// storage format 11) for the repository identity github.com/test/format11:
// one decision, one task implementing it with a file link, and one checkpoint.
const format11Fixture = "testdata/format11.zova"

func copyFormat11(t *testing.T) (string, []byte) {
	t.Helper()
	original, err := os.ReadFile(format11Fixture)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "elephant.zova")
	if err = os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	info, err := native.ProbeFormat(path)
	if err != nil || info.Compatibility != native.FormatMigratable || info.FormatVersion != 11 {
		t.Fatalf("fixture probe = %+v %v, want migratable format 11", info, err)
	}
	return path, original
}

// dirNames lists a directory. Migration leaves <db>.lock in place, since a
// lock file is never removed.
func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestOpenMigratesOlderFormatAndKeepsBackup(t *testing.T) {
	path, original := copyFormat11(t)
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open format 11: %v", err)
	}
	err = s.Transact(context.Background(), func(tx storage.Tx) error {
		p, err := tx.Project("github.com/test/format11")
		if err != nil {
			return err
		}
		entries, err := tx.List(p, model.Filter{Limit: 10})
		if err != nil {
			return err
		}
		if len(entries) != 2 {
			t.Errorf("entries = %d, want 2", len(entries))
		}
		for _, e := range entries {
			if e.Kind != model.Task {
				continue
			}
			links, err := tx.Relations(model.EntryNode(p, e.ID))
			if err != nil {
				return err
			}
			if len(links) != 2 {
				t.Errorf("task relations = %+v, want implements and file link", links)
			}
		}
		checkpoints, err := tx.ListCheckpoints(p, 10, 0)
		if err != nil {
			return err
		}
		if len(checkpoints) != 1 || checkpoints[0].Summary != "Format 11 checkpoint" {
			t.Errorf("checkpoints = %+v", checkpoints)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}

	info, err := native.ProbeFormat(path)
	if err != nil || info.Compatibility != native.FormatCurrent {
		t.Fatalf("migrated probe = %+v %v, want current", info, err)
	}
	backups, err := filepath.Glob(filepath.Join(filepath.Dir(path), "elephant.format-11-backup-*.zova"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("backups = %v %v, want one", backups, err)
	}
	kept, err := os.ReadFile(backups[0])
	if err != nil || !bytes.Equal(kept, original) {
		t.Fatalf("backup differs from the original database: %v", err)
	}
	if names := dirNames(t, filepath.Dir(path)); len(names) != 3 {
		t.Fatalf("directory after migration = %v, want only the database, its backup and its lock file", names)
	}

	again, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	again.Close()
	if names := dirNames(t, filepath.Dir(path)); len(names) != 3 {
		t.Fatalf("reopen changed the directory: %v", names)
	}
}

func TestConcurrentOpensMigrateOnce(t *testing.T) {
	path, _ := copyFormat11(t)
	var wg sync.WaitGroup
	errs := make([]error, 6)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s, err := Open(path)
			if err == nil {
				err = s.Close()
			}
			errs[i] = err
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("opener %d: %v", i, err)
		}
	}
	backups, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "elephant.format-11-backup-*.zova"))
	if len(backups) != 1 {
		t.Fatalf("backups = %v, want exactly one migration", backups)
	}
	if names := dirNames(t, filepath.Dir(path)); len(names) != 3 {
		t.Fatalf("directory after concurrent opens = %v", names)
	}
}

func TestMigrationRefusesWhileAnotherWriterHasSidecars(t *testing.T) {
	path, original := copyFormat11(t)
	if err := os.WriteFile(path+"-journal", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err == nil {
		t.Fatal("Open migrated while a journal sidecar existed")
	}
	current, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(current, original) {
		t.Fatalf("refused migration changed the database: %v", err)
	}
	if names := dirNames(t, filepath.Dir(path)); len(names) != 3 {
		t.Fatalf("refused migration left files behind: %v", names)
	}
}

func TestConcurrentOpensWaitForBusyDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "elephant.zova")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	for round := 0; round < 5; round++ {
		var wg sync.WaitGroup
		errs := make([]error, 8)
		for i := range errs {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				s, err := Open(path)
				if err == nil {
					err = s.Close()
				}
				errs[i] = err
			}(i)
		}
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d opener %d: %v", round, i, err)
			}
		}
	}
}

// A migration lock belongs to the process that holds it: however old the lock
// file looks, a waiter takes it only after the holder releases it.
func TestMigrationLockIsNotTakenFromALiveHolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "elephant.zova")
	unlock, err := lockDatabase(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	locks, _ := filepath.Glob(path + "*.lock")
	old := time.Now().Add(-time.Hour)
	for _, lock := range locks {
		if err := os.Chtimes(lock, old, old); err != nil {
			t.Fatal(err)
		}
	}
	acquired := make(chan func(), 1)
	go func() {
		next, err := lockDatabase(context.Background(), path, true)
		if err != nil {
			t.Error(err)
			next = func() {}
		}
		acquired <- next
	}()
	select {
	case next := <-acquired:
		next()
		unlock()
		t.Fatal("a waiter took the lock while its holder was alive")
	case <-time.After(500 * time.Millisecond):
	}
	unlock()
	select {
	case next := <-acquired:
		next()
	case <-time.After(10 * time.Second):
		t.Fatal("the waiter did not get the lock after it was released")
	}
}

// A migration replaces the database file, so it must wait for every process
// that has the file open: an older Elephant holds the lock until it exits,
// this one while it runs an operation.
func TestMigrationWaitsForOpenDatabase(t *testing.T) {
	wait := migrationLockWait
	migrationLockWait = 300 * time.Millisecond
	t.Cleanup(func() { migrationLockWait = wait })
	ctx := context.Background()
	path, original := copyFormat11(t)

	// Another process has the older database open.
	other, err := lockDatabase(ctx, path, false)
	if err != nil {
		t.Fatal(err)
	}
	if s, err := Open(path); !errors.Is(err, model.ErrMigration) {
		if err == nil {
			s.Close()
		}
		other()
		t.Fatalf("Open while another process has the database open = %v, want a refused migration", err)
	}
	if current, err := os.ReadFile(path); err != nil || !bytes.Equal(current, original) {
		t.Fatalf("refused migration changed the database: %v", err)
	}
	other()

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open after the other process closed: %v", err)
	}
	defer s.Close()
	err = s.Transact(ctx, func(storage.Tx) error {
		unlock, err := lockDatabase(ctx, path, true)
		if err == nil {
			unlock()
		}
		if !errors.Is(err, model.ErrMigration) {
			t.Errorf("migration lock during an operation = %v, want refused", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// An idle server must not block the migration of a newer Elephant.
	unlock, err := lockDatabase(ctx, path, true)
	if err != nil {
		t.Fatalf("migration lock while a store is idle: %v", err)
	}
	unlock()
}

// A long-running server keeps working on the database another process put at
// its path, and says to restart once a newer Elephant upgraded it.
func TestIdleStoreFollowsReplacedDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "elephant.zova")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	replacement := filepath.Join(t.TempDir(), "elephant.zova")
	other, err := Open(replacement)
	if err != nil {
		t.Fatal(err)
	}
	want, err := storeIdentity(other)
	if err != nil {
		t.Fatal(err)
	}
	other.Close()
	if err = os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	if got, err := storeIdentity(s); err != nil || got != want {
		t.Fatalf("identity after replacement = %q, %v; want %q", got, err, want)
	}

	for _, change := range []string{
		"UPDATE elephant_meta SET value='6' WHERE key='schema_version'",
		"UPDATE _zova_meta SET value='9999' WHERE key='format_version'",
	} {
		db, err := native.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if err = db.Exec(change); err != nil {
			t.Fatal(err)
		}
		db.Close()
		if _, err = storeIdentity(s); !errors.Is(err, model.ErrOutdated) {
			t.Fatalf("operation after %q = %v, want ErrOutdated", change, err)
		}
		if _, err = PendingMigration(path); !errors.Is(err, model.ErrOutdated) {
			t.Fatalf("PendingMigration after %q = %v, want ErrOutdated", change, err)
		}
	}
	if err = s.Backup(filepath.Join(t.TempDir(), "backup.zova")); !errors.Is(err, model.ErrOutdated) {
		t.Fatalf("backup = %v, want ErrOutdated", err)
	}
}

// PendingMigration reports what Open would migrate without changing the file.
func TestPendingMigrationReadsWithoutWriting(t *testing.T) {
	path, original := copyFormat11(t)
	if got, err := PendingMigration(path); err != nil || !strings.Contains(got, "format 11") {
		t.Fatalf("format 11 = %q, %v", got, err)
	}
	if current, _ := os.ReadFile(path); !bytes.Equal(current, original) {
		t.Fatal("PendingMigration changed an older-format database")
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if got, err := PendingMigration(path); err != nil || got != "" {
		t.Fatalf("current database = %q, %v", got, err)
	}
	db, err := native.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Exec("UPDATE elephant_meta SET value='4' WHERE key='schema_version'"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	before, _ := os.ReadFile(path)
	if got, err := PendingMigration(path); err != nil || !strings.Contains(got, "schema version 4") {
		t.Fatalf("schema 4 = %q, %v", got, err)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(after, before) {
		t.Fatal("PendingMigration changed a database with an older schema")
	}
}
