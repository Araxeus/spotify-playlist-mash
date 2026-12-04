package syncer

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
)

type NtfySettings struct {
	URL       string `json:"ntfyUrl"`
	OnError   bool   `json:"ntfyOnError"`
	OnChanges bool   `json:"ntfyOnChanges"`
}

func (s *Syncer) GetNtfySettings() (NtfySettings, error) {
	url, err := s.db.GetSetting("ntfy_url")
	if err != nil {
		return NtfySettings{}, err
	}
	onErr, _ := s.db.GetSetting("ntfy_on_error")
	onChanges, _ := s.db.GetSetting("ntfy_on_changes")
	return NtfySettings{
		URL:       url,
		OnError:   onErr != "false",
		OnChanges: onChanges == "true",
	}, nil
}

func (s *Syncer) SaveNtfySettings(cfg NtfySettings) error {
	cfg.URL = strings.TrimSpace(cfg.URL)
	if err := validateNtfyURL(cfg.URL); err != nil {
		return err
	}
	if err := s.db.SetSetting("ntfy_url", cfg.URL); err != nil {
		return err
	}
	if err := s.db.SetSetting("ntfy_on_error", boolStr(cfg.OnError)); err != nil {
		return err
	}
	return s.db.SetSetting("ntfy_on_changes", boolStr(cfg.OnChanges))
}

func validateNtfyURL(u string) error {
	if u == "" || strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
		return nil
	}
	return fmt.Errorf("ntfy URL must start with http:// or https://")
}

func (s *Syncer) SendNtfy(ctx context.Context, topicURL, title, message, priority, tags string) error {
	topicURL = strings.TrimSpace(topicURL)
	if topicURL == "" {
		return fmt.Errorf("ntfy URL is empty")
	}
	if err := validateNtfyURL(topicURL); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, topicURL, strings.NewReader(message))
	if err != nil {
		return err
	}
	if title != "" {
		req.Header.Set("Title", title)
	}
	if priority != "" {
		req.Header.Set("Priority", priority)
	}
	if tags != "" {
		req.Header.Set("Tags", tags)
	}
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("ntfy returned HTTP %d", resp.StatusCode)
	}
	return nil
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}
