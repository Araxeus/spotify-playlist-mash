package api

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Araxeus/spotify-playlist-mash/internal/db"
	"github.com/Araxeus/spotify-playlist-mash/internal/spotify"
	"github.com/Araxeus/spotify-playlist-mash/internal/syncer"
)

// ClientHeader must be sent on every state-changing API request. Browsers cannot
// add it cross-site without a CORS preflight, which this server never approves.
const ClientHeader = "X-Mash-Client"

type Server struct {
	ctx          context.Context
	db           *db.DB
	spotify      *spotify.Client
	syncer       *syncer.Syncer
	defaultRedir string

	// Version is the build version reported by /api/health.
	Version string
}

func NewServer(ctx context.Context, database *db.DB, sp *spotify.Client, sy *syncer.Syncer, defaultRedirectURI string) *Server {
	return &Server{
		ctx:          ctx,
		db:           database,
		spotify:      sp,
		syncer:       sy,
		defaultRedir: defaultRedirectURI,
	}
}

func (s *Server) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/health", s.handleHealth)
	mux.HandleFunc("GET /api/status", s.handleStatus)
	mux.HandleFunc("GET /api/auth/status", s.handleAuthStatus)
	mux.HandleFunc("POST /api/auth/credentials", s.handleSaveCredentials)
	mux.HandleFunc("GET /api/auth/url", s.handleAuthURL)
	mux.HandleFunc("GET /api/auth/callback", s.handleAuthCallback)
	mux.HandleFunc("POST /api/auth/manual-callback", s.handleManualCallback)
	mux.HandleFunc("POST /api/auth/disconnect", s.handleDisconnect)

	mux.HandleFunc("GET /api/playlists", s.handleListPlaylists)
	mux.HandleFunc("GET /api/search", s.handleSearchSources)
	mux.HandleFunc("POST /api/preview", s.handlePreview)

	mux.HandleFunc("GET /api/mashes", s.handleListMashes)
	mux.HandleFunc("POST /api/mashes", s.handleCreateMash)
	mux.HandleFunc("POST /api/mashes/sync-all", s.handleSyncAll)
	mux.HandleFunc("PUT /api/mashes/{id}", s.handleUpdateMash)
	mux.HandleFunc("DELETE /api/mashes/{id}", s.handleDeleteMash)
	mux.HandleFunc("POST /api/mashes/{id}/toggle", s.handleToggleMash)
	mux.HandleFunc("POST /api/mashes/{id}/sync", s.handleSyncMash)
	mux.HandleFunc("POST /api/mashes/{id}/cancel", s.handleCancelMash)
	mux.HandleFunc("POST /api/mashes/{id}/dry-run", s.handleDryRun)
	mux.HandleFunc("GET /api/mashes/{id}/tracks", s.handleListMashTracks)
	mux.HandleFunc("GET /api/mashes/{id}/logs", s.handleListSyncLogs)

	mux.HandleFunc("GET /api/settings/ntfy", s.handleGetNtfy)
	mux.HandleFunc("POST /api/settings/ntfy", s.handleSaveNtfy)
	mux.HandleFunc("POST /api/settings/ntfy/test", s.handleTestNtfy)
	mux.HandleFunc("GET /api/settings/sync-hours", s.handleGetSyncHours)
	mux.HandleFunc("POST /api/settings/sync-hours", s.handleSaveSyncHours)
	mux.HandleFunc("GET /api/settings/budget", s.handleGetBudget)
	mux.HandleFunc("POST /api/settings/budget", s.handleSaveBudget)
	mux.HandleFunc("POST /api/settings/scheduler", s.handleSaveScheduler)
	mux.HandleFunc("GET /api/backup", s.handleBackupDB)
	mux.HandleFunc("POST /api/backup/import", s.handleImportDB)
}

// ---- security ----

// Protect wraps the whole app. It blocks cross-site writes to the API and, when
// password is set, requires HTTP Basic auth everywhere except the health check.
func Protect(next http.Handler, password string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if password != "" && r.URL.Path != "/api/health" {
			_, pass, ok := r.BasicAuth()
			if !ok || subtle.ConstantTimeCompare([]byte(pass), []byte(password)) != 1 {
				w.Header().Set("WWW-Authenticate", `Basic realm="Spotify Playlist Mash", charset="UTF-8"`)
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
		}
		if strings.HasPrefix(r.URL.Path, "/api/") && !isSafeMethod(r.Method) {
			if r.Header.Get("Sec-Fetch-Site") == "cross-site" || r.Header.Get(ClientHeader) == "" {
				writeErr(w, http.StatusForbidden, errors.New("cross-site request blocked"))
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func isSafeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// ---- status ----

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": s.Version})
}

func (s *Server) statusPayload() map[string]any {
	formatTime := func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.UTC().Format(time.RFC3339)
	}
	return map[string]any{
		"rateLimitUntil":  formatTime(s.spotify.RateLimitUntil()),
		"pausedUntil":     formatTime(s.spotify.PausedUntil()),
		"schedulerPaused": s.syncer.SchedulerPaused(),
		"usage":           s.spotify.Usage(),
	}
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.statusPayload())
}

// ---- auth ----

func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	creds, err := s.spotify.GetCredentials()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	redir := creds.RedirectURI
	if redir == "" {
		redir = s.defaultRedir
	}
	refreshTok, _ := s.db.GetSetting("spotify_refresh_token")
	userID, _ := s.db.GetSetting("spotify_user_id")
	userName, _ := s.db.GetSetting("spotify_user_name")
	rateLimitUntil := ""
	if until := s.spotify.RateLimitUntil(); !until.IsZero() {
		rateLimitUntil = until.Format(time.RFC3339)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"configured":      creds.ClientID != "" && creds.ClientSecret != "",
		"authenticated":   refreshTok != "",
		"clientId":        creds.ClientID,
		"hasClientSecret": creds.ClientSecret != "",
		"redirectUri":     redir,
		"userId":          userID,
		"userName":        userName,
		"rateLimitUntil":  rateLimitUntil,
	})
}

func (s *Server) handleSaveCredentials(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ClientID     string `json:"clientId"`
		ClientSecret string `json:"clientSecret"`
		RedirectURI  string `json:"redirectUri"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if strings.TrimSpace(body.ClientID) == "" {
		writeErr(w, http.StatusBadRequest, errors.New("clientId is required"))
		return
	}
	if strings.TrimSpace(body.RedirectURI) == "" {
		body.RedirectURI = s.defaultRedir
	}
	if err := s.spotify.SaveCredentials(spotify.Credentials{
		ClientID:     body.ClientID,
		ClientSecret: body.ClientSecret,
		RedirectURI:  body.RedirectURI,
	}); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleAuthURL(w http.ResponseWriter, r *http.Request) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	state := hex.EncodeToString(b)
	creds, _ := s.spotify.GetCredentials()
	if creds.RedirectURI == "" {
		_ = s.db.SetSetting("oauth_redirect_uri", s.defaultRedir)
	}
	authURL, err := s.spotify.AuthURL(state)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"url": authURL})
}

func (s *Server) handleAuthCallback(w http.ResponseWriter, r *http.Request) {
	if errMsg := r.URL.Query().Get("error"); errMsg != "" {
		http.Error(w, "Spotify authorization failed: "+errMsg, http.StatusBadRequest)
		return
	}
	code := r.URL.Query().Get("code")
	state := r.URL.Query().Get("state")
	if code == "" {
		http.Error(w, "Missing authorization code", http.StatusBadRequest)
		return
	}
	// A plain GET can be triggered by any site, so the state is mandatory here.
	if err := s.spotify.ExchangeCode(r.Context(), code, state, true); err != nil {
		http.Error(w, "Token exchange failed: "+err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/", http.StatusFound)
}

func (s *Server) handleManualCallback(w http.ResponseWriter, r *http.Request) {
	var body struct {
		CallbackURL string `json:"callbackUrl"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	raw := strings.TrimSpace(body.CallbackURL)
	if raw == "" {
		writeErr(w, http.StatusBadRequest, errors.New("callbackUrl is required"))
		return
	}

	var code, state string
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		u, err := url.Parse(raw)
		if err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid URL: %w", err))
			return
		}
		if errMsg := u.Query().Get("error"); errMsg != "" {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("spotify returned error: %s", errMsg))
			return
		}
		code = u.Query().Get("code")
		state = u.Query().Get("state")
	} else {
		code = raw
	}

	if code == "" {
		writeErr(w, http.StatusBadRequest, errors.New("could not find authorization code in URL"))
		return
	}
	// A bare pasted code has no state. Protect() already blocks cross-site POSTs.
	if err := s.spotify.ExchangeCode(r.Context(), code, state, false); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleDisconnect(w http.ResponseWriter, r *http.Request) {
	s.syncer.CancelAll()
	if err := s.spotify.Disconnect(); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---- library ----

func (s *Server) handleListPlaylists(w http.ResponseWriter, r *http.Request) {
	forceRefresh := r.URL.Query().Get("refresh") == "true"
	playlists, cached, err := s.spotify.ListLibraryCached(r.Context(), forceRefresh)
	if err != nil {
		if len(playlists) > 0 {
			writeJSON(w, http.StatusOK, map[string]any{
				"playlists": playlists,
				"cached":    true,
				"warning":   err.Error(),
			})
			return
		}
		writeErr(w, statusFor(err), err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"playlists": playlists,
		"cached":    cached,
	})
}

func (s *Server) handleSearchSources(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeJSON(w, http.StatusOK, map[string]any{"results": []any{}})
		return
	}
	results, err := s.spotify.SearchSources(r.Context(), q)
	if err != nil {
		writeErr(w, statusFor(err), err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

func (s *Server) handlePreview(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SourcePlaylistIDs []string `json:"sourcePlaylistIds"`
		DedupeMode        string   `json:"dedupeMode"`
		SortOrder         string   `json:"sortOrder"`
		MaxAgeDays        int      `json:"maxAgeDays"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if len(body.SourcePlaylistIDs) == 0 {
		writeErr(w, http.StatusBadRequest, errors.New("at least one source playlist is required"))
		return
	}
	if body.DedupeMode != "latest" {
		body.DedupeMode = "earliest"
	}
	if body.SortOrder != "newest_first" {
		body.SortOrder = "oldest_first"
	}
	body.MaxAgeDays = max(body.MaxAgeDays, 0)
	res, err := s.syncer.Preview(r.Context(), body.SourcePlaylistIDs, body.DedupeMode, body.SortOrder, body.MaxAgeDays)
	if err != nil {
		writeErr(w, statusFor(err), err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// ---- mashes ----

type mashDTO struct {
	db.Mash
	State    string           `json:"state"`
	Running  bool             `json:"running"`
	Progress *syncer.Progress `json:"progress,omitempty"`
	Calls24h int              `json:"calls24h"`
}

func (s *Server) toDTO(m db.Mash, perMash map[int64]int) mashDTO {
	st := s.syncer.Status(m.ID)
	return mashDTO{
		Mash:     m,
		State:    st.State,
		Running:  st.State == "running",
		Progress: st.Progress,
		Calls24h: perMash[m.ID],
	}
}

func (s *Server) handleListMashes(w http.ResponseWriter, r *http.Request) {
	mashes, err := s.db.ListMashes()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	status := s.statusPayload()
	perMash := status["usage"].(spotify.Usage).PerMash
	out := make([]mashDTO, len(mashes))
	for i, m := range mashes {
		out[i] = s.toDTO(m, perMash)
	}
	writeJSON(w, http.StatusOK, map[string]any{"mashes": out, "status": status})
}

type mashRequest struct {
	Name                      string               `json:"name"`
	CreateTargetPlaylist      bool                 `json:"createTargetPlaylist"`
	TargetPlaylistID          string               `json:"targetPlaylistId"`
	TargetPlaylistName        string               `json:"targetPlaylistName"`
	TargetPublic              bool                 `json:"targetPublic"`
	SyncIntervalSec           int                  `json:"syncIntervalSec"`
	DedupeMode                string               `json:"dedupeMode"`
	SortOrder                 string               `json:"sortOrder"`
	MaxAgeDays                int                  `json:"maxAgeDays"`
	StrictAddedOrder          bool                 `json:"strictAddedOrder"`
	AutoRebuildOnSourceChange bool                 `json:"autoRebuildOnSourceChange"`
	UpdateDescription         bool                 `json:"updateDescription"`
	DescriptionTemplate       string               `json:"descriptionTemplate"`
	Enabled                   bool                 `json:"enabled"`
	Sources                   []db.MashSourceInput `json:"sources"`
	SyncImmediately           bool                 `json:"syncImmediately"`
}

func (b *mashRequest) normalize() {
	b.Name = strings.TrimSpace(b.Name)
	b.TargetPlaylistID = strings.TrimSpace(b.TargetPlaylistID)
	b.TargetPlaylistName = strings.TrimSpace(b.TargetPlaylistName)
	b.DescriptionTemplate = strings.TrimSpace(b.DescriptionTemplate)
	if b.SyncIntervalSec < 30 {
		b.SyncIntervalSec = 300
	}
	if b.DedupeMode != "latest" {
		b.DedupeMode = "earliest"
	}
	if b.SortOrder != "newest_first" {
		b.SortOrder = "oldest_first"
	}
	b.MaxAgeDays = max(b.MaxAgeDays, 0)
}

func (b *mashRequest) input(targetID, targetName string) db.MashInput {
	return db.MashInput{
		Name:                      b.Name,
		TargetPlaylistID:          targetID,
		TargetPlaylistName:        targetName,
		SyncIntervalSec:           b.SyncIntervalSec,
		DedupeMode:                b.DedupeMode,
		SortOrder:                 b.SortOrder,
		MaxAgeDays:                b.MaxAgeDays,
		StrictAddedOrder:          b.StrictAddedOrder,
		AutoRebuildOnSourceChange: b.AutoRebuildOnSourceChange,
		UpdateDescription:         b.UpdateDescription,
		DescriptionTemplate:       b.DescriptionTemplate,
		Enabled:                   b.Enabled,
		Sources:                   b.Sources,
	}
}

// validateSources rejects a mash's own target and other mashes' targets as sources.
// A mash target has sync-time added dates and would feed the mash its own output.
func (s *Server) validateSources(sources []db.MashSourceInput, targetID string, selfID int64) error {
	targets, err := s.db.TargetPlaylistIDs()
	if err != nil {
		return err
	}
	for _, src := range sources {
		if src.SourcePlaylistID == targetID && targetID != "" {
			return fmt.Errorf("source %q is this mash's own target playlist", src.SourcePlaylistName)
		}
		if owner, ok := targets[src.SourcePlaylistID]; ok && owner != selfID {
			return fmt.Errorf("source %q is the target of another mash; add that mash's sources instead", src.SourcePlaylistName)
		}
	}
	return nil
}

func (s *Server) handleCreateMash(w http.ResponseWriter, r *http.Request) {
	var body mashRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	body.normalize()
	if body.Name == "" {
		writeErr(w, http.StatusBadRequest, errors.New("name is required"))
		return
	}
	if len(body.Sources) == 0 {
		writeErr(w, http.StatusBadRequest, errors.New("at least one source playlist is required"))
		return
	}
	targetID := body.TargetPlaylistID
	if body.CreateTargetPlaylist {
		targetID = ""
	}
	if err := s.validateSources(body.Sources, targetID, 0); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}

	targetName := body.TargetPlaylistName
	if body.CreateTargetPlaylist {
		plName := targetName
		if plName == "" {
			plName = body.Name
		}
		created, err := s.spotify.CreatePlaylist(r.Context(), plName, "Auto-mashed playlist managed by Spotify Playlist Mash", body.TargetPublic)
		if err != nil {
			writeErr(w, statusFor(err), err)
			return
		}
		targetID = created.ID
		targetName = created.Name
	}

	if targetID == "" {
		writeErr(w, http.StatusBadRequest, errors.New("targetPlaylistId is required when not creating a new playlist"))
		return
	}
	if targetName == "" {
		targetName = body.Name
	}

	mash, err := s.db.CreateMash(body.input(targetID, targetName))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}

	if body.SyncImmediately {
		if err := s.syncer.Enqueue(mash.ID, true); err != nil {
			log.Printf("initial sync mash %d: %v", mash.ID, err)
		}
	}
	writeJSON(w, http.StatusCreated, map[string]any{"mash": s.toDTO(*mash, nil)})
}

func (s *Server) handleUpdateMash(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	var body mashRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	body.normalize()
	if body.Name == "" || body.TargetPlaylistID == "" || len(body.Sources) == 0 {
		writeErr(w, http.StatusBadRequest, errors.New("name, targetPlaylistId, and sources are required"))
		return
	}
	if err := s.validateSources(body.Sources, body.TargetPlaylistID, id); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}

	updated, err := s.db.UpdateMash(id, body.input(body.TargetPlaylistID, body.TargetPlaylistName))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if updated == nil {
		writeErr(w, http.StatusNotFound, errors.New("mash not found"))
		return
	}
	if !updated.Enabled {
		s.syncer.Cancel(id)
	}
	writeJSON(w, http.StatusOK, map[string]any{"mash": s.toDTO(*updated, nil)})
}

func (s *Server) handleDeleteMash(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	s.syncer.Cancel(id)
	if err := s.db.DeleteMash(id); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleToggleMash(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	var body struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := s.db.SetMashEnabled(id, body.Enabled); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if !body.Enabled {
		s.syncer.Cancel(id)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleCancelMash stops a queued or running sync and pauses the mash, so the
// scheduler does not start it again right away.
func (s *Server) handleCancelMash(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	cancelled := s.syncer.Cancel(id)
	if err := s.db.SetMashEnabled(id, false); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cancelled": cancelled, "paused": true})
}

func (s *Server) handleSyncMash(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	rebuild := r.URL.Query().Get("rebuild") == "true"
	if r.URL.Query().Get("async") == "true" {
		if err := s.syncer.Enqueue(id, rebuild); err != nil {
			writeErr(w, statusFor(err), err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"queued": true, "message": "Sync queued"})
		return
	}
	res, err := s.syncer.SyncMash(r.Context(), id, rebuild)
	if err != nil {
		writeErr(w, statusFor(err), err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDryRun(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	res, err := s.syncer.DryRun(r.Context(), id, r.URL.Query().Get("rebuild") == "true")
	if err != nil {
		writeErr(w, statusFor(err), err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleListMashTracks(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	tracks, err := s.db.ListMashTracks(id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tracks": tracks})
}

func (s *Server) handleListSyncLogs(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	logs, err := s.db.ListSyncLogs(id, 100)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"logs": logs})
}

func (s *Server) handleSyncAll(w http.ResponseWriter, r *http.Request) {
	mashes, err := s.db.ListMashes()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	queued := 0
	for _, m := range mashes {
		if !m.Enabled {
			continue
		}
		if err := s.syncer.Enqueue(m.ID, false); err == nil {
			queued++
		}
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"queued":  queued,
		"message": fmt.Sprintf("Queued %d enabled mash(es)", queued),
	})
}

// ---- settings ----

func (s *Server) handleGetNtfy(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.syncer.GetNtfySettings()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}

func (s *Server) handleSaveNtfy(w http.ResponseWriter, r *http.Request) {
	var body syncer.NtfySettings
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := s.syncer.SaveNtfySettings(body); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleTestNtfy(w http.ResponseWriter, r *http.Request) {
	var body struct {
		NtfyURL string `json:"ntfyUrl"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	target := strings.TrimSpace(body.NtfyURL)
	if target == "" {
		cfg, err := s.syncer.GetNtfySettings()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		target = cfg.URL
	}
	if err := s.syncer.SendNtfy(r.Context(), target, "Spotify Playlist Mash", "Test notification from Spotify Playlist Mash!", "default", "musical_note"); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleGetSyncHours(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.syncer.GetActiveHours()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}

func (s *Server) handleSaveSyncHours(w http.ResponseWriter, r *http.Request) {
	var body syncer.ActiveHoursSettings
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := s.syncer.SaveActiveHours(body); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleGetBudget(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"dailyBudget":   s.spotify.DailyBudget(),
		"defaultBudget": spotify.DefaultDailyBudget,
	})
}

func (s *Server) handleSaveBudget(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DailyBudget int `json:"dailyBudget"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := s.spotify.SetDailyBudget(body.DailyBudget); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleSaveScheduler(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Paused bool `json:"paused"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := s.syncer.SetSchedulerPaused(body.Paused); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---- backup ----

func (s *Server) handleBackupDB(w http.ResponseWriter, r *http.Request) {
	tmpDir, err := os.MkdirTemp("", "mash-backup-*")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	defer os.RemoveAll(tmpDir)

	backupPath := filepath.Join(tmpDir, "mash-backup.db")
	if err := s.db.BackupToFile(backupPath); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	filename := fmt.Sprintf("mash-backup-%s.db", time.Now().Format("2006-01-02"))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	http.ServeFile(w, r, backupPath)
}

func (s *Server) handleImportDB(w http.ResponseWriter, r *http.Request) {
	const maxBackupSize = 50 << 20
	r.Body = http.MaxBytesReader(w, r.Body, maxBackupSize)

	if err := r.ParseMultipartForm(maxBackupSize); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("parse upload: %w", err))
		return
	}
	file, _, err := r.FormFile("file")
	if err != nil {
		writeErr(w, http.StatusBadRequest, errors.New("missing 'file' form field"))
		return
	}
	defer file.Close()

	tmpDir, err := os.MkdirTemp("", "mash-import-*")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	defer os.RemoveAll(tmpDir)

	importPath := filepath.Join(tmpDir, "import.db")
	out, err := os.Create(importPath)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if _, err := io.Copy(out, file); err != nil {
		out.Close()
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if err := out.Close(); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}

	s.syncer.CancelAll()
	if err := s.db.RestoreFromFile(importPath); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	s.spotify.ReloadState()
	log.Printf("[backup] restored database from uploaded backup")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---- helpers ----

func statusFor(err error) int {
	switch {
	case errors.Is(err, spotify.ErrNotAuthenticated):
		return http.StatusUnauthorized
	case spotify.IsPaused(err):
		return http.StatusTooManyRequests
	case errors.Is(err, syncer.ErrAlreadyRunning):
		return http.StatusConflict
	case errors.Is(err, syncer.ErrCancelled):
		return http.StatusConflict
	case spotify.StatusOf(err) != 0:
		return http.StatusBadGateway
	default:
		return http.StatusInternalServerError
	}
}

func parseID(s string) (int64, error) {
	id, err := strconv.ParseInt(s, 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("invalid id")
	}
	return id, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]any{"error": err.Error()})
}
