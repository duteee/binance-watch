package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultValidateAndFeed(t *testing.T) {
	c := Default()
	if err := c.Validate(); err != nil {
		t.Fatalf("default config should validate: %v", err)
	}
	if c.Market.Feed != "binance" || c.Execution.Mode != "live" {
		t.Fatalf("defaults: feed=%s mode=%s, want binance/live", c.Market.Feed, c.Execution.Mode)
	}
	bad := Default()
	bad.Risk.MaxOrderUSDT = 0
	if err := bad.Validate(); err == nil {
		t.Fatal("zero maxOrderUsdt must be rejected")
	}
}

func TestLoadNormalizesLegacyFeed(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "c.json")
	if err := os.WriteFile(p, []byte("{\"market\":{\"feed\":\"sim\",\"universe\":\"spot\"}}"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Get().Market.Feed; got != "binance" {
		t.Fatalf("legacy feed must normalize to binance, got %s", got)
	}
}

func TestScannerConfigHotUpdate(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "c.json")
	if err := os.WriteFile(p, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	// 旧配置文件无 scanner 段时应回退默认窗口，且默认含 24h 窗口（86400 由迁移并入）。
	if got := m.Get().Scanner; len(got.ChangeWindowsSec) != 4 || got.ChangeWindowsSec[3] != 86400 || !got.ShowChange24h || got.VolatilityWindowSec != 900 {
		t.Fatalf("scanner defaults wrong: %+v", got)
	}
	patch := m.Get()
	patch.Scanner = ScannerConfig{ChangeWindowsSec: []int{1800, 30, 120, 120}, VolatilityWindowSec: 300, ShowChange24h: false}
	if _, err := m.Update(patch); err != nil {
		t.Fatalf("update scanner: %v", err)
	}
	got := m.Get().Scanner
	if len(got.ChangeWindowsSec) != 3 || got.ChangeWindowsSec[0] != 30 || got.ChangeWindowsSec[1] != 120 || got.ChangeWindowsSec[2] != 1800 {
		t.Fatalf("scanner windows not normalized/applied: %+v", got)
	}
	if got.VolatilityWindowSec != 300 || got.ShowChange24h {
		t.Fatalf("scanner vol/show24h wrong: %+v", got)
	}
	if ws := m.Get().ScannerWindows(); len(ws) != 3 {
		t.Fatalf("ScannerWindows() = %v", ws)
	}
	// 落盘后重载仍生效。
	m2, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if got2 := m2.Get().Scanner; len(got2.ChangeWindowsSec) != 3 || got2.ChangeWindowsSec[2] != 1800 || got2.ShowChange24h {
		t.Fatalf("scanner not persisted: %+v", got2)
	}
}

func TestSetUniverseRuntime(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "c.json")
	if err := os.WriteFile(p, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetUniverseRuntime("coinm"); err != nil {
		t.Fatal(err)
	}
	got := m.Get()
	if got.Market.Universe != "coinm" || !strings.Contains(got.Binance.APIBase, "dapi.binance.com") {
		t.Fatalf("coinm runtime switch wrong: universe=%s apiBase=%s", got.Market.Universe, got.Binance.APIBase)
	}
	b, _ := os.ReadFile(p)
	if !strings.Contains(string(b), "coinm") {
		t.Fatal("runtime switch must persist to config file")
	}
	if err := m.SetUniverseRuntime("bogus"); err == nil {
		t.Fatal("invalid universe must be rejected")
	}
}

func TestValidateExecutionAndRiskGuards(t *testing.T) {
	c := Default()
	c.Execution.Mode = "paper"
	if err := c.Validate(); err == nil {
		t.Fatal("unsupported execution.mode must be rejected")
	}
	c = Default()
	c.Execution.OrderType = "LIMIT"
	if err := c.Validate(); err == nil {
		t.Fatal("unsupported execution.orderType must be rejected")
	}
	c = Default()
	c.Execution.OrderType = "LIMIT_IOC"
	c.Execution.MaxSlippageBps = 50
	if err := c.Validate(); err != nil {
		t.Fatalf("LIMIT_IOC with valid slippage should pass: %v", err)
	}
	c.Execution.MaxSlippageBps = 2000
	if err := c.Validate(); err == nil {
		t.Fatal("maxSlippageBps > 1000 must be rejected")
	}
	c = Default()
	c.Risk.DailyLossLimitPct = 105
	if err := c.Validate(); err == nil {
		t.Fatal("dailyLossLimitPct > 100 must be rejected")
	}
	c = Default()
	c.Risk.CapitalUSDT = 0
	if err := c.Validate(); err == nil {
		t.Fatal("zero capitalUsdt must be rejected")
	}
}

func TestLoadMigratesLegacyStrategyToScanner(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	legacy := `{
		"strategy": {
			"volumeSurgeWindowMin": 20,
			"priceChange1mPct": 5.5,
			"priceDrop5mPct": 6.2,
			"volumeSurgeRatio": 4.8,
			"spreadExpandPct": 1.1
		}
	}`
	if err := os.WriteFile(p, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	sc := m.Get().Scanner
	if sc.VolumeSurgeWindowMin != 20 || sc.AlertChange1mPct != 5.5 || sc.AlertDrop5mPct != 6.2 ||
		sc.AlertVolumeRatio != 4.8 || sc.AlertSpreadPct != 1.1 {
		t.Fatalf("expected legacy strategy thresholds migrated to scanner, got %+v", sc)
	}
	// Update() 只保存 scanner 展示阈值，不回退
	patch := m.Get()
	patch.Scanner.AlertChange1mPct = 3.3
	patch.Scanner.VolumeSurgeWindowMin = 15
	if _, err := m.Update(patch); err != nil {
		t.Fatal(err)
	}
	m2, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if m2.Get().Scanner.AlertChange1mPct != 3.3 || m2.Get().Scanner.VolumeSurgeWindowMin != 15 {
		t.Fatalf("expected scanner thresholds persisted across reload, got %+v", m2.Get().Scanner)
	}
}
