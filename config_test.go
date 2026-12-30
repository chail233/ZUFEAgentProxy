package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestConfigFirstRun(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	cfg, err := loadConfig(path)
	if err != nil || cfg.listenAddr() != "127.0.0.1:4433" {
		t.Fatalf("first run: %v, %v", cfg, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["host"] != "127.0.0.1" || fields["port"] != float64(4433) || len(fields) != 2 {
		t.Fatal("expected only the default host and port")
	}
}

func TestConfigPreservesExistingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	for _, tc := range []struct {
		data  string
		valid bool
	}{
		{`{"host":"localhost","port":9090}`, true},
		{`{"host":"","port":4433}`, false},
		{`{"host":"localhost","port":0}`, false},
		{`{"host":"localhost","port":65536}`, false},
		{`{"host":`, false},
		{`{}`, false},
	} {
		if err := os.WriteFile(path, []byte(tc.data), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := loadConfig(path)
		if tc.valid && cfg.listenAddr() != "localhost:9090" {
			t.Errorf("unexpected address %s", cfg.listenAddr())
		}
		if (err == nil) != tc.valid {
			t.Errorf("config %s returned unexpected error: %v", tc.data, err)
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != tc.data {
			t.Fatal("existing configuration was overwritten")
		}
	}
}
