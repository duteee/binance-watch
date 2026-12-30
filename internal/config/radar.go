package config

import (
	"fmt"
	"math"
)

// RadarConfig 仅用于实时异动。量价齐升单独计算涨幅，量比始终用最近一分钟的成交量。
type RadarConfig struct {
	Enabled           bool    `json:"enabled"`
	RiseEnabled       bool    `json:"riseEnabled"`
	DropEnabled       bool    `json:"dropEnabled"`
	VolumeEnabled     bool    `json:"volumeEnabled"`
	SpreadEnabled     bool    `json:"spreadEnabled"`
	RiseWindowSec     int     `json:"riseWindowSec"`
	DropWindowSec     int     `json:"dropWindowSec"`
	VolumeWindowSec   int     `json:"volumeWindowSec"`
	VolumeBaselineMin int     `json:"volumeBaselineMin"`
	VolumeMinRisePct  float64 `json:"volumeMinRisePct"`
	RiseCooldownSec   int     `json:"riseCooldownSec"`
	DropCooldownSec   int     `json:"dropCooldownSec"`
	VolumeCooldownSec int     `json:"volumeCooldownSec"`
	SpreadCooldownSec int     `json:"spreadCooldownSec"`
}

func (s ScannerConfig) legacyRadar() RadarConfig {
	baseline := s.VolumeSurgeWindowMin
	if baseline <= 0 {
		baseline = 60
	}
	return RadarConfig{
		Enabled:     true,
		RiseEnabled: s.AlertChange1mPct > 0, DropEnabled: s.AlertDrop5mPct > 0,
		VolumeEnabled: s.AlertVolumeRatio > 0, SpreadEnabled: s.AlertSpreadPct > 0,
		RiseWindowSec: 60, DropWindowSec: 300, VolumeWindowSec: 60,
		VolumeBaselineMin: min(70, baseline),
	}
}

// ValidateRadar 校验显式配置。旧配置须先迁移，以免把显式零窗口误当缺省值。
func (s ScannerConfig) ValidateRadar() error {
	r := s.Radar
	for _, field := range []struct {
		name            string
		value, min, max int
	}{
		{"riseWindowSec", r.RiseWindowSec, 10, 3600},
		{"dropWindowSec", r.DropWindowSec, 10, 3600},
		{"volumeWindowSec", r.VolumeWindowSec, 10, 3600},
		{"volumeBaselineMin", r.VolumeBaselineMin, 1, 70},
		{"riseCooldownSec", r.RiseCooldownSec, 0, 86400},
		{"dropCooldownSec", r.DropCooldownSec, 0, 86400},
		{"volumeCooldownSec", r.VolumeCooldownSec, 0, 86400},
		{"spreadCooldownSec", r.SpreadCooldownSec, 0, 86400},
	} {
		if field.value < field.min || field.value > field.max {
			return fmt.Errorf("scanner.radar.%s 须在 %d 到 %d 之间", field.name, field.min, field.max)
		}
	}
	for _, field := range []struct {
		name     string
		value    float64
		positive bool
	}{
		{"alertChange1mPct", s.AlertChange1mPct, r.RiseEnabled},
		{"alertDrop5mPct", s.AlertDrop5mPct, r.DropEnabled},
		{"alertVolumeRatio", s.AlertVolumeRatio, r.VolumeEnabled},
		{"alertSpreadPct", s.AlertSpreadPct, r.SpreadEnabled},
		{"radar.volumeMinRisePct", r.VolumeMinRisePct, false},
	} {
		if field.value < 0 || math.IsNaN(field.value) || math.IsInf(field.value, 0) {
			return fmt.Errorf("scanner.%s 须为非负有限数", field.name)
		}
		if field.positive && field.value == 0 {
			return fmt.Errorf("启用异动规则时 scanner.%s 须大于 0", field.name)
		}
	}
	return nil
}
