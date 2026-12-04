package syncer

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Araxeus/spotify-playlist-mash/internal/db"
	"github.com/Araxeus/spotify-playlist-mash/internal/spotify"
	"github.com/Araxeus/spotify-playlist-mash/internal/spotify/spotifytest"
)

type env struct {
	t      *testing.T
	db     *db.DB
	sp     *spotify.Client
	syncer *Syncer
	fake   *spotifytest.Fake
}

func newEnv(t *testing.T) *env {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })

	for k, v := range map[string]string{
		"spotify_client_id":        "id",
		"spotify_client_secret":    "secret",
		"oauth_redirect_uri":       "http://127.0.0.1/cb",
		"spotify_access_token":     "tok",
		"spotify_refresh_token":    "refresh",
		"spotify_token_expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	} {
		if err := d.SetSetting(k, v); err != nil {
			t.Fatal(err)
		}
	}

	fake := spotifytest.New()
	t.Cleanup(fake.Close)

	sp := spotify.NewClient(d)
	sp.SetBaseURLs(fake.APIBase(), fake.Server.URL)
	sp.SetPacing(0, time.Second, 0)

	s := New(d, sp)
	s.StrictGap = 0
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		s.Run(ctx)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return &env{t: t, db: d, sp: sp, syncer: s, fake: fake}
}

func (e *env) createMash(sortOrder string, strict bool, sources ...string) *db.Mash {
	e.t.Helper()
	e.fake.AddPlaylist("target", "target")
	in := db.MashInput{
		Name:             "mash",
		TargetPlaylistID: "target",
		SyncIntervalSec:  300,
		DedupeMode:       "earliest",
		SortOrder:        sortOrder,
		StrictAddedOrder: strict,
		Enabled:          true,
	}
	for _, s := range sources {
		in.Sources = append(in.Sources, db.MashSourceInput{SourcePlaylistID: s, SourcePlaylistName: s})
	}
	m, err := e.db.CreateMash(in)
	if err != nil {
		e.t.Fatal(err)
	}
	return m
}

func (e *env) sync(id int64, rebuild bool) *SyncResult {
	e.t.Helper()
	res, err := e.syncer.SyncMash(context.Background(), id, rebuild)
	if err != nil {
		e.t.Fatalf("sync: %v", err)
	}
	return res
}

func (e *env) mash(id int64) *db.Mash {
	e.t.Helper()
	m, err := e.db.GetMash(id)
	if err != nil {
		e.t.Fatal(err)
	}
	return m
}

func tr(uri, addedAt string) spotifytest.Track {
	return spotifytest.Track{URI: uri, Name: uri, AddedAt: addedAt}
}

func methods(calls []spotifytest.Call) []string {
	out := make([]string, len(calls))
	for i, c := range calls {
		out[i] = c.Method
	}
	return out
}

func TestIncrementalNewestFirstInsertsAtTop(t *testing.T) {
	e := newEnv(t)
	e.fake.AddPlaylist("p1", "p1", tr("t1", "2024-01-01T00:00:00Z"), tr("t2", "2024-02-01T00:00:00Z"))
	m := e.createMash("newest_first", false, "p1")

	e.sync(m.ID, false)
	if got := e.fake.URIs("target"); !slices.Equal(got, []string{"t2", "t1"}) {
		t.Fatalf("after rebuild: %v", got)
	}

	e.fake.ResetCalls()
	e.fake.AppendToPlaylist("p1", tr("t3", "2024-03-01T00:00:00Z"))
	res := e.sync(m.ID, false)
	if res.Action != "sync" || res.AddedCount != 1 {
		t.Fatalf("unexpected result %+v", res)
	}
	if got := e.fake.URIs("target"); !slices.Equal(got, []string{"t3", "t2", "t1"}) {
		t.Fatalf("after incremental: %v", got)
	}
	calls := e.fake.Calls()
	if len(calls) != 1 || calls[0].Method != "POST" || calls[0].Body["position"] != float64(0) {
		t.Fatalf("expected one POST at position 0, got %+v", calls)
	}
}

func TestIncrementalInsertsMidPlaylist(t *testing.T) {
	e := newEnv(t)
	e.fake.AddPlaylist("p1", "p1", tr("a", "2024-01-01T00:00:00Z"), tr("c", "2024-03-01T00:00:00Z"))
	e.fake.AddPlaylist("p2", "p2")
	m := e.createMash("oldest_first", false, "p1", "p2")
	e.sync(m.ID, false)

	e.fake.ResetCalls()
	e.fake.AppendToPlaylist("p2", tr("b", "2024-02-01T00:00:00Z"))
	e.sync(m.ID, false)

	if got := e.fake.URIs("target"); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Fatalf("target = %v", got)
	}
	calls := e.fake.Calls()
	if len(calls) != 1 || calls[0].Body["position"] != float64(1) {
		t.Fatalf("expected one POST at position 1, got %+v", calls)
	}
}

func TestStrictRebuildResumesFromPrefix(t *testing.T) {
	e := newEnv(t)
	e.fake.AddPlaylist("p1", "p1",
		tr("a", "2024-01-01T00:00:00Z"), tr("b", "2024-02-01T00:00:00Z"),
		tr("c", "2024-03-01T00:00:00Z"), tr("d", "2024-04-01T00:00:00Z"))
	m := e.createMash("oldest_first", true, "p1")

	// An earlier interrupted run left a, b and a stray track in place.
	e.fake.AppendToPlaylist("target", tr("a", ""), tr("b", ""), tr("x", ""))
	e.fake.ResetCalls()

	res := e.sync(m.ID, false)
	if res.Action != "rebuild" || res.AddedCount != 2 || res.RemovedCount != 1 {
		t.Fatalf("unexpected result %+v", res)
	}
	if got := e.fake.URIs("target"); !slices.Equal(got, []string{"a", "b", "c", "d"}) {
		t.Fatalf("target = %v", got)
	}
	if got := methods(e.fake.Calls()); !slices.Equal(got, []string{"DELETE", "POST", "POST"}) {
		t.Fatalf("calls = %v", got)
	}
}

func TestStrictRebuildRunsInChunks(t *testing.T) {
	e := newEnv(t)
	e.syncer.StrictChunk = 2
	var tracks []spotifytest.Track
	for i, u := range []string{"a", "b", "c", "d", "e"} {
		tracks = append(tracks, tr(u, time.Date(2024, 1, i+1, 0, 0, 0, 0, time.UTC).Format(time.RFC3339)))
	}
	e.fake.AddPlaylist("p1", "p1", tracks...)
	m := e.createMash("oldest_first", true, "p1")

	for run, want := range []int{2, 4} {
		res := e.sync(m.ID, false)
		if res.Action != "partial" || len(e.fake.URIs("target")) != want {
			t.Fatalf("run %d: %+v, target=%v", run, res, e.fake.URIs("target"))
		}
		if !e.mash(m.ID).RebuildNeeded {
			t.Fatalf("run %d: expected rebuild still pending", run)
		}
	}
	res := e.sync(m.ID, false)
	if res.Action != "rebuild" {
		t.Fatalf("final run: %+v", res)
	}
	if got := e.fake.URIs("target"); !slices.Equal(got, []string{"a", "b", "c", "d", "e"}) {
		t.Fatalf("target = %v", got)
	}
	if mm := e.mash(m.ID); mm.RebuildNeeded || mm.TrackCount != 5 {
		t.Fatalf("mash state %+v", mm)
	}
}

func TestStrictNewestFirstKeepsDateAddedOrder(t *testing.T) {
	e := newEnv(t)
	e.fake.AddPlaylist("p1", "p1",
		tr("a", "2024-01-01T00:00:00Z"), tr("b", "2024-02-01T00:00:00Z"), tr("c", "2024-03-01T00:00:00Z"))
	m := e.createMash("newest_first", true, "p1")

	e.sync(m.ID, false)
	if got := e.fake.URIs("target"); !slices.Equal(got, []string{"c", "b", "a"}) {
		t.Fatalf("target = %v", got)
	}
	// Each add was a single track at the top, oldest first, so Date added descending matches.
	var order []string
	for _, c := range e.fake.Calls() {
		if c.Method == "POST" {
			uris := toStringSlice(c.Body["uris"])
			if len(uris) != 1 || c.Body["position"] != float64(0) {
				t.Fatalf("unexpected strict add %+v", c)
			}
			order = append(order, uris[0])
		}
	}
	if !slices.Equal(order, []string{"a", "b", "c"}) {
		t.Fatalf("insertion order = %v", order)
	}

	e.fake.ResetCalls()
	e.fake.AppendToPlaylist("p1", tr("d", "2024-04-01T00:00:00Z"))
	e.sync(m.ID, false)
	if got := e.fake.URIs("target"); !slices.Equal(got, []string{"d", "c", "b", "a"}) {
		t.Fatalf("after incremental: %v", got)
	}
}

func TestStrictMidInsertOnlyRedoesTail(t *testing.T) {
	e := newEnv(t)
	e.fake.AddPlaylist("p1", "p1",
		tr("a", "2024-01-01T00:00:00Z"), tr("c", "2024-03-01T00:00:00Z"), tr("d", "2024-04-01T00:00:00Z"))
	e.fake.AddPlaylist("p2", "p2")
	m := e.createMash("oldest_first", true, "p1", "p2")
	e.sync(m.ID, false)

	e.fake.ResetCalls()
	e.fake.AppendToPlaylist("p2", tr("b", "2024-02-01T00:00:00Z"))
	e.sync(m.ID, false)

	if got := e.fake.URIs("target"); !slices.Equal(got, []string{"a", "b", "c", "d"}) {
		t.Fatalf("target = %v", got)
	}
	// "a" stays; c and d are removed and re-added after b.
	if got := methods(e.fake.Calls()); !slices.Equal(got, []string{"DELETE", "POST", "POST", "POST"}) {
		t.Fatalf("calls = %v", got)
	}
}

func TestFailureBacksOff(t *testing.T) {
	e := newEnv(t)
	e.fake.AddPlaylist("p1", "p1", tr("a", "2024-01-01T00:00:00Z"))
	m, err := e.db.CreateMash(db.MashInput{
		Name: "broken", TargetPlaylistID: "missing", SyncIntervalSec: 300, DedupeMode: "earliest", Enabled: true,
		Sources: []db.MashSourceInput{{SourcePlaylistID: "p1", SourcePlaylistName: "p1"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.syncer.SyncMash(context.Background(), m.ID, false); err == nil {
		t.Fatal("expected error for missing target")
	}
	got := e.mash(m.ID)
	if got.FailCount != 1 || !got.RebuildNeeded || got.LastError == "" {
		t.Fatalf("mash after failure: %+v", got)
	}
	now := *got.LastSyncedAt
	if IsDue(*got, now.Add(10*time.Second)) {
		t.Fatal("failed mash should not be due 10s later")
	}
	if !IsDue(*got, now.Add(31*time.Second)) {
		t.Fatal("failed mash should be due after the first backoff step")
	}
}

func TestBudgetPausesWithoutCountingFailure(t *testing.T) {
	e := newEnv(t)
	e.fake.AddPlaylist("p1", "p1", tr("a", "2024-01-01T00:00:00Z"))
	m := e.createMash("oldest_first", false, "p1")
	if err := e.sp.SetDailyBudget(1); err != nil {
		t.Fatal(err)
	}
	_, err := e.syncer.SyncMash(context.Background(), m.ID, false)
	if !errors.Is(err, spotify.ErrBudgetExhausted) {
		t.Fatalf("expected budget error, got %v", err)
	}
	if got := e.mash(m.ID); got.FailCount != 0 || !got.RebuildNeeded {
		t.Fatalf("mash after budget pause: %+v", got)
	}
	if e.sp.PausedUntil().IsZero() {
		t.Fatal("expected PausedUntil to report the budget reset")
	}
	if u := e.sp.Usage(); u.Last24h != 1 || u.PerMash[m.ID] != 1 {
		t.Fatalf("usage = %+v", u)
	}
}

func TestCancelStopsRunningSync(t *testing.T) {
	e := newEnv(t)
	e.syncer.StrictGap = 200 * time.Millisecond
	var tracks []spotifytest.Track
	for i := range 20 {
		tracks = append(tracks, tr(string(rune('a'+i)), time.Date(2024, 1, i+1, 0, 0, 0, 0, time.UTC).Format(time.RFC3339)))
	}
	e.fake.AddPlaylist("p1", "p1", tracks...)
	m := e.createMash("oldest_first", true, "p1")

	errCh := make(chan error, 1)
	go func() {
		_, err := e.syncer.SyncMash(context.Background(), m.ID, false)
		errCh <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for e.syncer.Status(m.ID).State != "running" || len(e.fake.URIs("target")) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("sync never started adding")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !e.syncer.Cancel(m.ID) {
		t.Fatal("cancel reported nothing to cancel")
	}
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if n := len(e.fake.URIs("target")); n == 0 || n == 20 {
		t.Fatalf("expected partial progress, target has %d", n)
	}
	logs, _ := e.db.ListSyncLogs(m.ID, 5)
	if len(logs) == 0 || logs[0].Status != "cancelled" {
		t.Fatalf("logs = %+v", logs)
	}
	if got := e.mash(m.ID); got.FailCount != 0 || !got.RebuildNeeded {
		t.Fatalf("mash after cancel: %+v", got)
	}
}

func TestDryRunReportsStrictCost(t *testing.T) {
	e := newEnv(t)
	e.syncer.StrictGap = time.Second
	e.fake.AddPlaylist("p1", "p1",
		tr("a", "2024-01-01T00:00:00Z"), tr("b", "2024-02-01T00:00:00Z"), tr("c", "2024-03-01T00:00:00Z"))
	m := e.createMash("oldest_first", true, "p1")
	e.fake.AppendToPlaylist("target", tr("a", ""))

	res, err := e.syncer.DryRun(context.Background(), m.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Plan != "rebuild" || res.AlreadyInPlace != 1 || len(res.ToAdd) != 2 || res.EstimatedRequests != 2 || res.EstimatedSeconds != 2 {
		t.Fatalf("dry run = %+v", res)
	}
	if got := e.fake.URIs("target"); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("dry run modified target: %v", got)
	}
}

func toStringSlice(v any) []string {
	arr, _ := v.([]any)
	out := make([]string, len(arr))
	for i, x := range arr {
		out[i], _ = x.(string)
	}
	return out
}
