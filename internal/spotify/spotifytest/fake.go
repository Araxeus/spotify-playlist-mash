// Package spotifytest provides an in-memory fake of the Spotify Web API endpoints this app uses.
package spotifytest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"
)

type Track struct {
	URI     string
	Name    string
	AddedAt string
}

type Playlist struct {
	ID       string
	Name     string
	OwnerID  string
	Snapshot int
	Tracks   []Track
}

type Call struct {
	Method string
	Path   string
	Body   map[string]any
}

type Fake struct {
	Server *httptest.Server

	mu        sync.Mutex
	playlists map[string]*Playlist
	calls     []Call
	clock     time.Time
}

func New() *Fake {
	f := &Fake{
		playlists: make(map[string]*Playlist),
		clock:     time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	f.Server = httptest.NewServer(http.HandlerFunc(f.handle))
	return f
}

func (f *Fake) Close() { f.Server.Close() }

// APIBase is the URL to pass to Client.SetBaseURLs.
func (f *Fake) APIBase() string { return f.Server.URL + "/v1" }

func (f *Fake) AddPlaylist(id, name string, tracks ...Track) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.playlists[id] = &Playlist{ID: id, Name: name, OwnerID: "me", Snapshot: 1, Tracks: tracks}
}

// AppendToPlaylist adds tracks to a source playlist as a user would, bumping its snapshot.
func (f *Fake) AppendToPlaylist(id string, tracks ...Track) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.playlists[id]
	p.Tracks = append(p.Tracks, tracks...)
	p.Snapshot++
}

func (f *Fake) URIs(id string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.playlists[id]
	if !ok {
		return nil
	}
	out := make([]string, len(p.Tracks))
	for i, t := range p.Tracks {
		out[i] = t.URI
	}
	return out
}

// Calls returns recorded write calls (POST, PUT, DELETE) to playlist items.
func (f *Fake) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Call(nil), f.calls...)
}

func (f *Fake) ResetCalls() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = nil
}

func (f *Fake) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	path := r.URL.Path
	var body map[string]any
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}

	switch {
	case path == "/api/token":
		writeJSON(w, map[string]any{"access_token": "tok", "token_type": "Bearer", "expires_in": 3600})
	case path == "/v1/me":
		writeJSON(w, map[string]any{"id": "me", "display_name": "Me"})
	case path == "/v1/me/albums":
		writeJSON(w, map[string]any{"items": []any{}, "next": ""})
	case path == "/v1/me/playlists" && r.Method == http.MethodGet:
		items := []any{}
		for _, p := range f.playlists {
			items = append(items, f.summary(p))
		}
		writeJSON(w, map[string]any{"items": items, "next": ""})
	case strings.HasPrefix(path, "/v1/playlists/"):
		rest := strings.TrimPrefix(path, "/v1/playlists/")
		id, sub, _ := strings.Cut(rest, "/")
		p, ok := f.playlists[id]
		if !ok {
			http.Error(w, `{"error":{"status":404,"message":"Not found."}}`, http.StatusNotFound)
			return
		}
		if sub == "" {
			if r.Method == http.MethodPut {
				return
			}
			writeJSON(w, f.summary(p))
			return
		}
		f.handleItems(w, r, p, body)
	default:
		http.Error(w, "unexpected "+r.Method+" "+path, http.StatusNotImplemented)
	}
}

func (f *Fake) summary(p *Playlist) map[string]any {
	return map[string]any{
		"id":          p.ID,
		"name":        p.Name,
		"snapshot_id": fmt.Sprintf("%s-%d", p.ID, p.Snapshot),
		"owner":       map[string]any{"id": p.OwnerID, "display_name": p.OwnerID},
		"items":       map[string]any{"total": len(p.Tracks)},
	}
}

func (f *Fake) handleItems(w http.ResponseWriter, r *http.Request, p *Playlist, body map[string]any) {
	if r.Method != http.MethodGet {
		f.calls = append(f.calls, Call{Method: r.Method, Path: r.URL.Path, Body: body})
		p.Snapshot++
	}
	switch r.Method {
	case http.MethodGet:
		items := make([]any, len(p.Tracks))
		for i, t := range p.Tracks {
			items[i] = map[string]any{
				"added_at": t.AddedAt,
				"item": map[string]any{
					"uri":     t.URI,
					"name":    t.Name,
					"artists": []any{map[string]any{"name": "Artist"}},
				},
			}
		}
		writeJSON(w, map[string]any{"items": items, "next": ""})
	case http.MethodPut:
		p.Tracks = f.newTracks(toStrings(body["uris"]))
		writeJSON(w, map[string]any{"snapshot_id": "x"})
	case http.MethodPost:
		added := f.newTracks(toStrings(body["uris"]))
		pos := len(p.Tracks)
		if v, ok := body["position"].(float64); ok {
			pos = int(v)
		}
		pos = min(pos, len(p.Tracks))
		tail := append([]Track{}, p.Tracks[pos:]...)
		p.Tracks = append(append(p.Tracks[:pos], added...), tail...)
		writeJSON(w, map[string]any{"snapshot_id": "x"})
	case http.MethodDelete:
		drop := map[string]bool{}
		if items, ok := body["items"].([]any); ok {
			for _, it := range items {
				if m, ok := it.(map[string]any); ok {
					drop[fmt.Sprint(m["uri"])] = true
				}
			}
		}
		kept := p.Tracks[:0]
		for _, t := range p.Tracks {
			if !drop[t.URI] {
				kept = append(kept, t)
			}
		}
		p.Tracks = kept
		writeJSON(w, map[string]any{"snapshot_id": "x"})
	}
}

// newTracks stamps added tracks with a fake clock that advances one second per request.
func (f *Fake) newTracks(uris []string) []Track {
	f.clock = f.clock.Add(time.Second)
	out := make([]Track, len(uris))
	for i, u := range uris {
		out[i] = Track{URI: u, Name: u, AddedAt: f.clock.Format(time.RFC3339)}
	}
	return out
}

func toStrings(v any) []string {
	arr, _ := v.([]any)
	out := make([]string, 0, len(arr))
	for _, x := range arr {
		out = append(out, fmt.Sprint(x))
	}
	return out
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
