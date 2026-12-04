package db

import (
	"database/sql"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const DefaultDescriptionTemplate = "Auto-mashed from: {sources} • {count} tracks • Synced {date}"

// syncLogsPerMash caps how many sync log rows are kept for each mash.
const syncLogsPerMash = 200

type DB struct {
	sql *sql.DB
}

type Mash struct {
	ID                        int64        `json:"id"`
	Name                      string       `json:"name"`
	TargetPlaylistID          string       `json:"targetPlaylistId"`
	TargetPlaylistName        string       `json:"targetPlaylistName"`
	SyncIntervalSec           int          `json:"syncIntervalSec"`
	DedupeMode                string       `json:"dedupeMode"`
	SortOrder                 string       `json:"sortOrder"`
	MaxAgeDays                int          `json:"maxAgeDays"`
	StrictAddedOrder          bool         `json:"strictAddedOrder"`
	AutoRebuildOnSourceChange bool         `json:"autoRebuildOnSourceChange"`
	UpdateDescription         bool         `json:"updateDescription"`
	DescriptionTemplate       string       `json:"descriptionTemplate"`
	RebuildNeeded             bool         `json:"rebuildNeeded"`
	Enabled                   bool         `json:"enabled"`
	LastSyncedAt              *time.Time   `json:"lastSyncedAt"`
	LastError                 string       `json:"lastError"`
	FailCount                 int          `json:"failCount"`
	TrackCount                int          `json:"trackCount"`
	CreatedAt                 time.Time    `json:"createdAt"`
	UpdatedAt                 time.Time    `json:"updatedAt"`
	Sources                   []MashSource `json:"sources"`
}

type MashSource struct {
	ID                 int64  `json:"id"`
	MashID             int64  `json:"mashId"`
	SourcePlaylistID   string `json:"sourcePlaylistId"`
	SourcePlaylistName string `json:"sourcePlaylistName"`
	LastSnapshotID     string `json:"lastSnapshotId"`
	TrackCount         int    `json:"trackCount"`
}

type MashTrack struct {
	MashID           int64  `json:"mashId"`
	TrackURI         string `json:"trackUri"`
	TrackName        string `json:"trackName"`
	ArtistName       string `json:"artistName"`
	OriginalAddedAt  string `json:"originalAddedAt"`
	SourcePlaylistID string `json:"sourcePlaylistId"`
	Position         int    `json:"position"`
}

type SyncLog struct {
	ID                int64     `json:"id"`
	MashID            int64     `json:"mashId"`
	Action            string    `json:"action"`
	AddedCount        int       `json:"addedCount"`
	RemovedCount      int       `json:"removedCount"`
	SkippedLocalCount int       `json:"skippedLocalCount"`
	Status            string    `json:"status"`
	Message           string    `json:"message"`
	CreatedAt         time.Time `json:"createdAt"`
}

func Open(path string) (*DB, error) {
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	conn.SetMaxOpenConns(1)
	if _, err := conn.Exec(`PRAGMA journal_mode=WAL; PRAGMA foreign_keys=ON; PRAGMA busy_timeout=5000;`); err != nil {
		conn.Close()
		return nil, fmt.Errorf("configure sqlite pragmas: %w", err)
	}
	d := &DB{sql: conn}
	if err := d.migrate(); err != nil {
		conn.Close()
		return nil, fmt.Errorf("migrate sqlite: %w", err)
	}
	return d, nil
}

func (d *DB) Close() error {
	return d.sql.Close()
}

func (d *DB) migrate() error {
	const schema = `
CREATE TABLE IF NOT EXISTS settings (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS mashes (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL,
	target_playlist_id TEXT NOT NULL,
	target_playlist_name TEXT NOT NULL,
	sync_interval_sec INTEGER NOT NULL DEFAULT 300,
	dedupe_mode TEXT NOT NULL DEFAULT 'earliest',
	strict_added_order INTEGER NOT NULL DEFAULT 0,
	auto_rebuild_on_source_change INTEGER NOT NULL DEFAULT 1,
	rebuild_needed INTEGER NOT NULL DEFAULT 1,
	enabled INTEGER NOT NULL DEFAULT 1,
	last_synced_at DATETIME,
	last_error TEXT NOT NULL DEFAULT '',
	track_count INTEGER NOT NULL DEFAULT 0,
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS mash_sources (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	mash_id INTEGER NOT NULL REFERENCES mashes(id) ON DELETE CASCADE,
	source_playlist_id TEXT NOT NULL,
	source_playlist_name TEXT NOT NULL,
	last_snapshot_id TEXT NOT NULL DEFAULT '',
	track_count INTEGER NOT NULL DEFAULT 0,
	UNIQUE(mash_id, source_playlist_id)
);

CREATE TABLE IF NOT EXISTS mash_tracks (
	mash_id INTEGER NOT NULL REFERENCES mashes(id) ON DELETE CASCADE,
	track_uri TEXT NOT NULL,
	track_name TEXT NOT NULL DEFAULT '',
	artist_name TEXT NOT NULL DEFAULT '',
	original_added_at TEXT NOT NULL,
	source_playlist_id TEXT NOT NULL,
	position INTEGER NOT NULL,
	PRIMARY KEY (mash_id, track_uri)
);

CREATE TABLE IF NOT EXISTS sync_logs (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	mash_id INTEGER NOT NULL REFERENCES mashes(id) ON DELETE CASCADE,
	action TEXT NOT NULL,
	added_count INTEGER NOT NULL DEFAULT 0,
	removed_count INTEGER NOT NULL DEFAULT 0,
	skipped_local_count INTEGER NOT NULL DEFAULT 0,
	status TEXT NOT NULL,
	message TEXT NOT NULL DEFAULT '',
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS source_playlist_cache (
	playlist_id TEXT PRIMARY KEY,
	snapshot_id TEXT NOT NULL,
	tracks_json TEXT NOT NULL,
	skipped_local INTEGER NOT NULL DEFAULT 0,
	updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS cache (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL,
	updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS api_calls (
	ts INTEGER NOT NULL,
	mash_id INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_sync_logs_mash_created ON sync_logs(mash_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_api_calls_ts ON api_calls(ts);
`
	if _, err := d.sql.Exec(schema); err != nil {
		return err
	}
	alters := []string{
		`ALTER TABLE mashes ADD COLUMN sort_order TEXT NOT NULL DEFAULT 'oldest_first'`,
		`ALTER TABLE mashes ADD COLUMN max_age_days INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE mashes ADD COLUMN update_description INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE mashes ADD COLUMN description_template TEXT NOT NULL DEFAULT '` + DefaultDescriptionTemplate + `'`,
		`ALTER TABLE mashes ADD COLUMN fail_count INTEGER NOT NULL DEFAULT 0`,
	}
	for _, stmt := range alters {
		if _, err := d.sql.Exec(stmt); err != nil && !strings.Contains(err.Error(), "duplicate column name") {
			return err
		}
	}

	// Caches used to live in the settings table. The old library cache moves over
	// marked stale, so it still serves as a fallback while Spotify is paused.
	cleanup := []string{
		`INSERT OR IGNORE INTO cache (key, value, updated_at)
			SELECT 'library', value, '2000-01-01 00:00:00' FROM settings WHERE key = 'playlists_cache_json'`,
		`DELETE FROM settings WHERE key LIKE 'album_added_at:%'`,
		`DELETE FROM settings WHERE key IN ('playlists_cache_json', 'playlists_cache_at')`,
	}
	for _, stmt := range cleanup {
		if _, err := d.sql.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

func (d *DB) BackupToFile(destPath string) error {
	_, err := d.sql.Exec(`VACUUM INTO ?`, destPath)
	return err
}

func (d *DB) RestoreFromFile(srcPath string) error {
	// Opening the copy migrates older backups to the current schema.
	srcDB, err := Open(srcPath)
	if err != nil {
		return fmt.Errorf("invalid backup database: %w", err)
	}
	var integrity string
	if err := srcDB.sql.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil || integrity != "ok" {
		srcDB.Close()
		return fmt.Errorf("backup integrity check failed: %s %v", integrity, err)
	}
	srcDB.Close()

	if _, err := d.sql.Exec(`ATTACH DATABASE ? AS backup_src`, srcPath); err != nil {
		return fmt.Errorf("attach backup: %w", err)
	}
	defer func() {
		_, _ = d.sql.Exec(`DETACH DATABASE backup_src`)
	}()

	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// api_calls stays local because it tracks this server's real Spotify usage.
	stmts := []string{
		`DELETE FROM sync_logs`,
		`DELETE FROM mash_tracks`,
		`DELETE FROM mash_sources`,
		`DELETE FROM mashes`,
		`DELETE FROM settings`,
		`DELETE FROM source_playlist_cache`,
		`DELETE FROM cache`,
		`INSERT INTO settings SELECT * FROM backup_src.settings`,
		`INSERT INTO mashes SELECT * FROM backup_src.mashes`,
		`INSERT INTO mash_sources SELECT * FROM backup_src.mash_sources`,
		`INSERT INTO mash_tracks SELECT * FROM backup_src.mash_tracks`,
		`INSERT INTO sync_logs SELECT * FROM backup_src.sync_logs`,
		`INSERT INTO source_playlist_cache SELECT * FROM backup_src.source_playlist_cache`,
		`INSERT INTO cache SELECT * FROM backup_src.cache`,
	}
	for _, s := range stmts {
		if _, err := tx.Exec(s); err != nil {
			return fmt.Errorf("restore step %q: %w", s, err)
		}
	}
	return tx.Commit()
}

// ---- settings ----

func (d *DB) GetSetting(key string) (string, error) {
	var val string
	err := d.sql.QueryRow(`SELECT value FROM settings WHERE key = ?`, key).Scan(&val)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return val, err
}

func (d *DB) SetSetting(key, value string) error {
	_, err := d.sql.Exec(
		`INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		key, value,
	)
	return err
}

func (d *DB) DeleteSetting(key string) error {
	_, err := d.sql.Exec(`DELETE FROM settings WHERE key = ?`, key)
	return err
}

// ---- cache ----

// GetCache returns the cached value for key and when it was stored. A missing key returns "".
func (d *DB) GetCache(key string) (string, time.Time, error) {
	var val string
	var at time.Time
	err := d.sql.QueryRow(`SELECT value, updated_at FROM cache WHERE key = ?`, key).Scan(&val, &at)
	if err == sql.ErrNoRows {
		return "", time.Time{}, nil
	}
	return val, at, err
}

func (d *DB) SetCache(key, value string) error {
	_, err := d.sql.Exec(`
		INSERT INTO cache (key, value, updated_at) VALUES (?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = CURRENT_TIMESTAMP
	`, key, value)
	return err
}

// ---- api usage ----

func (d *DB) RecordAPICall(ts time.Time, mashID int64) error {
	_, err := d.sql.Exec(`INSERT INTO api_calls (ts, mash_id) VALUES (?, ?)`, ts.UnixMilli(), mashID)
	return err
}

func (d *DB) PruneAPICalls(before time.Time) error {
	_, err := d.sql.Exec(`DELETE FROM api_calls WHERE ts < ?`, before.UnixMilli())
	return err
}

// APICallTimes returns call timestamps since the given time, oldest first.
func (d *DB) APICallTimes(since time.Time) ([]time.Time, error) {
	rows, err := d.sql.Query(`SELECT ts FROM api_calls WHERE ts >= ? ORDER BY ts ASC`, since.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []time.Time
	for rows.Next() {
		var ms int64
		if err := rows.Scan(&ms); err != nil {
			return nil, err
		}
		out = append(out, time.UnixMilli(ms))
	}
	return out, rows.Err()
}

// APICallsByMash counts calls per mash since the given time. Calls outside any mash use key 0.
func (d *DB) APICallsByMash(since time.Time) (map[int64]int, error) {
	rows, err := d.sql.Query(`SELECT mash_id, COUNT(*) FROM api_calls WHERE ts >= ? GROUP BY mash_id`, since.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64]int)
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// ---- mashes ----

const mashColumns = `
	id, name, target_playlist_id, target_playlist_name, sync_interval_sec,
	dedupe_mode, sort_order, max_age_days, strict_added_order, auto_rebuild_on_source_change,
	update_description, description_template,
	rebuild_needed, enabled, last_synced_at, last_error, fail_count, track_count,
	created_at, updated_at`

func (d *DB) ListMashes() ([]Mash, error) {
	rows, err := d.sql.Query(`SELECT ` + mashColumns + ` FROM mashes ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	mashes := []Mash{}
	byID := make(map[int64]int)
	for rows.Next() {
		m, err := scanMash(rows)
		if err != nil {
			return nil, err
		}
		m.Sources = []MashSource{}
		byID[m.ID] = len(mashes)
		mashes = append(mashes, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	srcRows, err := d.sql.Query(`
		SELECT id, mash_id, source_playlist_id, source_playlist_name, last_snapshot_id, track_count
		FROM mash_sources ORDER BY id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer srcRows.Close()
	for srcRows.Next() {
		var s MashSource
		if err := srcRows.Scan(&s.ID, &s.MashID, &s.SourcePlaylistID, &s.SourcePlaylistName, &s.LastSnapshotID, &s.TrackCount); err != nil {
			return nil, err
		}
		if i, ok := byID[s.MashID]; ok {
			mashes[i].Sources = append(mashes[i].Sources, s)
		}
	}
	return mashes, srcRows.Err()
}

func (d *DB) GetMash(id int64) (*Mash, error) {
	m, err := scanMash(d.sql.QueryRow(`SELECT `+mashColumns+` FROM mashes WHERE id = ?`, id))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sources, err := d.ListMashSources(m.ID)
	if err != nil {
		return nil, err
	}
	m.Sources = sources
	return &m, nil
}

type scanner interface {
	Scan(dest ...any) error
}

func scanMash(s scanner) (Mash, error) {
	var m Mash
	var strict, autoRebuild, updateDesc, rebuildNeeded, enabled int
	var lastSynced sql.NullTime
	err := s.Scan(
		&m.ID, &m.Name, &m.TargetPlaylistID, &m.TargetPlaylistName, &m.SyncIntervalSec,
		&m.DedupeMode, &m.SortOrder, &m.MaxAgeDays, &strict, &autoRebuild,
		&updateDesc, &m.DescriptionTemplate,
		&rebuildNeeded, &enabled, &lastSynced, &m.LastError, &m.FailCount, &m.TrackCount,
		&m.CreatedAt, &m.UpdatedAt,
	)
	if err != nil {
		return m, err
	}
	m.StrictAddedOrder = strict != 0
	m.AutoRebuildOnSourceChange = autoRebuild != 0
	m.UpdateDescription = updateDesc != 0
	m.RebuildNeeded = rebuildNeeded != 0
	m.Enabled = enabled != 0
	if lastSynced.Valid {
		t := lastSynced.Time
		m.LastSyncedAt = &t
	}
	return m, nil
}

func (d *DB) ListMashSources(mashID int64) ([]MashSource, error) {
	rows, err := d.sql.Query(`
		SELECT id, mash_id, source_playlist_id, source_playlist_name, last_snapshot_id, track_count
		FROM mash_sources WHERE mash_id = ? ORDER BY id ASC
	`, mashID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	sources := []MashSource{}
	for rows.Next() {
		var s MashSource
		if err := rows.Scan(&s.ID, &s.MashID, &s.SourcePlaylistID, &s.SourcePlaylistName, &s.LastSnapshotID, &s.TrackCount); err != nil {
			return nil, err
		}
		sources = append(sources, s)
	}
	return sources, rows.Err()
}

// TargetPlaylistIDs maps each mash's target playlist ID to the mash ID.
func (d *DB) TargetPlaylistIDs() (map[string]int64, error) {
	rows, err := d.sql.Query(`SELECT id, target_playlist_id FROM mashes`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]int64)
	for rows.Next() {
		var id int64
		var target string
		if err := rows.Scan(&id, &target); err != nil {
			return nil, err
		}
		out[target] = id
	}
	return out, rows.Err()
}

type MashInput struct {
	Name                      string
	TargetPlaylistID          string
	TargetPlaylistName        string
	SyncIntervalSec           int
	DedupeMode                string
	SortOrder                 string
	MaxAgeDays                int
	StrictAddedOrder          bool
	AutoRebuildOnSourceChange bool
	UpdateDescription         bool
	DescriptionTemplate       string
	Enabled                   bool
	Sources                   []MashSourceInput
}

type MashSourceInput struct {
	SourcePlaylistID   string `json:"sourcePlaylistId"`
	SourcePlaylistName string `json:"sourcePlaylistName"`
}

func normalizeInput(in *MashInput) {
	if in.SortOrder != "newest_first" {
		in.SortOrder = "oldest_first"
	}
	if in.DescriptionTemplate == "" {
		in.DescriptionTemplate = DefaultDescriptionTemplate
	}
}

func (d *DB) CreateMash(in MashInput) (*Mash, error) {
	normalizeInput(&in)
	tx, err := d.sql.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	res, err := tx.Exec(`
		INSERT INTO mashes (
			name, target_playlist_id, target_playlist_name, sync_interval_sec,
			dedupe_mode, sort_order, max_age_days, strict_added_order, auto_rebuild_on_source_change,
			update_description, description_template, rebuild_needed, enabled
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?)
	`, in.Name, in.TargetPlaylistID, in.TargetPlaylistName, in.SyncIntervalSec,
		in.DedupeMode, in.SortOrder, in.MaxAgeDays, boolToInt(in.StrictAddedOrder), boolToInt(in.AutoRebuildOnSourceChange),
		boolToInt(in.UpdateDescription), in.DescriptionTemplate, boolToInt(in.Enabled),
	)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	for _, s := range in.Sources {
		if _, err := tx.Exec(`
			INSERT INTO mash_sources (mash_id, source_playlist_id, source_playlist_name)
			VALUES (?, ?, ?)
		`, id, s.SourcePlaylistID, s.SourcePlaylistName); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return d.GetMash(id)
}

func (d *DB) UpdateMash(id int64, in MashInput) (*Mash, error) {
	existing, err := d.GetMash(id)
	if err != nil || existing == nil {
		return nil, err
	}
	normalizeInput(&in)

	sourcesChanged := len(existing.Sources) != len(in.Sources)
	if !sourcesChanged {
		oldSet := make(map[string]struct{}, len(existing.Sources))
		for _, s := range existing.Sources {
			oldSet[s.SourcePlaylistID] = struct{}{}
		}
		for _, s := range in.Sources {
			if _, ok := oldSet[s.SourcePlaylistID]; !ok {
				sourcesChanged = true
				break
			}
		}
	}

	orderChanged := existing.DedupeMode != in.DedupeMode ||
		existing.SortOrder != in.SortOrder ||
		existing.MaxAgeDays != in.MaxAgeDays ||
		existing.TargetPlaylistID != in.TargetPlaylistID
	needsRebuild := existing.RebuildNeeded || orderChanged || (sourcesChanged && in.AutoRebuildOnSourceChange)

	tx, err := d.sql.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	_, err = tx.Exec(`
		UPDATE mashes
		SET name = ?, target_playlist_id = ?, target_playlist_name = ?,
		    sync_interval_sec = ?, dedupe_mode = ?, sort_order = ?, max_age_days = ?, strict_added_order = ?,
		    auto_rebuild_on_source_change = ?, update_description = ?, description_template = ?,
		    rebuild_needed = ?, enabled = ?, fail_count = 0,
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`, in.Name, in.TargetPlaylistID, in.TargetPlaylistName,
		in.SyncIntervalSec, in.DedupeMode, in.SortOrder, in.MaxAgeDays, boolToInt(in.StrictAddedOrder),
		boolToInt(in.AutoRebuildOnSourceChange), boolToInt(in.UpdateDescription), in.DescriptionTemplate,
		boolToInt(needsRebuild), boolToInt(in.Enabled), id,
	)
	if err != nil {
		return nil, err
	}

	oldSources := make(map[string]MashSource, len(existing.Sources))
	for _, s := range existing.Sources {
		oldSources[s.SourcePlaylistID] = s
	}

	if _, err := tx.Exec(`DELETE FROM mash_sources WHERE mash_id = ?`, id); err != nil {
		return nil, err
	}
	for _, s := range in.Sources {
		snap := ""
		tc := 0
		if prev, ok := oldSources[s.SourcePlaylistID]; ok {
			tc = prev.TrackCount
			if !needsRebuild {
				snap = prev.LastSnapshotID
			}
		}
		if _, err := tx.Exec(`
			INSERT INTO mash_sources (mash_id, source_playlist_id, source_playlist_name, last_snapshot_id, track_count)
			VALUES (?, ?, ?, ?, ?)
		`, id, s.SourcePlaylistID, s.SourcePlaylistName, snap, tc); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return d.GetMash(id)
}

func (d *DB) DeleteMash(id int64) error {
	_, err := d.sql.Exec(`DELETE FROM mashes WHERE id = ?`, id)
	return err
}

func (d *DB) SetMashEnabled(id int64, enabled bool) error {
	_, err := d.sql.Exec(`UPDATE mashes SET enabled = ?, fail_count = 0, updated_at = CURRENT_TIMESTAMP WHERE id = ?`, boolToInt(enabled), id)
	return err
}

func (d *DB) MarkMashRebuildNeeded(id int64) error {
	_, err := d.sql.Exec(`UPDATE mashes SET rebuild_needed = 1, updated_at = CURRENT_TIMESTAMP WHERE id = ?`, id)
	return err
}

// MarkSyncSuccess records a completed sync and clears any failure state.
func (d *DB) MarkSyncSuccess(id int64, trackCount int) error {
	_, err := d.sql.Exec(`
		UPDATE mashes
		SET rebuild_needed = 0, track_count = ?, last_error = '', fail_count = 0,
		    last_synced_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`, trackCount, id)
	return err
}

// MarkSyncPartial records a strict rebuild that made progress but has more tracks to add.
func (d *DB) MarkSyncPartial(id int64) error {
	_, err := d.sql.Exec(`
		UPDATE mashes
		SET rebuild_needed = 1, last_error = '', fail_count = 0,
		    last_synced_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`, id)
	return err
}

// MarkSyncFailure records an error. countFailure controls whether the retry backoff grows.
// It returns the new fail count.
func (d *DB) MarkSyncFailure(id int64, rebuildNeeded bool, lastErr string, countFailure bool) (int, error) {
	inc := 0
	if countFailure {
		inc = 1
	}
	_, err := d.sql.Exec(`
		UPDATE mashes
		SET rebuild_needed = ?, last_error = ?, fail_count = fail_count + ?,
		    last_synced_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`, boolToInt(rebuildNeeded), lastErr, inc, id)
	if err != nil {
		return 0, err
	}
	var n int
	err = d.sql.QueryRow(`SELECT fail_count FROM mashes WHERE id = ?`, id).Scan(&n)
	return n, err
}

func (d *DB) UpdateSourceSnapshot(mashID int64, sourcePlaylistID, snapshotID string, trackCount int) error {
	_, err := d.sql.Exec(`
		UPDATE mash_sources
		SET last_snapshot_id = ?, track_count = ?
		WHERE mash_id = ? AND source_playlist_id = ?
	`, snapshotID, trackCount, mashID, sourcePlaylistID)
	return err
}

func (d *DB) ReplaceMashTracks(mashID int64, tracks []MashTrack) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`DELETE FROM mash_tracks WHERE mash_id = ?`, mashID); err != nil {
		return err
	}
	stmt, err := tx.Prepare(`
		INSERT INTO mash_tracks (mash_id, track_uri, track_name, artist_name, original_added_at, source_playlist_id, position)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for i, t := range tracks {
		if _, err := stmt.Exec(mashID, t.TrackURI, t.TrackName, t.ArtistName, t.OriginalAddedAt, t.SourcePlaylistID, i); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *DB) ListMashTracks(mashID int64) ([]MashTrack, error) {
	rows, err := d.sql.Query(`
		SELECT mash_id, track_uri, track_name, artist_name, original_added_at, source_playlist_id, position
		FROM mash_tracks WHERE mash_id = ? ORDER BY position ASC
	`, mashID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	tracks := []MashTrack{}
	for rows.Next() {
		var t MashTrack
		if err := rows.Scan(&t.MashID, &t.TrackURI, &t.TrackName, &t.ArtistName, &t.OriginalAddedAt, &t.SourcePlaylistID, &t.Position); err != nil {
			return nil, err
		}
		tracks = append(tracks, t)
	}
	return tracks, rows.Err()
}

// ---- sync logs ----

func (d *DB) AddSyncLog(mashID int64, action string, added, removed, skippedLocal int, status, message string) error {
	if _, err := d.sql.Exec(`
		INSERT INTO sync_logs (mash_id, action, added_count, removed_count, skipped_local_count, status, message)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, mashID, action, added, removed, skippedLocal, status, message); err != nil {
		return err
	}
	_, err := d.sql.Exec(`
		DELETE FROM sync_logs
		WHERE mash_id = ? AND id NOT IN (
			SELECT id FROM sync_logs WHERE mash_id = ? ORDER BY id DESC LIMIT ?
		)
	`, mashID, mashID, syncLogsPerMash)
	return err
}

func (d *DB) ListSyncLogs(mashID int64, limit int) ([]SyncLog, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := d.sql.Query(`
		SELECT id, mash_id, action, added_count, removed_count, skipped_local_count, status, message, created_at
		FROM sync_logs WHERE mash_id = ? ORDER BY id DESC LIMIT ?
	`, mashID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	logs := []SyncLog{}
	for rows.Next() {
		var l SyncLog
		if err := rows.Scan(&l.ID, &l.MashID, &l.Action, &l.AddedCount, &l.RemovedCount, &l.SkippedLocalCount, &l.Status, &l.Message, &l.CreatedAt); err != nil {
			return nil, err
		}
		logs = append(logs, l)
	}
	return logs, rows.Err()
}

// ---- source cache ----

type SourceCache struct {
	PlaylistID   string
	SnapshotID   string
	TracksJSON   string
	SkippedLocal int
	UpdatedAt    time.Time
}

func (d *DB) GetSourceCache(playlistID string) (*SourceCache, error) {
	var c SourceCache
	err := d.sql.QueryRow(`
		SELECT playlist_id, snapshot_id, tracks_json, skipped_local, updated_at
		FROM source_playlist_cache WHERE playlist_id = ?
	`, playlistID).Scan(&c.PlaylistID, &c.SnapshotID, &c.TracksJSON, &c.SkippedLocal, &c.UpdatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (d *DB) SetSourceCache(playlistID, snapshotID, tracksJSON string, skippedLocal int) error {
	_, err := d.sql.Exec(`
		INSERT INTO source_playlist_cache (playlist_id, snapshot_id, tracks_json, skipped_local, updated_at)
		VALUES (?, ?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(playlist_id) DO UPDATE SET
			snapshot_id = excluded.snapshot_id,
			tracks_json = excluded.tracks_json,
			skipped_local = excluded.skipped_local,
			updated_at = CURRENT_TIMESTAMP
	`, playlistID, snapshotID, tracksJSON, skippedLocal)
	return err
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
