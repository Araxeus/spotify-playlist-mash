package db

import (
	"path/filepath"
	"testing"
)

func TestMashLifecycleAndRebuildFlag(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer d.Close()

	m, err := d.CreateMash(MashInput{
		Name:                      "metal-rap",
		TargetPlaylistID:          "target1",
		TargetPlaylistName:        "metal-rap",
		SyncIntervalSec:           300,
		DedupeMode:                "earliest",
		AutoRebuildOnSourceChange: true,
		Enabled:                   true,
		Sources: []MashSourceInput{
			{SourcePlaylistID: "src1", SourcePlaylistName: "metal"},
			{SourcePlaylistID: "src2", SourcePlaylistName: "rap"},
		},
	})
	if err != nil {
		t.Fatalf("create mash: %v", err)
	}
	if !m.RebuildNeeded {
		t.Fatal("expected new mash to have RebuildNeeded = true")
	}

	if err := d.UpdateSourceSnapshot(m.ID, "src1", "snap1", 10); err != nil {
		t.Fatalf("update snapshot: %v", err)
	}
	if err := d.MarkSyncSuccess(m.ID, 20); err != nil {
		t.Fatalf("update sync state: %v", err)
	}

	// Updating only interval should preserve snapshot and not trigger rebuild.
	updated, err := d.UpdateMash(m.ID, MashInput{
		Name:                      "metal-rap",
		TargetPlaylistID:          "target1",
		TargetPlaylistName:        "metal-rap",
		SyncIntervalSec:           600,
		DedupeMode:                "earliest",
		AutoRebuildOnSourceChange: true,
		Enabled:                   true,
		Sources: []MashSourceInput{
			{SourcePlaylistID: "src1", SourcePlaylistName: "metal"},
			{SourcePlaylistID: "src2", SourcePlaylistName: "rap"},
		},
	})
	if err != nil {
		t.Fatalf("update mash: %v", err)
	}
	if updated.RebuildNeeded {
		t.Fatal("expected RebuildNeeded = false when sources unchanged")
	}
	if updated.Sources[0].LastSnapshotID != "snap1" {
		t.Fatalf("expected preserved snapshot snap1, got %q", updated.Sources[0].LastSnapshotID)
	}

	// Adding a third source with AutoRebuildOnSourceChange should set RebuildNeeded = true.
	updated2, err := d.UpdateMash(m.ID, MashInput{
		Name:                      "metal-rap-rock",
		TargetPlaylistID:          "target1",
		TargetPlaylistName:        "metal-rap",
		SyncIntervalSec:           600,
		DedupeMode:                "earliest",
		AutoRebuildOnSourceChange: true,
		Enabled:                   true,
		Sources: []MashSourceInput{
			{SourcePlaylistID: "src1", SourcePlaylistName: "metal"},
			{SourcePlaylistID: "src2", SourcePlaylistName: "rap"},
			{SourcePlaylistID: "src3", SourcePlaylistName: "rock"},
		},
	})
	if err != nil {
		t.Fatalf("update mash 2: %v", err)
	}
	if !updated2.RebuildNeeded {
		t.Fatal("expected RebuildNeeded = true when source added")
	}
}

func TestBackupAndRestore(t *testing.T) {
	dir := t.TempDir()
	src, err := Open(filepath.Join(dir, "src.db"))
	if err != nil {
		t.Fatalf("open src: %v", err)
	}
	defer src.Close()

	if err := src.SetSetting("spotify_user_id", "user123"); err != nil {
		t.Fatal(err)
	}
	if _, err := src.CreateMash(MashInput{
		Name:               "test-mash",
		TargetPlaylistID:   "tgt",
		TargetPlaylistName: "test-mash",
		SyncIntervalSec:    300,
		DedupeMode:         "earliest",
		Enabled:            true,
		Sources:            []MashSourceInput{{SourcePlaylistID: "s1", SourcePlaylistName: "S1"}},
	}); err != nil {
		t.Fatal(err)
	}

	backupPath := filepath.Join(dir, "backup.db")
	if err := src.BackupToFile(backupPath); err != nil {
		t.Fatalf("backup: %v", err)
	}

	dst, err := Open(filepath.Join(dir, "dst.db"))
	if err != nil {
		t.Fatalf("open dst: %v", err)
	}
	defer dst.Close()

	if err := dst.RestoreFromFile(backupPath); err != nil {
		t.Fatalf("restore: %v", err)
	}

	uid, err := dst.GetSetting("spotify_user_id")
	if err != nil || uid != "user123" {
		t.Fatalf("expected user123, got %q (%v)", uid, err)
	}
	mashes, err := dst.ListMashes()
	if err != nil || len(mashes) != 1 || mashes[0].Name != "test-mash" {
		t.Fatalf("expected restored mash, got %+v (%v)", mashes, err)
	}
}

func TestMigrationMovesCachesOutOfSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"playlists_cache_json": `[{"id":"p1"}]`,
		"playlists_cache_at":   "2026-01-01T00:00:00Z",
		"album_added_at:abc":   "2026-01-01T00:00:00Z",
	} {
		if err := d.SetSetting(k, v); err != nil {
			t.Fatal(err)
		}
	}
	d.Close()

	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, k := range []string{"playlists_cache_json", "playlists_cache_at", "album_added_at:abc"} {
		if v, _ := d.GetSetting(k); v != "" {
			t.Errorf("setting %q still present", k)
		}
	}
	if v, _, _ := d.GetCache("library"); v != `[{"id":"p1"}]` {
		t.Errorf("library cache = %q", v)
	}
}

func TestSyncLogsArePruned(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	m, err := d.CreateMash(MashInput{Name: "m", TargetPlaylistID: "t", SyncIntervalSec: 300, DedupeMode: "earliest", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < syncLogsPerMash+25; i++ {
		if err := d.AddSyncLog(m.ID, "sync", 0, 0, 0, "ok", "x"); err != nil {
			t.Fatal(err)
		}
	}
	logs, err := d.ListSyncLogs(m.ID, 1000)
	if err != nil || len(logs) != syncLogsPerMash {
		t.Fatalf("got %d logs (%v), want %d", len(logs), err, syncLogsPerMash)
	}
}

func TestFailCountLifecycle(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	m, err := d.CreateMash(MashInput{Name: "m", TargetPlaylistID: "t", SyncIntervalSec: 300, DedupeMode: "earliest", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := d.MarkSyncFailure(m.ID, true, "boom", true); n != 1 {
		t.Fatalf("fail count = %d", n)
	}
	if n, _ := d.MarkSyncFailure(m.ID, true, "paused", false); n != 1 {
		t.Fatalf("paused should not count, got %d", n)
	}
	if n, _ := d.MarkSyncFailure(m.ID, true, "boom", true); n != 2 {
		t.Fatalf("fail count = %d", n)
	}
	if err := d.MarkSyncSuccess(m.ID, 3); err != nil {
		t.Fatal(err)
	}
	got, _ := d.GetMash(m.ID)
	if got.FailCount != 0 || got.LastError != "" || got.RebuildNeeded || got.TrackCount != 3 {
		t.Fatalf("after success: %+v", got)
	}
}
