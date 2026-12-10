package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestValidateBind(t *testing.T) {
	for _, value := range []string{"127.0.0.1", "0.0.0.0", "::1", "::", "fe80::1%eth0", "localhost"} {
		if err := validateBind(value); err != nil {
			t.Errorf("validateBind(%q) = %v", value, err)
		}
	}
	for _, value := range []string{"127.0.0.1:8080", "localhost:3000", "[::1]", "1.2.3.4/24", "127.0.0.1 192.168.1.1"} {
		if err := validateBind(value); err == nil {
			t.Errorf("validateBind(%q) = nil, want error", value)
		}
	}
}

func TestLoadBind(t *testing.T) {
	t.Setenv("CHATGPT2API_AUTH_KEY", "test-key")
	t.Setenv("PORT", "3999")
	path := filepath.Join(t.TempDir(), "config.yaml")

	t.Setenv("BIND_ADDR", " 127.0.0.1 ")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Bind != "127.0.0.1" || cfg.Port != "3999" {
		t.Fatalf("Bind = %q, Port = %q", cfg.Bind, cfg.Port)
	}

	t.Setenv("BIND_ADDR", "127.0.0.1:8080")
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "PORT") {
		t.Fatalf("Load error = %v, want hint about PORT", err)
	}
}

func TestSaveSettingsThroughConfigSymlink(t *testing.T) {
	t.Setenv("CHATGPT2API_AUTH_KEY", "test-key")
	dir := t.TempDir()
	state := filepath.Join(dir, "settings")
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(state, "config.yaml")
	if err := os.WriteFile(target, []byte("request_concurrency: 7\n"), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.yaml")
	if err := os.Symlink(filepath.Join("settings", "config.yaml"), path); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink creation unavailable: %v", err)
		}
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Update(map[string]any{"request_concurrency": 32.0}); err != nil {
		t.Fatal(err)
	}
	if cfg.RequestConcurrencyLimit() != 32 {
		t.Fatal("the live limit was not updated")
	}
	if link, err := os.Readlink(path); err != nil || link != filepath.Join("settings", "config.yaml") {
		t.Fatalf("config link was changed: %q, %v", link, err)
	}
	reloaded, err := Load(target)
	if err != nil || reloaded.RequestConcurrencyLimit() != 32 {
		t.Fatalf("limit was not saved to the symlink target: %v", err)
	}
}
