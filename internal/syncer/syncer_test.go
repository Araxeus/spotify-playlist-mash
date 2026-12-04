package syncer

import (
	"testing"
	"time"

	"github.com/Araxeus/spotify-playlist-mash/internal/spotify"
)

func TestMergeAndSortTracksChronologicalAndDedupe(t *testing.T) {
	sources := map[string][]spotify.PlaylistTrackItem{
		"metal": {
			{TrackURI: "spotify:track:m2", TrackName: "Metal 2", AddedAt: "2024-03-10T10:00:00Z"},
			{TrackURI: "spotify:track:shared", TrackName: "Shared", AddedAt: "2024-02-01T12:00:00Z"},
			{TrackURI: "spotify:track:m1", TrackName: "Metal 1", AddedAt: "2024-01-05T08:00:00Z"},
		},
		"rap": {
			{TrackURI: "spotify:track:r1", TrackName: "Rap 1", AddedAt: "2024-01-20T09:00:00Z"},
			{TrackURI: "spotify:track:shared", TrackName: "Shared", AddedAt: "2024-04-01T15:00:00Z"},
		},
	}

	// Earliest dedupe mode: "shared" should stay at 2024-02-01 (index 2).
	earliest, dupCount := MergeAndSortTracks(sources, "earliest")
	if dupCount != 1 {
		t.Fatalf("expected 1 duplicate, got %d", dupCount)
	}
	wantEarliest := []string{
		"spotify:track:m1",
		"spotify:track:r1",
		"spotify:track:shared",
		"spotify:track:m2",
	}
	if len(earliest) != len(wantEarliest) {
		t.Fatalf("expected %d tracks, got %d", len(wantEarliest), len(earliest))
	}
	for i, want := range wantEarliest {
		if earliest[i].TrackURI != want {
			t.Errorf("earliest[%d] = %s, want %s", i, earliest[i].TrackURI, want)
		}
		if earliest[i].Position != i {
			t.Errorf("earliest[%d].Position = %d, want %d", i, earliest[i].Position, i)
		}
	}

	// Latest dedupe mode: "shared" should move to 2024-04-01 (index 3).
	latest, _ := MergeAndSortTracks(sources, "latest")
	wantLatest := []string{
		"spotify:track:m1",
		"spotify:track:r1",
		"spotify:track:m2",
		"spotify:track:shared",
	}
	for i, want := range wantLatest {
		if latest[i].TrackURI != want {
			t.Errorf("latest[%d] = %s, want %s", i, latest[i].TrackURI, want)
		}
	}
}

func TestMergeAndSortTracksNewestFirstAndMaxAge(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	sources := map[string][]spotify.PlaylistTrackItem{
		"p1": {
			{TrackURI: "spotify:track:old", AddedAt: "2026-01-01T00:00:00Z"},
			{TrackURI: "spotify:track:mid", AddedAt: "2026-11-20T00:00:00Z"},
			{TrackURI: "spotify:track:new", AddedAt: "2026-12-01T00:00:00Z"},
		},
	}

	got, _ := MergeAndSortTracksWithOptions(sources, "earliest", "newest_first", 30, now)
	want := []string{"spotify:track:new", "spotify:track:mid"}
	if len(got) != len(want) {
		t.Fatalf("expected %d tracks within 30d, got %d", len(want), len(got))
	}
	for i, w := range want {
		if got[i].TrackURI != w {
			t.Errorf("got[%d] = %s, want %s", i, got[i].TrackURI, w)
		}
	}
}

func TestIsWithinActiveHours(t *testing.T) {
	loc := time.Local
	day := func(h int) time.Time {
		return time.Date(2026, 12, 3, h, 30, 0, 0, loc)
	}

	if !IsWithinActiveHours(day(3), ActiveHoursSettings{Enabled: false, StartHour: 8, EndHour: 23}) {
		t.Error("expected disabled active hours to allow 03:30")
	}

	daytime := ActiveHoursSettings{Enabled: true, StartHour: 8, EndHour: 23}
	if IsWithinActiveHours(day(7), daytime) {
		t.Error("expected 07:30 to be outside 08:00-23:00")
	}
	if !IsWithinActiveHours(day(8), daytime) || !IsWithinActiveHours(day(22), daytime) {
		t.Error("expected 08:30 and 22:30 to be inside 08:00-23:00")
	}
	if IsWithinActiveHours(day(23), daytime) {
		t.Error("expected 23:30 to be outside 08:00-23:00")
	}

	overnight := ActiveHoursSettings{Enabled: true, StartHour: 22, EndHour: 6}
	if !IsWithinActiveHours(day(23), overnight) || !IsWithinActiveHours(day(2), overnight) {
		t.Error("expected 23:30 and 02:30 to be inside 22:00-06:00")
	}
	if IsWithinActiveHours(day(12), overnight) {
		t.Error("expected 12:30 to be outside 22:00-06:00")
	}
}

func TestPlanIncremental(t *testing.T) {
	cases := []struct {
		name        string
		current     []string
		desired     []string
		newestFirst bool
		strict      bool
		rebuild     bool
		remove      []string
		inserts     []InsertRun
	}{
		{name: "noop", current: []string{"a", "b"}, desired: []string{"a", "b"}},
		{name: "append", current: []string{"a"}, desired: []string{"a", "b", "c"}, inserts: []InsertRun{{Position: 1, URIs: []string{"b", "c"}}}},
		{name: "middle and remove", current: []string{"a", "x", "c"}, desired: []string{"a", "b", "c", "d"}, remove: []string{"x"},
			inserts: []InsertRun{{Position: 1, URIs: []string{"b"}}, {Position: 3, URIs: []string{"d"}}}},
		{name: "reordered", current: []string{"b", "a"}, desired: []string{"a", "b"}, rebuild: true},
		{name: "duplicates", current: []string{"a", "a"}, desired: []string{"a"}, rebuild: true},
		{name: "strict append ok", current: []string{"a"}, desired: []string{"a", "b"}, strict: true, inserts: []InsertRun{{Position: 1, URIs: []string{"b"}}}},
		{name: "strict middle rebuilds", current: []string{"a", "c"}, desired: []string{"a", "b", "c"}, strict: true, rebuild: true},
		{name: "strict newest prepend ok", current: []string{"b", "a"}, desired: []string{"c", "b", "a"}, newestFirst: true, strict: true,
			inserts: []InsertRun{{Position: 0, URIs: []string{"c"}}}},
		{name: "strict newest append rebuilds", current: []string{"c", "b"}, desired: []string{"c", "b", "a"}, newestFirst: true, strict: true, rebuild: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := PlanIncremental(tc.current, tc.desired, tc.newestFirst, tc.strict)
			if p.NeedsRebuild != tc.rebuild {
				t.Fatalf("NeedsRebuild = %v (%s), want %v", p.NeedsRebuild, p.Reason, tc.rebuild)
			}
			if tc.rebuild {
				return
			}
			if !equalStrings(p.Remove, tc.remove) {
				t.Errorf("Remove = %v, want %v", p.Remove, tc.remove)
			}
			if len(p.Inserts) != len(tc.inserts) {
				t.Fatalf("Inserts = %+v, want %+v", p.Inserts, tc.inserts)
			}
			for i := range p.Inserts {
				if p.Inserts[i].Position != tc.inserts[i].Position || !equalStrings(p.Inserts[i].URIs, tc.inserts[i].URIs) {
					t.Errorf("Inserts[%d] = %+v, want %+v", i, p.Inserts[i], tc.inserts[i])
				}
			}
		})
	}
}

func TestStrictResume(t *testing.T) {
	seq, done, extras, clear := StrictResume([]string{"a", "b", "x"}, []string{"a", "b", "c"}, false)
	if done != 2 || !equalStrings(extras, []string{"x"}) || clear || !equalStrings(seq, []string{"a", "b", "c"}) {
		t.Fatalf("oldest-first: seq=%v done=%d extras=%v clear=%v", seq, done, extras, clear)
	}
	// Newest-first fills from the bottom, so the tail of the target is what is already in place.
	seq, done, extras, _ = StrictResume([]string{"b", "a"}, []string{"c", "b", "a"}, true)
	if done != 2 || len(extras) != 0 || !equalStrings(seq, []string{"a", "b", "c"}) {
		t.Fatalf("newest-first: seq=%v done=%d extras=%v", seq, done, extras)
	}
	if _, _, _, clear := StrictResume([]string{"a", "a"}, []string{"a"}, false); !clear {
		t.Fatal("duplicates should force a clear")
	}
}

func TestRetryDelay(t *testing.T) {
	interval := 15 * time.Minute
	want := []time.Duration{0, 30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 15 * time.Minute, 15 * time.Minute}
	for n, w := range want {
		if got := RetryDelay(n, interval); got != w {
			t.Errorf("RetryDelay(%d) = %s, want %s", n, got, w)
		}
	}
	if got := RetryDelay(50, time.Minute); got != 10*time.Minute {
		t.Errorf("short interval should still back off to 10m, got %s", got)
	}
}
