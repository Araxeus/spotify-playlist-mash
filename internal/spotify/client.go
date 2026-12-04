package spotify

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Araxeus/spotify-playlist-mash/internal/db"
)

const (
	DefaultAccountsBaseURL = "https://accounts.spotify.com"
	DefaultAPIBaseURL      = "https://api.spotify.com/v1"

	// DefaultDailyBudget is the default cap on Spotify Web API calls per rolling 24h.
	DefaultDailyBudget = 1500

	libraryCacheKey = "library"
	libraryCacheTTL = 10 * time.Minute
)

var Scopes = []string{
	"playlist-read-private",
	"playlist-read-collaborative",
	"playlist-modify-public",
	"playlist-modify-private",
	"user-library-read",
}

var (
	ErrNotAuthenticated  = errors.New("spotify is not authenticated")
	ErrRateLimited       = errors.New("spotify API rate limited")
	ErrBudgetExhausted   = errors.New("daily Spotify API budget used up")
	ErrInsufficientScope = errors.New("spotify token missing required scope (reconnect account to grant user-library-read)")
)

// IsPaused reports whether err means "wait and try later" rather than a real failure.
func IsPaused(err error) bool {
	return errors.Is(err, ErrRateLimited) || errors.Is(err, ErrBudgetExhausted)
}

// APIError is a non-2xx response from the Spotify Web API.
type APIError struct {
	Status int
	Method string
	URL    string
	Body   string
}

func (e *APIError) Error() string {
	body := e.Body
	if len(body) > 300 {
		body = body[:300] + "…"
	}
	return fmt.Sprintf("spotify api %s %s failed (%d): %s", e.Method, e.URL, e.Status, body)
}

// StatusOf returns the HTTP status of an APIError, or 0.
func StatusOf(err error) int {
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.Status
	}
	return 0
}

type mashCtxKey struct{}

// WithMash tags API calls made with ctx as belonging to a mash, for usage stats.
func WithMash(ctx context.Context, mashID int64) context.Context {
	return context.WithValue(ctx, mashCtxKey{}, mashID)
}

func mashFromCtx(ctx context.Context) int64 {
	if id, ok := ctx.Value(mashCtxKey{}).(int64); ok {
		return id
	}
	return 0
}

type Client struct {
	db           *db.DB
	httpClient   *http.Client
	apiBase      string
	accountsBase string

	tokenMu sync.Mutex

	stateMu        sync.Mutex
	rateLimitUntil time.Time
	budget         int
	calls24h       []time.Time
	recordedCalls  int

	pacer *pacer
}

func NewClient(database *db.DB) *Client {
	c := &Client{
		db:           database,
		httpClient:   &http.Client{Timeout: 30 * time.Second},
		apiBase:      DefaultAPIBaseURL,
		accountsBase: DefaultAccountsBaseURL,
		pacer:        newPacer(250*time.Millisecond, 30*time.Second, 80),
	}
	c.ReloadState()
	return c
}

// SetBaseURLs points the client at another server, for tests.
func (c *Client) SetBaseURLs(apiBase, accountsBase string) {
	c.apiBase = strings.TrimRight(apiBase, "/")
	c.accountsBase = strings.TrimRight(accountsBase, "/")
}

// SetPacing changes the request pacing limits, for tests.
func (c *Client) SetPacing(minGap, window time.Duration, maxInWindow int) {
	c.pacer = newPacer(minGap, window, maxInWindow)
}

// ReloadState re-reads the rate limit, budget and call history from the database.
func (c *Client) ReloadState() {
	var until time.Time
	if s, err := c.db.GetSetting("spotify_rate_limit_until"); err == nil && s != "" {
		if t, err := time.Parse(time.RFC3339, s); err == nil && time.Now().Before(t) {
			until = t
		}
	}
	budget := DefaultDailyBudget
	if s, err := c.db.GetSetting("api_daily_budget"); err == nil && s != "" {
		if v, err := strconv.Atoi(s); err == nil && v >= 0 {
			budget = v
		}
	}
	calls, err := c.db.APICallTimes(time.Now().Add(-24 * time.Hour))
	if err != nil {
		log.Printf("[spotify] load api call history: %v", err)
	}

	c.stateMu.Lock()
	c.rateLimitUntil = until
	c.budget = budget
	c.calls24h = calls
	c.stateMu.Unlock()
}

func (c *Client) RateLimitUntil() time.Time {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	if !c.rateLimitUntil.IsZero() && time.Now().Before(c.rateLimitUntil) {
		return c.rateLimitUntil
	}
	return time.Time{}
}

func (c *Client) setRateLimit(d time.Duration) {
	until := time.Now().Add(d).UTC()
	c.stateMu.Lock()
	c.rateLimitUntil = until
	c.stateMu.Unlock()
	_ = c.db.SetSetting("spotify_rate_limit_until", until.Format(time.RFC3339))
}

func (c *Client) DailyBudget() int {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	return c.budget
}

func (c *Client) SetDailyBudget(n int) error {
	if n < 0 {
		n = 0
	}
	if err := c.db.SetSetting("api_daily_budget", strconv.Itoa(n)); err != nil {
		return err
	}
	c.stateMu.Lock()
	c.budget = n
	c.stateMu.Unlock()
	return nil
}

// pruneCallsLocked drops calls older than 24h. stateMu must be held.
func (c *Client) pruneCallsLocked(now time.Time) {
	cutoff := now.Add(-24 * time.Hour)
	i := 0
	for i < len(c.calls24h) && c.calls24h[i].Before(cutoff) {
		i++
	}
	c.calls24h = c.calls24h[i:]
}

// budgetResetLocked returns when the budget frees one call. stateMu must be held.
func (c *Client) budgetResetLocked() time.Time {
	if c.budget <= 0 || len(c.calls24h) < c.budget {
		return time.Time{}
	}
	return c.calls24h[len(c.calls24h)-c.budget].Add(24 * time.Hour)
}

// BudgetResetAt returns when calls become available again, or zero if the budget has room.
func (c *Client) BudgetResetAt() time.Time {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	c.pruneCallsLocked(time.Now())
	return c.budgetResetLocked()
}

// PausedUntil returns the later of the rate-limit end and the budget reset, or zero.
func (c *Client) PausedUntil() time.Time {
	until := c.RateLimitUntil()
	if b := c.BudgetResetAt(); b.After(until) {
		until = b
	}
	return until
}

type Usage struct {
	Last30s       int           `json:"last30s"`
	Last24h       int           `json:"last24h"`
	DailyBudget   int           `json:"dailyBudget"`
	BudgetResetAt string        `json:"budgetResetAt,omitempty"`
	PerMash       map[int64]int `json:"perMash"`
}

func (c *Client) Usage() Usage {
	now := time.Now()
	c.stateMu.Lock()
	c.pruneCallsLocked(now)
	u := Usage{Last24h: len(c.calls24h), DailyBudget: c.budget}
	if t := c.budgetResetLocked(); !t.IsZero() {
		u.BudgetResetAt = t.UTC().Format(time.RFC3339)
	}
	c.stateMu.Unlock()
	u.Last30s = c.pacer.countSince(now.Add(-30 * time.Second))
	per, err := c.db.APICallsByMash(now.Add(-24 * time.Hour))
	if err != nil {
		per = map[int64]int{}
	}
	u.PerMash = per
	return u
}

// reserve checks the rate limit and daily budget, waits for pacing, then records the call.
func (c *Client) reserve(ctx context.Context) error {
	if until := c.RateLimitUntil(); !until.IsZero() {
		return fmt.Errorf("%w (retry in %s)", ErrRateLimited, time.Until(until).Round(time.Second))
	}

	c.stateMu.Lock()
	c.pruneCallsLocked(time.Now())
	if reset := c.budgetResetLocked(); !reset.IsZero() {
		c.stateMu.Unlock()
		return fmt.Errorf("%w (%d calls in 24h; frees up in %s)", ErrBudgetExhausted, c.budget, time.Until(reset).Round(time.Minute))
	}
	c.stateMu.Unlock()

	if err := c.pacer.wait(ctx); err != nil {
		return err
	}

	now := time.Now()
	c.stateMu.Lock()
	c.calls24h = append(c.calls24h, now)
	c.recordedCalls++
	prune := c.recordedCalls%200 == 0
	c.stateMu.Unlock()

	_ = c.db.RecordAPICall(now, mashFromCtx(ctx))
	if prune {
		_ = c.db.PruneAPICalls(now.Add(-25 * time.Hour))
	}
	return nil
}

// ---- credentials & OAuth ----

type Credentials struct {
	ClientID     string `json:"clientId"`
	ClientSecret string `json:"clientSecret"`
	RedirectURI  string `json:"redirectUri"`
}

func (c *Client) GetCredentials() (Credentials, error) {
	cid, err := c.db.GetSetting("spotify_client_id")
	if err != nil {
		return Credentials{}, err
	}
	csec, err := c.db.GetSetting("spotify_client_secret")
	if err != nil {
		return Credentials{}, err
	}
	redir, err := c.db.GetSetting("oauth_redirect_uri")
	if err != nil {
		return Credentials{}, err
	}
	return Credentials{ClientID: cid, ClientSecret: csec, RedirectURI: redir}, nil
}

func (c *Client) SaveCredentials(creds Credentials) error {
	if err := c.db.SetSetting("spotify_client_id", strings.TrimSpace(creds.ClientID)); err != nil {
		return err
	}
	if strings.TrimSpace(creds.ClientSecret) != "" {
		if err := c.db.SetSetting("spotify_client_secret", strings.TrimSpace(creds.ClientSecret)); err != nil {
			return err
		}
	}
	if strings.TrimSpace(creds.RedirectURI) != "" {
		if err := c.db.SetSetting("oauth_redirect_uri", strings.TrimSpace(creds.RedirectURI)); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) AuthURL(state string) (string, error) {
	creds, err := c.GetCredentials()
	if err != nil {
		return "", err
	}
	if creds.ClientID == "" || creds.RedirectURI == "" {
		return "", errors.New("spotify clientId and redirectUri must be configured first")
	}
	if err := c.db.SetSetting("oauth_state", state); err != nil {
		return "", err
	}
	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", creds.ClientID)
	q.Set("scope", strings.Join(Scopes, " "))
	q.Set("redirect_uri", creds.RedirectURI)
	q.Set("state", state)
	q.Set("show_dialog", "true")
	return c.accountsBase + "/authorize?" + q.Encode(), nil
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	Scope        string `json:"scope"`
	ExpiresIn    int    `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
}

// ExchangeCode trades an authorization code for tokens.
// A state, when given, must match the saved one. requireState rejects a missing state.
func (c *Client) ExchangeCode(ctx context.Context, code, state string, requireState bool) error {
	savedState, err := c.db.GetSetting("oauth_state")
	if err != nil {
		return err
	}
	if state == "" && requireState {
		return errors.New("oauth callback is missing state")
	}
	if state != "" && state != savedState {
		return errors.New("oauth state mismatch (start the Spotify login again)")
	}

	creds, err := c.GetCredentials()
	if err != nil {
		return err
	}
	if creds.ClientID == "" || creds.ClientSecret == "" || creds.RedirectURI == "" {
		return errors.New("spotify credentials are incomplete")
	}

	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", creds.RedirectURI)

	tok, err := c.postToken(ctx, creds, form)
	if err != nil {
		return err
	}
	_ = c.db.DeleteSetting("oauth_state")
	if err := c.saveTokens(tok); err != nil {
		return err
	}
	if user, err := c.GetCurrentUser(ctx); err == nil {
		_ = c.db.SetSetting("spotify_user_id", user.ID)
		_ = c.db.SetSetting("spotify_user_name", user.DisplayName)
	}
	return nil
}

func (c *Client) Disconnect() error {
	for _, k := range []string{
		"spotify_access_token",
		"spotify_refresh_token",
		"spotify_token_expires_at",
		"spotify_user_id",
		"spotify_user_name",
		"oauth_state",
	} {
		if err := c.db.DeleteSetting(k); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) postToken(ctx context.Context, creds Credentials, form url.Values) (*tokenResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.accountsBase+"/api/token", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	basic := base64.StdEncoding.EncodeToString([]byte(creds.ClientID + ":" + creds.ClientSecret))
	req.Header.Set("Authorization", "Basic "+basic)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("spotify token error (%d): %s", resp.StatusCode, string(body))
	}
	var tok tokenResponse
	if err := json.Unmarshal(body, &tok); err != nil {
		return nil, err
	}
	return &tok, nil
}

func (c *Client) saveTokens(tok *tokenResponse) error {
	if err := c.db.SetSetting("spotify_access_token", tok.AccessToken); err != nil {
		return err
	}
	if tok.RefreshToken != "" {
		if err := c.db.SetSetting("spotify_refresh_token", tok.RefreshToken); err != nil {
			return err
		}
	}
	expiresAt := time.Now().Add(time.Duration(tok.ExpiresIn) * time.Second).UTC().Format(time.RFC3339)
	return c.db.SetSetting("spotify_token_expires_at", expiresAt)
}

func (c *Client) getValidToken(ctx context.Context, forceRefresh bool) (string, error) {
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()

	accessToken, err := c.db.GetSetting("spotify_access_token")
	if err != nil {
		return "", err
	}
	refreshToken, err := c.db.GetSetting("spotify_refresh_token")
	if err != nil {
		return "", err
	}
	expiresAtStr, err := c.db.GetSetting("spotify_token_expires_at")
	if err != nil {
		return "", err
	}

	if refreshToken == "" && accessToken == "" {
		return "", ErrNotAuthenticated
	}

	expired := forceRefresh || accessToken == ""
	if !expired && expiresAtStr != "" {
		if t, err := time.Parse(time.RFC3339, expiresAtStr); err == nil && time.Until(t) < 60*time.Second {
			expired = true
		}
	}
	if !expired {
		return accessToken, nil
	}
	if refreshToken == "" {
		return "", ErrNotAuthenticated
	}

	creds, err := c.GetCredentials()
	if err != nil {
		return "", err
	}
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", refreshToken)

	tok, err := c.postToken(ctx, creds, form)
	if err != nil {
		return "", err
	}
	if err := c.saveTokens(tok); err != nil {
		return "", err
	}
	return tok.AccessToken, nil
}

// ---- request core ----

func (c *Client) doAPI(ctx context.Context, method, pathOrURL string, payload any, out any) error {
	fullURL := pathOrURL
	if !strings.HasPrefix(fullURL, "http") {
		fullURL = c.apiBase + pathOrURL
	}

	var bodyBytes []byte
	if payload != nil {
		var err error
		bodyBytes, err = json.Marshal(payload)
		if err != nil {
			return err
		}
	}

	refreshed := false
	forceRefresh := false
	for attempt := 0; attempt < 4; attempt++ {
		if err := c.reserve(ctx); err != nil {
			return err
		}
		token, err := c.getValidToken(ctx, forceRefresh)
		forceRefresh = false
		if err != nil {
			return err
		}

		var bodyReader io.Reader
		if bodyBytes != nil {
			bodyReader = bytes.NewReader(bodyBytes)
		}
		req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}

		resp, err := c.httpClient.Do(req)
		if err != nil {
			return err
		}
		respBody, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			return readErr
		}

		if resp.StatusCode == http.StatusUnauthorized && !refreshed {
			refreshed = true
			forceRefresh = true
			continue
		}

		if resp.StatusCode == http.StatusTooManyRequests {
			retryAfter := 2
			if s := resp.Header.Get("Retry-After"); s != "" {
				if v, err := strconv.Atoi(s); err == nil && v > 0 {
					retryAfter = v
				}
			}
			if retryAfter > 15 {
				waitDur := time.Duration(retryAfter) * time.Second
				c.setRateLimit(waitDur)
				log.Printf("[spotify] 429 on %s %s; Retry-After=%s, pausing all calls", method, fullURL, waitDur.Round(time.Second))
				return fmt.Errorf("%w (retry in %s)", ErrRateLimited, waitDur.Round(time.Second))
			}
			log.Printf("[spotify] 429 on %s %s; waiting %ds", method, fullURL, retryAfter+1)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(retryAfter+1) * time.Second):
				continue
			}
		}

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return &APIError{Status: resp.StatusCode, Method: method, URL: fullURL, Body: string(respBody)}
		}

		if out != nil && len(respBody) > 0 {
			if err := json.Unmarshal(respBody, out); err != nil {
				return fmt.Errorf("decode spotify response: %w", err)
			}
		}
		return nil
	}
	return errors.New("spotify api request exceeded max retries")
}

// ---- reads ----

type User struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
}

func (c *Client) GetCurrentUser(ctx context.Context) (*User, error) {
	var u User
	if err := c.doAPI(ctx, http.MethodGet, "/me", nil, &u); err != nil {
		return nil, err
	}
	return &u, nil
}

type PlaylistCount struct {
	Total int `json:"total"`
}

type Owner struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
}

type Image struct {
	URL string `json:"url"`
}

type PlaylistSummary struct {
	ID            string        `json:"id"`
	Name          string        `json:"name"`
	SourceType    string        `json:"sourceType,omitempty"`
	AddedAt       string        `json:"addedAt,omitempty"`
	SnapshotID    string        `json:"snapshot_id"`
	Public        bool          `json:"public"`
	Collaborative bool          `json:"collaborative"`
	Owner         Owner         `json:"owner"`
	Items         PlaylistCount `json:"items"`
	Tracks        PlaylistCount `json:"tracks"`
	Images        []Image       `json:"images"`
}

// normalizePlaylist fills both counts, since Spotify responses carry one or the other.
func normalizePlaylist(p *PlaylistSummary) {
	p.SourceType = "playlist"
	if p.Items.Total == 0 && p.Tracks.Total > 0 {
		p.Items.Total = p.Tracks.Total
	} else if p.Tracks.Total == 0 && p.Items.Total > 0 {
		p.Tracks.Total = p.Items.Total
	}
}

type rawAlbum struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	TotalTracks int    `json:"total_tracks"`
	Artists     []struct {
		Name string `json:"name"`
	} `json:"artists"`
	Images []Image `json:"images"`
}

func albumSummary(a rawAlbum, addedAt string) PlaylistSummary {
	artists := make([]string, 0, len(a.Artists))
	for _, ar := range a.Artists {
		if ar.Name != "" {
			artists = append(artists, ar.Name)
		}
	}
	return PlaylistSummary{
		ID:         "album:" + a.ID,
		Name:       a.Name,
		SourceType: "album",
		AddedAt:    addedAt,
		SnapshotID: "album:" + a.ID,
		Owner:      Owner{ID: "album", DisplayName: strings.Join(artists, ", ")},
		Items:      PlaylistCount{Total: a.TotalTracks},
		Tracks:     PlaylistCount{Total: a.TotalTracks},
		Images:     a.Images,
	}
}

// ListUserPlaylists lists the user's own and followed playlists (no albums).
func (c *Client) ListUserPlaylists(ctx context.Context) ([]PlaylistSummary, error) {
	all := []PlaylistSummary{}
	nextURL := "/me/playlists?limit=50"
	for nextURL != "" {
		var page struct {
			Items []PlaylistSummary `json:"items"`
			Next  string            `json:"next"`
		}
		if err := c.doAPI(ctx, http.MethodGet, nextURL, nil, &page); err != nil {
			return nil, err
		}
		for i := range page.Items {
			normalizePlaylist(&page.Items[i])
		}
		all = append(all, page.Items...)
		nextURL = page.Next
	}
	return all, nil
}

func (c *Client) ListSavedAlbums(ctx context.Context) ([]PlaylistSummary, error) {
	all := []PlaylistSummary{}
	nextURL := "/me/albums?limit=50"
	for nextURL != "" {
		var page struct {
			Items []struct {
				AddedAt string   `json:"added_at"`
				Album   rawAlbum `json:"album"`
			} `json:"items"`
			Next string `json:"next"`
		}
		if err := c.doAPI(ctx, http.MethodGet, nextURL, nil, &page); err != nil {
			if StatusOf(err) == http.StatusForbidden {
				return nil, ErrInsufficientScope
			}
			return nil, err
		}
		for _, it := range page.Items {
			if it.Album.ID != "" {
				all = append(all, albumSummary(it.Album, it.AddedAt))
			}
		}
		nextURL = page.Next
	}
	return all, nil
}

// ListLibrary lists playlists and saved albums, and refreshes the library cache.
func (c *Client) ListLibrary(ctx context.Context) ([]PlaylistSummary, error) {
	all, err := c.ListUserPlaylists(ctx)
	if err != nil {
		return nil, err
	}
	// Saved albums are best-effort because older tokens may lack user-library-read.
	if albums, err := c.ListSavedAlbums(ctx); err == nil {
		all = append(all, albums...)
	} else if !errors.Is(err, ErrInsufficientScope) {
		log.Printf("[spotify] list saved albums warning: %v", err)
	}
	if b, err := json.Marshal(all); err == nil {
		_ = c.db.SetCache(libraryCacheKey, string(b))
	}
	return all, nil
}

func (c *Client) cachedLibrary() ([]PlaylistSummary, time.Time) {
	raw, at, err := c.db.GetCache(libraryCacheKey)
	if err != nil || raw == "" {
		return nil, time.Time{}
	}
	var out []PlaylistSummary
	if json.Unmarshal([]byte(raw), &out) != nil {
		return nil, time.Time{}
	}
	return out, at
}

// ListLibraryCached returns the library from cache when fresh. When Spotify is
// paused it falls back to a stale cache and also returns the error.
func (c *Client) ListLibraryCached(ctx context.Context, forceRefresh bool) ([]PlaylistSummary, bool, error) {
	cached, at := c.cachedLibrary()
	if !forceRefresh && cached != nil && time.Since(at) < libraryCacheTTL {
		return cached, true, nil
	}
	fresh, err := c.ListLibrary(ctx)
	if err != nil {
		if IsPaused(err) && cached != nil {
			return cached, true, err
		}
		return nil, false, err
	}
	return fresh, false, nil
}

// CachedPlaylistCount returns how many playlists the cached library holds, or -1 if unknown.
func (c *Client) CachedPlaylistCount() int {
	lib, _ := c.cachedLibrary()
	if lib == nil {
		return -1
	}
	n := 0
	for _, p := range lib {
		if p.SourceType != "album" {
			n++
		}
	}
	return n
}

func (c *Client) albumAddedAt(albumID string) string {
	lib, _ := c.cachedLibrary()
	for _, p := range lib {
		if p.ID == "album:"+albumID {
			return p.AddedAt
		}
	}
	return ""
}

func (c *Client) SearchSources(ctx context.Context, query string) ([]PlaylistSummary, error) {
	q := url.Values{}
	q.Set("q", strings.TrimSpace(query))
	q.Set("type", "album,playlist")
	q.Set("limit", "10")

	var res struct {
		Albums struct {
			Items []rawAlbum `json:"items"`
		} `json:"albums"`
		Playlists struct {
			Items []*PlaylistSummary `json:"items"`
		} `json:"playlists"`
	}
	if err := c.doAPI(ctx, http.MethodGet, "/search?"+q.Encode(), nil, &res); err != nil {
		return nil, err
	}

	out := []PlaylistSummary{}
	for _, p := range res.Playlists.Items {
		if p == nil || p.ID == "" {
			continue
		}
		normalizePlaylist(p)
		out = append(out, *p)
	}
	for _, a := range res.Albums.Items {
		if a.ID != "" {
			out = append(out, albumSummary(a, ""))
		}
	}
	return out, nil
}

// GetPlaylistSnapshotMap lists the user's playlists keyed by ID. Albums are not
// included because their contents never change.
func (c *Client) GetPlaylistSnapshotMap(ctx context.Context) (map[string]PlaylistSummary, error) {
	all, err := c.ListUserPlaylists(ctx)
	if err != nil {
		return nil, err
	}
	m := make(map[string]PlaylistSummary, len(all))
	for _, p := range all {
		m[p.ID] = p
	}
	return m, nil
}

func (c *Client) GetPlaylistSnapshot(ctx context.Context, playlistID string) (*PlaylistSummary, error) {
	if strings.HasPrefix(playlistID, "album:") {
		return &PlaylistSummary{
			ID:         playlistID,
			SourceType: "album",
			SnapshotID: playlistID,
			Owner:      Owner{ID: "album", DisplayName: "Album"},
		}, nil
	}
	var p PlaylistSummary
	path := fmt.Sprintf("/playlists/%s?fields=id,name,snapshot_id,public,collaborative,owner(id,display_name),items(total),tracks(total)", url.PathEscape(playlistID))
	if err := c.doAPI(ctx, http.MethodGet, path, nil, &p); err != nil {
		return nil, err
	}
	normalizePlaylist(&p)
	return &p, nil
}

type PlaylistTrackItem struct {
	AddedAt    string `json:"added_at"`
	IsLocal    bool   `json:"is_local"`
	TrackURI   string `json:"track_uri"`
	TrackName  string `json:"track_name"`
	ArtistName string `json:"artist_name"`
}

type rawTrackObject struct {
	URI     string `json:"uri"`
	Name    string `json:"name"`
	IsLocal bool   `json:"is_local"`
	Artists []struct {
		Name string `json:"name"`
	} `json:"artists"`
}

func (t *rawTrackObject) artistNames() string {
	names := make([]string, 0, len(t.Artists))
	for _, a := range t.Artists {
		if a.Name != "" {
			names = append(names, a.Name)
		}
	}
	return strings.Join(names, ", ")
}

// GetPlaylistTracks returns a playlist's tracks in playlist order and how many local files were skipped.
func (c *Client) GetPlaylistTracks(ctx context.Context, playlistID string) ([]PlaylistTrackItem, int, error) {
	if strings.HasPrefix(playlistID, "album:") {
		items, err := c.getAlbumTracks(ctx, strings.TrimPrefix(playlistID, "album:"))
		return items, 0, err
	}
	items := []PlaylistTrackItem{}
	skippedLocal := 0
	nextURL := fmt.Sprintf("/playlists/%s/items?limit=100&fields=items(added_at,is_local,item(uri,name,is_local,artists(name)),track(uri,name,is_local,artists(name))),next", url.PathEscape(playlistID))

	for nextURL != "" {
		var page struct {
			Items []struct {
				AddedAt string          `json:"added_at"`
				IsLocal bool            `json:"is_local"`
				Item    *rawTrackObject `json:"item"`
				Track   *rawTrackObject `json:"track"`
			} `json:"items"`
			Next string `json:"next"`
		}
		if err := c.doAPI(ctx, http.MethodGet, nextURL, nil, &page); err != nil {
			return nil, 0, err
		}
		for _, it := range page.Items {
			obj := it.Item
			if obj == nil {
				obj = it.Track
			}
			if it.IsLocal || obj == nil || obj.IsLocal || obj.URI == "" || strings.HasPrefix(obj.URI, "spotify:local:") {
				skippedLocal++
				continue
			}
			items = append(items, PlaylistTrackItem{
				AddedAt:    it.AddedAt,
				TrackURI:   obj.URI,
				TrackName:  obj.Name,
				ArtistName: obj.artistNames(),
			})
		}
		nextURL = page.Next
	}
	return items, skippedLocal, nil
}

func (c *Client) getAlbumTracks(ctx context.Context, albumID string) ([]PlaylistTrackItem, error) {
	addedAt := c.albumAddedAt(albumID)
	if addedAt == "" {
		addedAt = time.Now().UTC().Format(time.RFC3339)
	}
	items := []PlaylistTrackItem{}
	nextURL := fmt.Sprintf("/albums/%s/tracks?limit=50", url.PathEscape(albumID))
	for nextURL != "" {
		var page struct {
			Items []rawTrackObject `json:"items"`
			Next  string           `json:"next"`
		}
		if err := c.doAPI(ctx, http.MethodGet, nextURL, nil, &page); err != nil {
			return nil, err
		}
		for _, obj := range page.Items {
			if obj.URI == "" {
				continue
			}
			items = append(items, PlaylistTrackItem{
				AddedAt:    addedAt,
				TrackURI:   obj.URI,
				TrackName:  obj.Name,
				ArtistName: obj.artistNames(),
			})
		}
		nextURL = page.Next
	}
	return items, nil
}

// ---- writes ----

func (c *Client) CreatePlaylist(ctx context.Context, name, description string, public bool) (*PlaylistSummary, error) {
	payload := map[string]any{
		"name":        name,
		"description": description,
		"public":      public,
	}
	var created PlaylistSummary
	if err := c.doAPI(ctx, http.MethodPost, "/me/playlists", payload, &created); err != nil {
		return nil, err
	}
	return &created, nil
}

// TruncateDescription flattens newlines and cuts to Spotify's 300-character limit on a rune boundary.
func TruncateDescription(description string) string {
	clean := strings.TrimSpace(strings.NewReplacer("\r", " ", "\n", " ").Replace(description))
	if utf8.RuneCountInString(clean) <= 300 {
		return clean
	}
	runes := []rune(clean)
	return string(runes[:299]) + "…"
}

func (c *Client) UpdatePlaylistDescription(ctx context.Context, playlistID, description string) error {
	path := fmt.Sprintf("/playlists/%s", url.PathEscape(playlistID))
	return c.doAPI(ctx, http.MethodPut, path, map[string]any{"description": TruncateDescription(description)}, nil)
}

// AddTracks adds uris in batches of 100. position < 0 appends; otherwise the
// uris are inserted starting at position, keeping their order.
func (c *Client) AddTracks(ctx context.Context, playlistID string, uris []string, position int, onProgress func(done, total int)) error {
	path := fmt.Sprintf("/playlists/%s/items", url.PathEscape(playlistID))
	for i := 0; i < len(uris); i += 100 {
		end := min(i+100, len(uris))
		payload := map[string]any{"uris": uris[i:end]}
		if position >= 0 {
			payload["position"] = position + i
		}
		if err := c.doAPI(ctx, http.MethodPost, path, payload, nil); err != nil {
			return err
		}
		if onProgress != nil {
			onProgress(end, len(uris))
		}
	}
	return nil
}

// RemoveTracks removes every occurrence of each uri.
func (c *Client) RemoveTracks(ctx context.Context, playlistID string, uris []string) error {
	path := fmt.Sprintf("/playlists/%s/items", url.PathEscape(playlistID))
	for i := 0; i < len(uris); i += 100 {
		end := min(i+100, len(uris))
		items := make([]map[string]string, 0, end-i)
		for _, u := range uris[i:end] {
			items = append(items, map[string]string{"uri": u})
		}
		if err := c.doAPI(ctx, http.MethodDelete, path, map[string]any{"items": items}, nil); err != nil {
			return err
		}
	}
	return nil
}

// ReplacePlaylistTracks sets the playlist to exactly uris, in batches of 100.
func (c *Client) ReplacePlaylistTracks(ctx context.Context, playlistID string, uris []string, onProgress func(done, total int)) error {
	path := fmt.Sprintf("/playlists/%s/items", url.PathEscape(playlistID))
	firstEnd := min(100, len(uris))
	first := append([]string{}, uris[:firstEnd]...)
	if err := c.doAPI(ctx, http.MethodPut, path, map[string]any{"uris": first}, nil); err != nil {
		return err
	}
	if onProgress != nil {
		onProgress(firstEnd, len(uris))
	}
	if len(uris) == firstEnd {
		return nil
	}
	return c.AddTracks(ctx, playlistID, uris[firstEnd:], -1, func(done, _ int) {
		if onProgress != nil {
			onProgress(firstEnd+done, len(uris))
		}
	})
}

// ---- pacing ----

// pacer spaces requests by minGap and caps them at maxInWindow per rolling window.
type pacer struct {
	mu          sync.Mutex
	minGap      time.Duration
	window      time.Duration
	maxInWindow int
	recent      []time.Time
	last        time.Time
}

func newPacer(minGap, window time.Duration, maxInWindow int) *pacer {
	return &pacer{minGap: minGap, window: window, maxInWindow: maxInWindow}
}

func (p *pacer) wait(ctx context.Context) error {
	for {
		p.mu.Lock()
		now := time.Now()
		cutoff := now.Add(-p.window)
		i := 0
		for i < len(p.recent) && p.recent[i].Before(cutoff) {
			i++
		}
		p.recent = p.recent[i:]

		var wait time.Duration
		if g := p.last.Add(p.minGap).Sub(now); g > wait {
			wait = g
		}
		if p.maxInWindow > 0 && len(p.recent) >= p.maxInWindow {
			if w := p.recent[0].Add(p.window).Sub(now); w > wait {
				wait = w
			}
		}
		if wait <= 0 {
			p.last = now
			p.recent = append(p.recent, now)
			p.mu.Unlock()
			return nil
		}
		p.mu.Unlock()

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

func (p *pacer) countSince(t time.Time) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, r := range p.recent {
		if !r.Before(t) {
			n++
		}
	}
	return n
}
