package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Araxeus/spotify-playlist-mash/internal/db"
	"github.com/Araxeus/spotify-playlist-mash/internal/spotify"
)

var (
	ErrAlreadyRunning = errors.New("this mash is already syncing")
	ErrCancelled      = errors.New("sync cancelled")
)

const (
	tickInterval     = 15 * time.Second
	snapshotCacheTTL = 30 * time.Second
	minSyncInterval  = 30 * time.Second
	maxRetryDelayMin = 10 * time.Minute
)

type Progress struct {
	Phase     string    `json:"phase"`
	Done      int       `json:"done"`
	Total     int       `json:"total"`
	StartedAt time.Time `json:"startedAt"`
	EtaSec    int       `json:"etaSec,omitempty"`
}

// MashStatus is a mash's live queue state: idle, queued or running.
type MashStatus struct {
	State    string    `json:"state"`
	Progress *Progress `json:"progress,omitempty"`
}

type jobResult struct {
	res *SyncResult
	err error
}

type job struct {
	mashID       int64
	forceRebuild bool
	waiters      []chan jobResult
}

type runState struct {
	cancel   context.CancelFunc
	progress Progress
}

type Syncer struct {
	db      *db.DB
	spotify *spotify.Client

	// StrictGap spaces single-track adds so each gets its own Date added second.
	StrictGap time.Duration

	// StrictChunk caps strict adds per run so other mashes get a turn. 0 means no cap.
	StrictChunk int

	rootCtx context.Context

	mu                sync.Mutex
	queue             []*job
	queued            map[int64]*job
	running           map[int64]*runState
	wake              chan struct{}
	lastNotifiedPause time.Time

	snapMu    sync.Mutex
	snapCache map[string]spotify.PlaylistSummary
	snapAt    time.Time
}

func New(database *db.DB, sp *spotify.Client) *Syncer {
	return &Syncer{
		db:          database,
		spotify:     sp,
		StrictGap:   1100 * time.Millisecond,
		StrictChunk: 300,
		rootCtx:     context.Background(),
		queued:      make(map[int64]*job),
		running:     make(map[int64]*runState),
		wake:        make(chan struct{}, 1),
	}
}

// ---- queue ----

// Run processes queued syncs and runs the scheduler until ctx ends.
func (s *Syncer) Run(ctx context.Context) {
	s.rootCtx = ctx
	done := make(chan struct{})
	go func() {
		s.worker(ctx)
		close(done)
	}()

	ticker := time.NewTicker(tickInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			<-done
			return
		case <-ticker.C:
			s.tick()
		}
	}
}

func (s *Syncer) worker(ctx context.Context) {
	for {
		j, runCtx, cancel := s.next(ctx)
		if j == nil {
			return
		}
		res, err := s.runJob(runCtx, j.mashID, j.forceRebuild)
		cancel()

		s.mu.Lock()
		delete(s.running, j.mashID)
		waiters := j.waiters
		s.mu.Unlock()
		for _, w := range waiters {
			w <- jobResult{res, err}
		}
	}
}

// next pops the next job and marks it running, blocking until one is queued or ctx ends.
func (s *Syncer) next(ctx context.Context) (*job, context.Context, context.CancelFunc) {
	for {
		s.mu.Lock()
		if len(s.queue) > 0 {
			j := s.queue[0]
			s.queue = s.queue[1:]
			delete(s.queued, j.mashID)
			runCtx, cancel := context.WithCancel(spotify.WithMash(ctx, j.mashID))
			s.running[j.mashID] = &runState{
				cancel:   cancel,
				progress: Progress{Phase: "Starting", StartedAt: time.Now()},
			}
			s.mu.Unlock()
			return j, runCtx, cancel
		}
		s.mu.Unlock()

		select {
		case <-ctx.Done():
			return nil, nil, nil
		case <-s.wake:
		}
	}
}

func (s *Syncer) enqueue(mashID int64, forceRebuild bool, waiter chan jobResult) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.running[mashID]; ok {
		return ErrAlreadyRunning
	}
	if j, ok := s.queued[mashID]; ok {
		j.forceRebuild = j.forceRebuild || forceRebuild
		if waiter != nil {
			j.waiters = append(j.waiters, waiter)
		}
		return nil
	}
	j := &job{mashID: mashID, forceRebuild: forceRebuild}
	if waiter != nil {
		j.waiters = append(j.waiters, waiter)
	}
	s.queue = append(s.queue, j)
	s.queued[mashID] = j
	select {
	case s.wake <- struct{}{}:
	default:
	}
	return nil
}

// Enqueue queues a sync and returns at once.
func (s *Syncer) Enqueue(mashID int64, forceRebuild bool) error {
	return s.enqueue(mashID, forceRebuild, nil)
}

// SyncMash queues a sync and waits for its result.
func (s *Syncer) SyncMash(ctx context.Context, mashID int64, forceRebuild bool) (*SyncResult, error) {
	ch := make(chan jobResult, 1)
	if err := s.enqueue(mashID, forceRebuild, ch); err != nil {
		return nil, err
	}
	select {
	case r := <-ch:
		return r.res, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Cancel removes a queued sync or stops a running one. It reports whether anything was cancelled.
func (s *Syncer) Cancel(mashID int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if j, ok := s.queued[mashID]; ok {
		delete(s.queued, mashID)
		for i, q := range s.queue {
			if q == j {
				s.queue = append(s.queue[:i], s.queue[i+1:]...)
				break
			}
		}
		for _, w := range j.waiters {
			w <- jobResult{nil, ErrCancelled}
		}
		return true
	}
	if r, ok := s.running[mashID]; ok {
		r.cancel()
		return true
	}
	return false
}

// CancelAll empties the queue and stops every running sync.
func (s *Syncer) CancelAll() {
	s.mu.Lock()
	ids := make([]int64, 0, len(s.queued)+len(s.running))
	for id := range s.queued {
		ids = append(ids, id)
	}
	for id := range s.running {
		ids = append(ids, id)
	}
	s.mu.Unlock()
	for _, id := range ids {
		s.Cancel(id)
	}
}

func (s *Syncer) Status(mashID int64) MashStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.running[mashID]; ok {
		p := r.progress
		if p.Done > 0 && p.Total > p.Done {
			perItem := time.Since(p.StartedAt) / time.Duration(p.Done)
			p.EtaSec = int((perItem * time.Duration(p.Total-p.Done)).Seconds())
		}
		return MashStatus{State: "running", Progress: &p}
	}
	if _, ok := s.queued[mashID]; ok {
		return MashStatus{State: "queued"}
	}
	return MashStatus{State: "idle"}
}

func (s *Syncer) busy(mashID int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, r := s.running[mashID]
	_, q := s.queued[mashID]
	return r || q
}

// setProgress updates the running mash's progress. A new phase restarts the ETA clock.
func (s *Syncer) setProgress(mashID int64, phase string, done, total int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.running[mashID]
	if !ok {
		return
	}
	if r.progress.Phase != phase {
		r.progress.StartedAt = time.Now()
	}
	r.progress.Phase = phase
	r.progress.Done = done
	r.progress.Total = total
}

// ---- scheduler ----

func (s *Syncer) SchedulerPaused() bool {
	v, _ := s.db.GetSetting("scheduler_paused")
	return v == "true"
}

func (s *Syncer) SetSchedulerPaused(paused bool) error {
	return s.db.SetSetting("scheduler_paused", boolStr(paused))
}

// RetryDelay is the wait before retrying a mash that failed failCount times in a row.
// It doubles from 30s and stops growing at the larger of the interval and 10 minutes.
func RetryDelay(failCount int, interval time.Duration) time.Duration {
	if failCount <= 0 {
		return 0
	}
	ceiling := max(interval, maxRetryDelayMin)
	shift := min(failCount-1, 16)
	return min(30*time.Second<<shift, ceiling)
}

// IsDue reports whether the scheduler should sync m now.
func IsDue(m db.Mash, now time.Time) bool {
	if !m.Enabled || len(m.Sources) == 0 {
		return false
	}
	if m.LastSyncedAt == nil {
		return true
	}
	interval := max(time.Duration(m.SyncIntervalSec)*time.Second, minSyncInterval)
	since := now.Sub(*m.LastSyncedAt)
	if m.FailCount > 0 {
		return since >= RetryDelay(m.FailCount, interval)
	}
	if m.RebuildNeeded {
		return true
	}
	return since >= interval
}

func (s *Syncer) tick() {
	if s.SchedulerPaused() {
		return
	}
	if cfg, err := s.GetActiveHours(); err == nil && !IsWithinActiveHours(time.Now(), cfg) {
		return
	}
	if until := s.spotify.PausedUntil(); !until.IsZero() {
		s.notifyPauseOnce(until)
		return
	}

	mashes, err := s.db.ListMashes()
	if err != nil {
		log.Printf("[scheduler] list mashes: %v", err)
		return
	}
	now := time.Now()
	for _, m := range mashes {
		if s.busy(m.ID) || !IsDue(m, now) {
			continue
		}
		if err := s.Enqueue(m.ID, false); err != nil && !errors.Is(err, ErrAlreadyRunning) {
			log.Printf("[scheduler] enqueue mash %d: %v", m.ID, err)
		}
	}
}

func (s *Syncer) notifyPauseOnce(until time.Time) {
	s.mu.Lock()
	already := s.lastNotifiedPause.Equal(until)
	s.lastNotifiedPause = until
	s.mu.Unlock()
	if already {
		return
	}
	reason := "Spotify rate limit"
	if b := s.spotify.BudgetResetAt(); !b.IsZero() && !b.Before(until) {
		reason = "Daily API budget used up"
	}
	rem := time.Until(until).Round(time.Minute)
	log.Printf("[scheduler] paused: %s (resumes in %s)", reason, rem)
	s.notifyIfEnabled(s.rootCtx, true, reason+" - syncs paused",
		fmt.Sprintf("Scheduled syncs paused until %s (%s remaining).", until.Local().Format("Jan 2 15:04"), rem))
}

// ---- sync ----

type SyncResult struct {
	Action       string `json:"action"`
	AddedCount   int    `json:"addedCount"`
	RemovedCount int    `json:"removedCount"`
	SkippedLocal int    `json:"skippedLocal"`
	TotalTracks  int    `json:"totalTracks"`
	Message      string `json:"message"`
}

type runInfo struct {
	rebuilding bool
}

func (s *Syncer) runJob(ctx context.Context, mashID int64, forceRebuild bool) (*SyncResult, error) {
	mash, err := s.db.GetMash(mashID)
	if err != nil {
		return nil, err
	}
	if mash == nil {
		return nil, fmt.Errorf("mash %d not found", mashID)
	}
	if len(mash.Sources) == 0 {
		return nil, fmt.Errorf("mash %q has no sources", mash.Name)
	}

	log.Printf("[sync:%s] start (sources=%d, rebuild=%v, strict=%v)", mash.Name, len(mash.Sources), forceRebuild || mash.RebuildNeeded, mash.StrictAddedOrder)
	info := &runInfo{}
	res, err := s.syncMash(ctx, mash, forceRebuild, info)
	if err != nil {
		s.recordFailure(mash, info, err)
		return nil, err
	}
	return res, nil
}

func (s *Syncer) recordFailure(mash *db.Mash, info *runInfo, err error) {
	rebuild := mash.RebuildNeeded || info.rebuilding

	if errors.Is(err, context.Canceled) {
		msg := "Cancelled"
		if s.rootCtx.Err() != nil {
			msg = "Interrupted by server shutdown"
		}
		log.Printf("[sync:%s] %s", mash.Name, strings.ToLower(msg))
		if rebuild {
			_ = s.db.MarkMashRebuildNeeded(mash.ID)
		}
		_ = s.db.AddSyncLog(mash.ID, "cancelled", 0, 0, 0, "cancelled", msg)
		return
	}

	if spotify.IsPaused(err) {
		log.Printf("[sync:%s] paused: %v", mash.Name, err)
		_, _ = s.db.MarkSyncFailure(mash.ID, rebuild, err.Error(), false)
		_ = s.db.AddSyncLog(mash.ID, "paused", 0, 0, 0, "paused", err.Error())
		return
	}

	log.Printf("[sync:%s] error: %v", mash.Name, err)
	n, dbErr := s.db.MarkSyncFailure(mash.ID, rebuild, err.Error(), true)
	if dbErr != nil {
		log.Printf("[sync:%s] record failure: %v", mash.Name, dbErr)
	}
	interval := max(time.Duration(mash.SyncIntervalSec)*time.Second, minSyncInterval)
	retry := RetryDelay(n, interval).Round(time.Second)
	_ = s.db.AddSyncLog(mash.ID, "error", 0, 0, 0, "error", fmt.Sprintf("%v (retry %d in %s)", err, n, retry))
	if n == 1 {
		s.notifyIfEnabled(s.rootCtx, true, "Mash sync failed: "+mash.Name,
			fmt.Sprintf("%v\nRetrying with backoff; you'll get one more alert when it recovers.", err))
	}
}

func (s *Syncer) syncMash(ctx context.Context, mash *db.Mash, forceRebuild bool, info *runInfo) (*SyncResult, error) {
	needFull := forceRebuild || mash.RebuildNeeded

	s.setProgress(mash.ID, fmt.Sprintf("Checking %d sources", len(mash.Sources)), 0, 0)
	snaps, changed, err := s.sourceSnapshots(ctx, mash)
	if err != nil {
		return nil, err
	}

	if !needFull && !changed {
		if err := s.db.MarkSyncSuccess(mash.ID, mash.TrackCount); err != nil {
			return nil, err
		}
		s.notifyRecovered(mash)
		return &SyncResult{Action: "noop", TotalTracks: mash.TrackCount, Message: "No changes in sources"}, nil
	}

	desired, dupCount, skippedLocal, sourceCounts, err := s.desiredTracks(ctx, mash, snaps)
	if err != nil {
		return nil, err
	}
	log.Printf("[sync:%s] merged %d tracks (%d duplicates, %d local skipped)", mash.Name, len(desired), dupCount, skippedLocal)

	var res *SyncResult
	complete := true
	if needFull {
		info.rebuilding = true
		res, complete, err = s.rebuild(ctx, mash, desired)
	} else {
		res, complete, err = s.incremental(ctx, mash, desired, info)
	}
	if err != nil {
		return nil, err
	}
	res.SkippedLocal = skippedLocal
	res.TotalTracks = len(desired)

	if !complete {
		if err := s.db.MarkSyncPartial(mash.ID); err != nil {
			return nil, err
		}
		_ = s.db.AddSyncLog(mash.ID, res.Action, res.AddedCount, res.RemovedCount, skippedLocal, "partial", res.Message)
		log.Printf("[sync:%s] %s", mash.Name, res.Message)
		return res, nil
	}

	if dupCount > 0 && res.Action == "rebuild" {
		res.Message += fmt.Sprintf(" (%d duplicates merged)", dupCount)
	}
	log.Printf("[sync:%s] done: %s", mash.Name, res.Message)

	if mash.UpdateDescription && (res.AddedCount > 0 || res.RemovedCount > 0) {
		if err := s.spotify.UpdatePlaylistDescription(ctx, mash.TargetPlaylistID, renderDescription(mash, len(desired))); err != nil {
			log.Printf("[sync:%s] update description: %v", mash.Name, err)
		}
	}

	if err := s.db.ReplaceMashTracks(mash.ID, desired); err != nil {
		return nil, err
	}
	for _, src := range mash.Sources {
		_ = s.db.UpdateSourceSnapshot(mash.ID, src.SourcePlaylistID, snaps[src.SourcePlaylistID].SnapshotID, sourceCounts[src.SourcePlaylistID])
	}
	if err := s.db.MarkSyncSuccess(mash.ID, len(desired)); err != nil {
		return nil, err
	}
	_ = s.db.AddSyncLog(mash.ID, res.Action, res.AddedCount, res.RemovedCount, skippedLocal, "ok", res.Message)

	s.notifyRecovered(mash)
	if res.AddedCount > 0 || res.RemovedCount > 0 {
		s.notifyIfEnabled(s.rootCtx, false, "Mash synced: "+mash.Name, res.Message)
	}
	return res, nil
}

func (s *Syncer) notifyRecovered(mash *db.Mash) {
	if mash.FailCount > 0 {
		s.notifyIfEnabled(s.rootCtx, true, "Mash recovered: "+mash.Name, "Sync succeeded again after earlier failures.")
	}
}

// snapshotMap lists the user's playlists, reusing a recent result across jobs.
func (s *Syncer) snapshotMap(ctx context.Context) (map[string]spotify.PlaylistSummary, error) {
	s.snapMu.Lock()
	defer s.snapMu.Unlock()
	if s.snapCache != nil && time.Since(s.snapAt) < snapshotCacheTTL {
		return s.snapCache, nil
	}
	m, err := s.spotify.GetPlaylistSnapshotMap(ctx)
	if err != nil {
		return nil, err
	}
	s.snapCache = m
	s.snapAt = time.Now()
	return m, nil
}

// useSnapshotMap decides whether listing all playlists is cheaper than one call per source.
func (s *Syncer) useSnapshotMap(playlistSources int) bool {
	if playlistSources <= 1 {
		return false
	}
	s.snapMu.Lock()
	fresh := s.snapCache != nil && time.Since(s.snapAt) < snapshotCacheTTL
	s.snapMu.Unlock()
	if fresh {
		return true
	}
	n := s.spotify.CachedPlaylistCount()
	if n < 0 {
		return false
	}
	pages := (n + 49) / 50
	return pages < playlistSources
}

// sourceSnapshots returns the current snapshot of every source and whether any changed.
func (s *Syncer) sourceSnapshots(ctx context.Context, mash *db.Mash) (map[string]spotify.PlaylistSummary, bool, error) {
	playlistSources := 0
	for _, src := range mash.Sources {
		if !strings.HasPrefix(src.SourcePlaylistID, "album:") {
			playlistSources++
		}
	}
	var snapMap map[string]spotify.PlaylistSummary
	if s.useSnapshotMap(playlistSources) {
		m, err := s.snapshotMap(ctx)
		if err != nil {
			return nil, false, err
		}
		snapMap = m
	}

	out := make(map[string]spotify.PlaylistSummary, len(mash.Sources))
	changed := false
	for _, src := range mash.Sources {
		snap, ok := snapMap[src.SourcePlaylistID]
		if !ok {
			p, err := s.spotify.GetPlaylistSnapshot(ctx, src.SourcePlaylistID)
			if err != nil {
				return nil, false, fmt.Errorf("source %q: %w", src.SourcePlaylistName, err)
			}
			snap = *p
		}
		out[src.SourcePlaylistID] = snap
		if snap.SnapshotID != src.LastSnapshotID {
			changed = true
		}
	}
	return out, changed, nil
}

func (s *Syncer) desiredTracks(ctx context.Context, mash *db.Mash, snaps map[string]spotify.PlaylistSummary) ([]db.MashTrack, int, int, map[string]int, error) {
	sourceTracks := make(map[string][]spotify.PlaylistTrackItem, len(mash.Sources))
	counts := make(map[string]int, len(mash.Sources))
	skipped := 0
	for i, src := range mash.Sources {
		s.setProgress(mash.ID, fmt.Sprintf("Fetching source %d/%d: %s", i+1, len(mash.Sources), src.SourcePlaylistName), i, len(mash.Sources))
		items, sk, _, err := s.getSourceTracksCached(ctx, src.SourcePlaylistID, snaps[src.SourcePlaylistID].SnapshotID)
		if err != nil {
			return nil, 0, 0, nil, fmt.Errorf("source %q: %w", src.SourcePlaylistName, err)
		}
		sourceTracks[src.SourcePlaylistID] = items
		counts[src.SourcePlaylistID] = len(items)
		skipped += sk
	}
	desired, dup := MergeAndSortTracksWithOptions(sourceTracks, mash.DedupeMode, mash.SortOrder, mash.MaxAgeDays, time.Now())
	return desired, dup, skipped, counts, nil
}

func trackURIs(tracks []db.MashTrack) []string {
	out := make([]string, len(tracks))
	for i, t := range tracks {
		out[i] = t.TrackURI
	}
	return out
}

func itemURIs(items []spotify.PlaylistTrackItem) []string {
	out := make([]string, len(items))
	for i, t := range items {
		out[i] = t.TrackURI
	}
	return out
}

func (s *Syncer) progressFn(mashID int64, phase string) func(done, total int) {
	return func(done, total int) {
		s.setProgress(mashID, phase, done, total)
	}
}

// rebuild makes the target match desired exactly. It reports complete=false when a
// strict rebuild stopped at its chunk limit.
func (s *Syncer) rebuild(ctx context.Context, mash *db.Mash, desired []db.MashTrack) (*SyncResult, bool, error) {
	uris := trackURIs(desired)
	if !mash.StrictAddedOrder {
		if err := s.spotify.ReplacePlaylistTracks(ctx, mash.TargetPlaylistID, uris, s.progressFn(mash.ID, "Rebuilding playlist")); err != nil {
			return nil, false, err
		}
		return &SyncResult{
			Action:     "rebuild",
			AddedCount: len(uris),
			Message:    fmt.Sprintf("Rebuilt playlist with %d tracks", len(uris)),
		}, true, nil
	}
	return s.strictRebuild(ctx, mash, uris)
}

// StrictResume works out how to continue a strict rebuild.
// seq is the order tracks must be added in. done tracks of seq are already in place.
// extras must be removed before adding seq[done:]. clear means empty the playlist first.
func StrictResume(current, desired []string, newestFirst bool) (seq []string, done int, extras []string, clear bool) {
	seq = desired
	tgt := current
	if newestFirst {
		seq = reversed(desired)
		tgt = reversed(current)
	}
	if hasDuplicates(current) {
		return seq, 0, nil, true
	}
	for done < len(tgt) && done < len(seq) && tgt[done] == seq[done] {
		done++
	}
	return seq, done, tgt[done:], false
}

func (s *Syncer) strictRebuild(ctx context.Context, mash *db.Mash, uris []string) (*SyncResult, bool, error) {
	newestFirst := mash.SortOrder == "newest_first"

	s.setProgress(mash.ID, "Checking target playlist", 0, 0)
	current, _, err := s.spotify.GetPlaylistTracks(ctx, mash.TargetPlaylistID)
	if err != nil {
		return nil, false, fmt.Errorf("target playlist: %w", err)
	}
	curURIs := itemURIs(current)
	seq, done, extras, clear := StrictResume(curURIs, uris, newestFirst)

	removed := 0
	if clear {
		s.setProgress(mash.ID, "Clearing target playlist", 0, 0)
		if err := s.spotify.ReplacePlaylistTracks(ctx, mash.TargetPlaylistID, nil, nil); err != nil {
			return nil, false, err
		}
		removed = len(curURIs)
	} else if len(extras) > 0 {
		s.setProgress(mash.ID, fmt.Sprintf("Removing %d out-of-order tracks", len(extras)), 0, 0)
		if err := s.spotify.RemoveTracks(ctx, mash.TargetPlaylistID, extras); err != nil {
			return nil, false, err
		}
		removed = len(extras)
	}

	remaining := seq[done:]
	chunk := remaining
	if s.StrictChunk > 0 && len(chunk) > s.StrictChunk {
		chunk = chunk[:s.StrictChunk]
	}
	position := -1
	if newestFirst {
		position = 0
	}
	if done > 0 {
		log.Printf("[sync:%s] strict rebuild resuming at %d/%d", mash.Name, done, len(seq))
	}
	if err := s.addOneByOne(ctx, mash, chunk, position, done, len(seq)); err != nil {
		return nil, false, err
	}

	inPlace := done + len(chunk)
	res := &SyncResult{Action: "rebuild", AddedCount: len(chunk), RemovedCount: removed}
	if inPlace < len(seq) {
		res.Action = "partial"
		res.Message = fmt.Sprintf("Strict rebuild: %d / %d tracks in place, continuing next run", inPlace, len(seq))
		return res, false, nil
	}
	res.Message = fmt.Sprintf("Strict rebuild complete: %d tracks (%d added this run)", len(seq), len(chunk))
	return res, true, nil
}

// addOneByOne adds uris one request each, spaced by StrictGap, so each gets its own timestamp.
func (s *Syncer) addOneByOne(ctx context.Context, mash *db.Mash, uris []string, position, offset, total int) error {
	for i, uri := range uris {
		if i > 0 && s.StrictGap > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(s.StrictGap):
			}
		}
		if err := s.spotify.AddTracks(ctx, mash.TargetPlaylistID, []string{uri}, position, nil); err != nil {
			return err
		}
		s.setProgress(mash.ID, "Adding tracks one by one", offset+i+1, total)
	}
	return nil
}

// InsertRun is a block of consecutive new tracks that belongs at Position in the final playlist.
type InsertRun struct {
	Position int      `json:"position"`
	URIs     []string `json:"uris"`
}

// Plan describes how to bring the target in line with desired without a rebuild.
type Plan struct {
	Remove       []string    `json:"remove"`
	Inserts      []InsertRun `json:"inserts"`
	NeedsRebuild bool        `json:"needsRebuild"`
	Reason       string      `json:"reason,omitempty"`
}

// PlanIncremental compares the target's current tracks with the desired order.
// Inserts are listed in ascending position and apply after the removals.
// Strict mode only accepts plans that keep Date added order intact.
func PlanIncremental(current, desired []string, newestFirst, strict bool) Plan {
	if hasDuplicates(current) {
		return Plan{NeedsRebuild: true, Reason: "target playlist contains duplicate tracks"}
	}
	desiredSet := toSet(desired)
	currentSet := toSet(current)

	var p Plan
	var kept []string
	for _, u := range current {
		if _, ok := desiredSet[u]; ok {
			kept = append(kept, u)
		} else {
			p.Remove = append(p.Remove, u)
		}
	}
	var expectedKept []string
	for _, u := range desired {
		if _, ok := currentSet[u]; ok {
			expectedKept = append(expectedKept, u)
		}
	}
	if !equalStrings(kept, expectedKept) {
		return Plan{NeedsRebuild: true, Reason: "existing tracks are out of order"}
	}

	for i := 0; i < len(desired); {
		if _, ok := currentSet[desired[i]]; ok {
			i++
			continue
		}
		start := i
		for i < len(desired) {
			if _, ok := currentSet[desired[i]]; ok {
				break
			}
			i++
		}
		p.Inserts = append(p.Inserts, InsertRun{Position: start, URIs: desired[start:i]})
	}

	if strict && len(p.Inserts) > 0 {
		r := p.Inserts[0]
		appendOnly := len(p.Inserts) == 1 && r.Position+len(r.URIs) == len(desired)
		prependOnly := len(p.Inserts) == 1 && r.Position == 0
		if (!newestFirst && !appendOnly) || (newestFirst && !prependOnly) {
			return Plan{NeedsRebuild: true, Reason: "new tracks belong mid-playlist, so strict mode re-adds the tail to keep Date added order"}
		}
	}
	return p
}

func (s *Syncer) incremental(ctx context.Context, mash *db.Mash, desired []db.MashTrack, info *runInfo) (*SyncResult, bool, error) {
	s.setProgress(mash.ID, "Checking target playlist", 0, 0)
	current, _, err := s.spotify.GetPlaylistTracks(ctx, mash.TargetPlaylistID)
	if err != nil {
		return nil, false, fmt.Errorf("target playlist: %w", err)
	}
	newestFirst := mash.SortOrder == "newest_first"
	plan := PlanIncremental(itemURIs(current), trackURIs(desired), newestFirst, mash.StrictAddedOrder)

	if plan.NeedsRebuild {
		log.Printf("[sync:%s] switching to rebuild: %s", mash.Name, plan.Reason)
		info.rebuilding = true
		if err := s.db.MarkMashRebuildNeeded(mash.ID); err != nil {
			return nil, false, err
		}
		return s.rebuild(ctx, mash, desired)
	}

	if len(plan.Remove) > 0 {
		s.setProgress(mash.ID, fmt.Sprintf("Removing %d tracks", len(plan.Remove)), 0, 0)
		if err := s.spotify.RemoveTracks(ctx, mash.TargetPlaylistID, plan.Remove); err != nil {
			return nil, false, err
		}
	}

	added := 0
	for _, run := range plan.Inserts {
		added += len(run.URIs)
	}
	done := 0
	for _, run := range plan.Inserts {
		if mash.StrictAddedOrder {
			// Strict plans are a single run at the end, or at the top for newest-first.
			uris, position := run.URIs, -1
			if newestFirst {
				uris, position = reversed(run.URIs), 0
			}
			if err := s.addOneByOne(ctx, mash, uris, position, done, added); err != nil {
				return nil, false, err
			}
		} else {
			offset := done
			err := s.spotify.AddTracks(ctx, mash.TargetPlaylistID, run.URIs, run.Position, func(d, _ int) {
				s.setProgress(mash.ID, "Adding tracks", offset+d, added)
			})
			if err != nil {
				return nil, false, err
			}
		}
		done += len(run.URIs)
	}

	return &SyncResult{
		Action:       "sync",
		AddedCount:   added,
		RemovedCount: len(plan.Remove),
		Message:      fmt.Sprintf("Synced: +%d added, -%d removed (%d total)", added, len(plan.Remove), len(desired)),
	}, true, nil
}

// ---- dry run ----

type DryRunTrack struct {
	TrackURI   string `json:"trackUri"`
	TrackName  string `json:"trackName"`
	ArtistName string `json:"artistName"`
	Position   int    `json:"position"`
}

type DryRunResult struct {
	Plan              string        `json:"plan"`
	Reason            string        `json:"reason,omitempty"`
	Strict            bool          `json:"strict"`
	CurrentTracks     int           `json:"currentTracks"`
	TotalTracks       int           `json:"totalTracks"`
	ToAdd             []DryRunTrack `json:"toAdd"`
	ToRemove          []DryRunTrack `json:"toRemove"`
	AlreadyInPlace    int           `json:"alreadyInPlace"`
	EstimatedRequests int           `json:"estimatedRequests"`
	EstimatedSeconds  int           `json:"estimatedSeconds"`
	Runs              int           `json:"runs"`
}

// DryRun works out what the next sync would change, without writing to Spotify.
func (s *Syncer) DryRun(ctx context.Context, mashID int64, forceRebuild bool) (*DryRunResult, error) {
	mash, err := s.db.GetMash(mashID)
	if err != nil {
		return nil, err
	}
	if mash == nil {
		return nil, fmt.Errorf("mash %d not found", mashID)
	}
	ctx = spotify.WithMash(ctx, mashID)
	snaps, _, err := s.sourceSnapshots(ctx, mash)
	if err != nil {
		return nil, err
	}
	desired, _, _, _, err := s.desiredTracks(ctx, mash, snaps)
	if err != nil {
		return nil, err
	}
	current, _, err := s.spotify.GetPlaylistTracks(ctx, mash.TargetPlaylistID)
	if err != nil {
		return nil, fmt.Errorf("target playlist: %w", err)
	}
	return BuildDryRun(mash, current, desired, forceRebuild, s.StrictGap, s.StrictChunk), nil
}

// BuildDryRun compares current and desired and estimates the cost of syncing.
func BuildDryRun(mash *db.Mash, current []spotify.PlaylistTrackItem, desired []db.MashTrack, forceRebuild bool, strictGap time.Duration, strictChunk int) *DryRunResult {
	curURIs := itemURIs(current)
	desURIs := trackURIs(desired)
	newestFirst := mash.SortOrder == "newest_first"
	strict := mash.StrictAddedOrder

	out := &DryRunResult{
		Strict:        strict,
		CurrentTracks: len(current),
		TotalTracks:   len(desired),
		ToAdd:         []DryRunTrack{},
		ToRemove:      []DryRunTrack{},
	}
	byURI := make(map[string]db.MashTrack, len(desired))
	for _, t := range desired {
		byURI[t.TrackURI] = t
	}
	curByURI := make(map[string]spotify.PlaylistTrackItem, len(current))
	for _, t := range current {
		curByURI[t.TrackURI] = t
	}
	addTrack := func(uri string) {
		t := byURI[uri]
		out.ToAdd = append(out.ToAdd, DryRunTrack{TrackURI: uri, TrackName: t.TrackName, ArtistName: t.ArtistName, Position: t.Position})
	}
	removeTrack := func(uri string) {
		t := curByURI[uri]
		out.ToRemove = append(out.ToRemove, DryRunTrack{TrackURI: uri, TrackName: t.TrackName, ArtistName: t.ArtistName, Position: -1})
	}
	batches := func(n int) int { return (n + 99) / 100 }

	plan := Plan{}
	rebuild := forceRebuild || mash.RebuildNeeded
	if !rebuild {
		plan = PlanIncremental(curURIs, desURIs, newestFirst, strict)
		rebuild = plan.NeedsRebuild
		out.Reason = plan.Reason
	} else if forceRebuild {
		out.Reason = "rebuild requested"
	} else {
		out.Reason = "a rebuild is pending"
	}

	if !rebuild {
		for _, u := range plan.Remove {
			removeTrack(u)
		}
		out.EstimatedRequests = batches(len(plan.Remove))
		for _, run := range plan.Inserts {
			for _, u := range run.URIs {
				addTrack(u)
			}
			if strict {
				out.EstimatedRequests += len(run.URIs)
			} else {
				out.EstimatedRequests += batches(len(run.URIs))
			}
		}
		out.Runs = len(plan.Inserts)
		out.AlreadyInPlace = len(desired) - len(out.ToAdd)
		out.Plan = "incremental"
		if len(out.ToAdd) == 0 && len(out.ToRemove) == 0 {
			out.Plan = "noop"
		}
		if strict {
			out.EstimatedSeconds = int((time.Duration(len(out.ToAdd)) * strictGap).Seconds())
		}
		return out
	}

	out.Plan = "rebuild"
	if !strict {
		for _, u := range desURIs {
			if _, ok := curByURI[u]; !ok {
				addTrack(u)
			}
		}
		desSet := toSet(desURIs)
		for _, u := range curURIs {
			if _, ok := desSet[u]; !ok {
				removeTrack(u)
			}
		}
		out.EstimatedRequests = max(1, batches(len(desURIs)))
		out.AlreadyInPlace = 0
		return out
	}

	seq, done, extras, clear := StrictResume(curURIs, desURIs, newestFirst)
	if clear {
		extras = curURIs
	}
	for _, u := range extras {
		removeTrack(u)
	}
	for _, u := range seq[done:] {
		addTrack(u)
	}
	out.AlreadyInPlace = done
	out.EstimatedRequests = batches(len(extras)) + len(seq) - done
	if clear {
		out.EstimatedRequests = 1 + len(seq)
	}
	out.EstimatedSeconds = int((time.Duration(len(seq)-done) * strictGap).Seconds())
	if strictChunk > 0 {
		out.Runs = (len(seq) - done + strictChunk - 1) / strictChunk
	}
	return out
}

// ---- sources & preview ----

func (s *Syncer) getSourceTracksCached(ctx context.Context, playlistID, snapshotID string) ([]spotify.PlaylistTrackItem, int, bool, error) {
	if snapshotID != "" {
		if cached, err := s.db.GetSourceCache(playlistID); err == nil && cached != nil && cached.SnapshotID == snapshotID {
			var items []spotify.PlaylistTrackItem
			if json.Unmarshal([]byte(cached.TracksJSON), &items) == nil {
				return items, cached.SkippedLocal, true, nil
			}
		}
	}
	items, skipped, err := s.spotify.GetPlaylistTracks(ctx, playlistID)
	if err != nil {
		return nil, 0, false, err
	}
	if snapshotID != "" {
		if b, err := json.Marshal(items); err == nil {
			_ = s.db.SetSourceCache(playlistID, snapshotID, string(b), skipped)
		}
	}
	return items, skipped, false, nil
}

type PreviewResult struct {
	TotalTracks    int            `json:"totalTracks"`
	DuplicateCount int            `json:"duplicateCount"`
	SkippedLocal   int            `json:"skippedLocal"`
	Tracks         []db.MashTrack `json:"tracks"`
}

func (s *Syncer) Preview(ctx context.Context, sourceIDs []string, dedupeMode, sortOrder string, maxAgeDays int) (*PreviewResult, error) {
	sources := make([]db.MashSource, len(sourceIDs))
	for i, id := range sourceIDs {
		sources[i] = db.MashSource{SourcePlaylistID: id, SourcePlaylistName: id}
	}
	snaps, _, err := s.sourceSnapshots(ctx, &db.Mash{Sources: sources})
	if err != nil {
		return nil, err
	}

	sourceTracks := make(map[string][]spotify.PlaylistTrackItem, len(sourceIDs))
	skippedTotal := 0
	for _, id := range sourceIDs {
		items, skipped, _, err := s.getSourceTracksCached(ctx, id, snaps[id].SnapshotID)
		if err != nil {
			return nil, err
		}
		sourceTracks[id] = items
		skippedTotal += skipped
	}
	merged, dupCount := MergeAndSortTracksWithOptions(sourceTracks, dedupeMode, sortOrder, maxAgeDays, time.Now())
	return &PreviewResult{
		TotalTracks:    len(merged),
		DuplicateCount: dupCount,
		SkippedLocal:   skippedTotal,
		Tracks:         merged,
	}, nil
}

// ---- notifications & description ----

func (s *Syncer) notifyIfEnabled(ctx context.Context, isErr bool, title, msg string) {
	cfg, err := s.GetNtfySettings()
	if err != nil || cfg.URL == "" {
		return
	}
	if isErr && !cfg.OnError {
		return
	}
	if !isErr && !cfg.OnChanges {
		return
	}
	priority := "default"
	tags := "musical_note"
	if isErr {
		priority = "high"
		tags = "warning"
	}
	if ctx.Err() != nil {
		ctx = context.Background()
	}
	if err := s.SendNtfy(ctx, cfg.URL, title, msg, priority, tags); err != nil {
		log.Printf("[ntfy] send failed: %v", err)
	}
}

func renderDescription(mash *db.Mash, trackCount int) string {
	tpl := mash.DescriptionTemplate
	if strings.TrimSpace(tpl) == "" {
		tpl = db.DefaultDescriptionTemplate
	}
	names := make([]string, 0, len(mash.Sources))
	for _, src := range mash.Sources {
		names = append(names, src.SourcePlaylistName)
	}
	r := strings.NewReplacer(
		"{name}", mash.Name,
		"{sources}", strings.Join(names, ", "),
		"{count}", fmt.Sprintf("%d", trackCount),
		"{date}", time.Now().Format("2006-01-02"),
	)
	return r.Replace(tpl)
}

// ---- merge ----

// MergeAndSortTracks deduplicates and sorts oldest first by original added date.
func MergeAndSortTracks(sourceTracks map[string][]spotify.PlaylistTrackItem, dedupeMode string) ([]db.MashTrack, int) {
	return MergeAndSortTracksWithOptions(sourceTracks, dedupeMode, "oldest_first", 0, time.Now())
}

// MergeAndSortTracksWithOptions deduplicates tracks across sources, drops tracks
// older than maxAgeDays (0 keeps all) and sorts by sortOrder.
func MergeAndSortTracksWithOptions(sourceTracks map[string][]spotify.PlaylistTrackItem, dedupeMode, sortOrder string, maxAgeDays int, now time.Time) ([]db.MashTrack, int) {
	type entry struct {
		track db.MashTrack
		ts    time.Time
		hasTS bool
	}

	byURI := make(map[string]entry)
	totalInput := 0

	var cutoff time.Time
	if maxAgeDays > 0 {
		cutoff = now.Add(-time.Duration(maxAgeDays) * 24 * time.Hour)
	}

	// Sorted source IDs keep exact-timestamp ties deterministic.
	sourceIDs := make([]string, 0, len(sourceTracks))
	for id := range sourceTracks {
		sourceIDs = append(sourceIDs, id)
	}
	sort.Strings(sourceIDs)

	for _, srcID := range sourceIDs {
		for _, item := range sourceTracks[srcID] {
			ts, err := time.Parse(time.RFC3339, item.AddedAt)
			hasTS := err == nil
			if maxAgeDays > 0 && hasTS && ts.Before(cutoff) {
				continue
			}
			totalInput++

			candidate := entry{
				track: db.MashTrack{
					TrackURI:         item.TrackURI,
					TrackName:        item.TrackName,
					ArtistName:       item.ArtistName,
					OriginalAddedAt:  item.AddedAt,
					SourcePlaylistID: srcID,
				},
				ts:    ts,
				hasTS: hasTS,
			}

			existing, exists := byURI[item.TrackURI]
			if !exists {
				byURI[item.TrackURI] = candidate
				continue
			}

			replace := false
			if dedupeMode == "latest" {
				replace = candidate.hasTS && (!existing.hasTS || candidate.ts.After(existing.ts))
			} else {
				replace = candidate.hasTS && (!existing.hasTS || candidate.ts.Before(existing.ts))
			}
			if replace {
				byURI[item.TrackURI] = candidate
			}
		}
	}

	entries := make([]entry, 0, len(byURI))
	for _, e := range byURI {
		entries = append(entries, e)
	}

	newestFirst := sortOrder == "newest_first"
	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.hasTS && b.hasTS {
			if !a.ts.Equal(b.ts) {
				if newestFirst {
					return a.ts.After(b.ts)
				}
				return a.ts.Before(b.ts)
			}
		} else if a.hasTS != b.hasTS {
			return a.hasTS
		}
		if a.track.OriginalAddedAt != b.track.OriginalAddedAt {
			if newestFirst {
				return a.track.OriginalAddedAt > b.track.OriginalAddedAt
			}
			return a.track.OriginalAddedAt < b.track.OriginalAddedAt
		}
		return a.track.TrackURI < b.track.TrackURI
	})

	result := make([]db.MashTrack, len(entries))
	for i, e := range entries {
		e.track.Position = i
		result[i] = e.track
	}
	return result, totalInput - len(result)
}

// ---- helpers ----

func reversed(in []string) []string {
	out := make([]string, len(in))
	for i, v := range in {
		out[len(in)-1-i] = v
	}
	return out
}

func hasDuplicates(in []string) bool {
	seen := make(map[string]struct{}, len(in))
	for _, v := range in {
		if _, ok := seen[v]; ok {
			return true
		}
		seen[v] = struct{}{}
	}
	return false
}

func toSet(in []string) map[string]struct{} {
	out := make(map[string]struct{}, len(in))
	for _, v := range in {
		out[v] = struct{}{}
	}
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
