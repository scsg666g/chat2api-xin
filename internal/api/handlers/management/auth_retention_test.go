package management

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestFileRetention(t *testing.T) {
	dir := t.TempDir()
	h := &Handler{cfg: &config.Config{AuthDir: dir}, authManager: coreauth.NewManager(nil, nil, nil)}
	r := &h.retention
	r.configure(h)
	start := time.Unix(1800000000, 0)
	add := func(name string, at time.Time) *coreauth.Auth {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		auth, err := h.authManager.Register(context.Background(), &coreauth.Auth{
			ID: name, Provider: "codex", FileName: name, Attributes: map[string]string{coreauth.AttributePath: path},
		})
		if err != nil {
			t.Fatal(err)
		}
		r.observe(auth, at)
		return auth
	}
	a := add("a.json", start)
	b := add("b.json", start.Add(3*time.Second))
	path := a.Attributes[coreauth.AttributePath]
	if first, due := r.times(path); !first.Equal(start) || !due.IsZero() {
		t.Fatal("disabled deletion should only track first registration")
	}
	r.expire(h, start.Add(time.Minute))
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	h.cfg.AuthFileRetentionSeconds = 8
	r.configure(h)
	if err := os.WriteFile(path, []byte("{ }"), 0600); err != nil {
		t.Fatal(err)
	}
	r.observe(a, start.Add(6*time.Second))
	r.expire(h, start.Add(8*time.Second-time.Nanosecond))
	if _, err := os.Stat(path); err != nil {
		t.Fatal("early removal", err)
	}
	r.expire(h, start.Add(8*time.Second))
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("first file did not expire")
	}
	if _, ok := h.authManager.GetByID(a.ID); ok {
		t.Fatal("expired credential is still registered")
	}
	if _, ok := h.authManager.GetByID(b.ID); !ok {
		t.Fatal("second credential expired too early")
	}
	add("a.json", start.Add(9*time.Second))
	if _, due := r.times(path); !due.Equal(start.Add(17 * time.Second)) {
		t.Fatalf("reupload deadline = %v", due)
	}
	h.cfg.AuthFileRetentionSeconds = 0
	r.configure(h)
	r.expire(h, start.Add(12*time.Second))
	if _, ok := h.authManager.GetByID(b.ID); !ok {
		t.Fatal("disabled deletion ran")
	}
	h.cfg.AuthFileRetentionSeconds = 6
	r.configure(h)
	r.expire(h, start.Add(12*time.Second))
	if _, ok := h.authManager.GetByID(b.ID); ok {
		t.Fatal("overdue credential still present after shortening lifetime")
	}
	if err := os.WriteFile(path, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	r.expire(h, start.Add(17*time.Second))
	if _, err := os.Stat(path); err != nil {
		t.Fatal("removed an unobserved replacement", err)
	}
}

func TestFileRetentionConfig(t *testing.T) {
	for _, value := range []string{"-1", "1.5", "9223372037"} {
		if _, err := config.ParseConfigBytes([]byte("config-version: 8\noauth:\n  auth-file-retention-seconds: " + value + "\n")); err == nil {
			t.Errorf("accepted invalid retention %s", value)
		}
	}
	cfg, err := config.ParseConfigBytes([]byte("config-version: 8\noauth:\n  auth-file-retention-seconds: 8\n"))
	if err != nil || cfg.AuthFileRetentionSeconds != 8 {
		t.Fatalf("could not load v8 retention: %v", err)
	}
}
