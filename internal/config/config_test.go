package config

import (
	"os"
	"path/filepath"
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
