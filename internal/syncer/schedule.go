package syncer

import (
	"strconv"
	"time"
)

type ActiveHoursSettings struct {
	Enabled   bool `json:"enabled"`
	StartHour int  `json:"startHour"`
	EndHour   int  `json:"endHour"`
}

func (s *Syncer) GetActiveHours() (ActiveHoursSettings, error) {
	enabledStr, err := s.db.GetSetting("sync_hours_enabled")
	if err != nil {
		return ActiveHoursSettings{}, err
	}
	startStr, _ := s.db.GetSetting("sync_hours_start")
	endStr, _ := s.db.GetSetting("sync_hours_end")

	start := 8
	if v, err := strconv.Atoi(startStr); err == nil && v >= 0 && v <= 23 {
		start = v
	}
	end := 23
	if v, err := strconv.Atoi(endStr); err == nil && v >= 0 && v <= 23 {
		end = v
	}
	return ActiveHoursSettings{
		Enabled:   enabledStr == "true",
		StartHour: start,
		EndHour:   end,
	}, nil
}

func (s *Syncer) SaveActiveHours(cfg ActiveHoursSettings) error {
	if cfg.StartHour < 0 || cfg.StartHour > 23 {
		cfg.StartHour = 8
	}
	if cfg.EndHour < 0 || cfg.EndHour > 23 {
		cfg.EndHour = 23
	}
	if err := s.db.SetSetting("sync_hours_enabled", boolStr(cfg.Enabled)); err != nil {
		return err
	}
	if err := s.db.SetSetting("sync_hours_start", strconv.Itoa(cfg.StartHour)); err != nil {
		return err
	}
	return s.db.SetSetting("sync_hours_end", strconv.Itoa(cfg.EndHour))
}

func IsWithinActiveHours(now time.Time, cfg ActiveHoursSettings) bool {
	if !cfg.Enabled || cfg.StartHour == cfg.EndHour {
		return true
	}
	h := now.Local().Hour()
	if cfg.StartHour < cfg.EndHour {
		return h >= cfg.StartHour && h < cfg.EndHour
	}
	return h >= cfg.StartHour || h < cfg.EndHour
}
