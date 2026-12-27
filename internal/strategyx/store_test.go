package strategyx

import (
	"binance-trader/internal/config"
	"errors"
	"os"
	"testing"
)

func TestCreateOnceAndPreserveUnreadableDefinition(t *testing.T) {
	fs, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { results <- fs.Create(DefaultStrategy(config.Default())) }()
	}
	a, b := <-results, <-results
	if a != nil {
		a, b = b, a
	}
	if a != nil || !errors.Is(b, os.ErrExist) {
		t.Fatalf("create returned %v and %v", a, b)
	}
	def := DefaultStrategy(config.Default())
	if err := os.WriteFile(fs.path(def.ID), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := fs.Save(def); err == nil {
		t.Fatal("overwrote malformed definition")
	}
	if data, err := os.ReadFile(fs.path(def.ID)); err != nil || string(data) != "{" {
		t.Fatal("lost original")
	}
}

func TestWeeklyHistoricalOnly(t *testing.T) {
	fs, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	def := DefaultStrategy(config.Default())
	def.Timeframe = "1w"
	def.Enabled = true
	if _, err := Compile(def); err != nil {
		t.Fatalf("historical compilation failed: %v", err)
	}
	if err := fs.Save(def); err == nil {
		t.Fatal("weekly enabled with insufficient live bars")
	}
	def.Enabled = false
	if err := fs.Save(def); err != nil {
		t.Fatal(err)
	}
}
