package config

import (
	"math"
	"os"
	"path/filepath"
	"testing"
)

func TestRadarLoadsLegacyThresholdsAndPersistsIndependentRules(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	load := func(body string) *Manager {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		m, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	legacy := load(`{"strategy":{"priceChange1mPct":0,"volumeSurgeWindowMin":90},"scanner":{"alertSpreadPct":0}}`)
	sc := legacy.Get().Scanner
	want := RadarConfig{Enabled: true, DropEnabled: true, VolumeEnabled: true,
		RiseWindowSec: 60, DropWindowSec: 300, VolumeWindowSec: 60, VolumeBaselineMin: 70}
	if sc.Radar != want || sc.VolumeSurgeWindowMin != 90 || sc.AlertChange1mPct != 0 || sc.AlertSpreadPct != 0 {
		t.Fatalf("legacy zero or baseline lost: %+v", sc)
	}
	sc.Radar = RadarConfig{}
	if NormalizeScanner(sc).Radar != want {
		t.Fatal("programmatic legacy scanner differs from the migrated file")
	}
	m := load(`{"scanner":{"alertDrop5mPct":0,"volumeSurgeWindowMin":21,"radar":{"enabled":false,"volumeEnabled":false,"riseCooldownSec":30}}}`)
	cfg := m.Get()
	r := cfg.Scanner.Radar
	if r.Enabled || !r.RiseEnabled || r.DropEnabled || r.VolumeEnabled || !r.SpreadEnabled || r.VolumeBaselineMin != 21 || r.RiseCooldownSec != 30 {
		t.Fatalf("explicit false or legacy defaults lost: %+v", r)
	}
	cfg.Scanner.VolumeSurgeWindowMin = 9
	cfg.Scanner.Radar.SpreadEnabled = false
	cfg.Scanner.Radar.VolumeMinRisePct = 1.25
	cfg.Scanner.Radar.DropWindowSec = 3600
	if _, err := m.Update(cfg); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.Get().Scanner; got.Radar != cfg.Scanner.Radar || got.VolumeSurgeWindowMin != 9 {
		t.Fatalf("radar or scanner changed after reload: %+v", got)
	}
}

func TestRadarValidatesDisabledRulesAndExplicitValues(t *testing.T) {
	cfg := Default()
	sc := cfg.Scanner
	sc.Radar.Enabled = false
	sc.Radar.RiseWindowSec, sc.Radar.VolumeWindowSec = 10, 3600
	sc.Radar.VolumeBaselineMin, sc.Radar.SpreadCooldownSec = 1, 86400
	if err := sc.ValidateRadar(); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*ScannerConfig){
		"riseWindow":     func(s *ScannerConfig) { s.Radar.RiseWindowSec = 9 },
		"dropWindow":     func(s *ScannerConfig) { s.Radar.DropWindowSec = 3601 },
		"volumeWindow":   func(s *ScannerConfig) { s.Radar.VolumeWindowSec = 0 },
		"baselineZero":   func(s *ScannerConfig) { s.Radar.VolumeBaselineMin = 0 },
		"baselineLarge":  func(s *ScannerConfig) { s.Radar.VolumeBaselineMin = 71 },
		"riseCooldown":   func(s *ScannerConfig) { s.Radar.RiseCooldownSec = -1 },
		"dropCooldown":   func(s *ScannerConfig) { s.Radar.DropCooldownSec = 86401 },
		"volumeCooldown": func(s *ScannerConfig) { s.Radar.VolumeCooldownSec = -1 },
		"spreadCooldown": func(s *ScannerConfig) { s.Radar.SpreadCooldownSec = 86401 },
		"minRise":        func(s *ScannerConfig) { s.Radar.VolumeMinRisePct = -0.01 },
		"nonfinite":      func(s *ScannerConfig) { s.Radar.VolumeMinRisePct = math.NaN() },
		"infinite":       func(s *ScannerConfig) { s.AlertSpreadPct = math.Inf(1) },
		"rise":           func(s *ScannerConfig) { s.AlertChange1mPct = 0 },
		"drop":           func(s *ScannerConfig) { s.AlertDrop5mPct = 0 },
		"volume":         func(s *ScannerConfig) { s.AlertVolumeRatio = 0 },
		"spread":         func(s *ScannerConfig) { s.AlertSpreadPct = 0 },
	} {
		cfg.Scanner = sc
		edit(&cfg.Scanner)
		if cfg.Validate() == nil {
			t.Errorf("accepted invalid %s", name)
		}
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"scanner":{"radar":{"riseWindowSec":0}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("zero window in a file was silently defaulted")
	}
}
