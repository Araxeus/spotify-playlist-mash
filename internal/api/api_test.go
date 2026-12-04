package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Araxeus/spotify-playlist-mash/internal/db"
	"github.com/Araxeus/spotify-playlist-mash/internal/spotify"
	"github.com/Araxeus/spotify-playlist-mash/internal/syncer"
)

func newTestHandler(t *testing.T, password string) (http.Handler, *db.DB) {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	sp := spotify.NewClient(d)
	mux := http.NewServeMux()
	NewServer(context.Background(), d, sp, syncer.New(d, sp), "http://127.0.0.1:8080/api/auth/callback").RegisterRoutes(mux)
	return Protect(mux, password), d
}

func do(h http.Handler, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestProtectBlocksCrossSiteWrites(t *testing.T) {
	h, _ := newTestHandler(t, "")
	body := `{"paused":true}`

	if rec := do(h, "POST", "/api/settings/scheduler", body, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("missing header: got %d", rec.Code)
	}
	if rec := do(h, "POST", "/api/settings/scheduler", body, map[string]string{ClientHeader: "1", "Sec-Fetch-Site": "cross-site"}); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site: got %d", rec.Code)
	}
	if rec := do(h, "POST", "/api/settings/scheduler", body, map[string]string{ClientHeader: "1", "Sec-Fetch-Site": "same-origin"}); rec.Code != http.StatusOK {
		t.Fatalf("same-origin: got %d %s", rec.Code, rec.Body)
	}
	if rec := do(h, "GET", "/api/health", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("GET without header: got %d", rec.Code)
	}
}

func TestProtectRequiresPassword(t *testing.T) {
	h, _ := newTestHandler(t, "hunter2")
	if rec := do(h, "GET", "/api/status", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no auth: got %d", rec.Code)
	}
	if rec := do(h, "GET", "/api/health", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("health should stay open: got %d", rec.Code)
	}
	req := httptest.NewRequest("GET", "/api/status", nil)
	req.SetBasicAuth("mash", "hunter2")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("with auth: got %d", rec.Code)
	}
}

func TestOAuthCallbackRequiresState(t *testing.T) {
	h, _ := newTestHandler(t, "")
	rec := do(h, "GET", "/api/auth/callback?code=abc", "", nil)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "state") {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
}

func TestRejectsMashTargetsAsSources(t *testing.T) {
	h, d := newTestHandler(t, "")
	existing, err := d.CreateMash(db.MashInput{
		Name: "metal-rap", TargetPlaylistID: "metalrap", SyncIntervalSec: 300, DedupeMode: "earliest", Enabled: true,
		Sources: []db.MashSourceInput{{SourcePlaylistID: "metal", SourcePlaylistName: "metal"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	hdr := map[string]string{ClientHeader: "1"}

	other := `{"name":"everything","targetPlaylistId":"everything","sources":[{"sourcePlaylistId":"metalrap","sourcePlaylistName":"metal-rap"}]}`
	if rec := do(h, "POST", "/api/mashes", other, hdr); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "another mash") {
		t.Fatalf("other mash target: got %d %s", rec.Code, rec.Body)
	}

	self := `{"name":"metal-rap","targetPlaylistId":"metalrap","sources":[{"sourcePlaylistId":"metalrap","sourcePlaylistName":"metal-rap"}]}`
	path := "/api/mashes/" + strconv.FormatInt(existing.ID, 10)
	if rec := do(h, "PUT", path, self, hdr); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "own target") {
		t.Fatalf("own target: got %d %s", rec.Code, rec.Body)
	}
}
