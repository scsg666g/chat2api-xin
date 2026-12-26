package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
)

const imageMB = 1 << 20

func capacityFile(t *testing.T, s *ImageService, name string, size int64, age int) string {
	t.Helper()
	path := filepath.Join(s.root, name)
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, size); err != nil {
		t.Fatal(err)
	}
	stamp := time.Now().Add(-time.Duration(age) * time.Hour)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestImageCapacityThreshold(t *testing.T) {
	ctx := t.Context()
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "files.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	s := &ImageService{config: &config.Config{}, repo: repo, root: t.TempDir()}
	// Use smaller units to exercise the same strict crossing as 10000 + 1.
	old := capacityFile(t, s, "z.png", 6*imageMB, 4)
	thumb := capacityFile(t, s, "z_thumbnail.png", imageMB, 1)
	both := capacityFile(t, s, "b.webp", 4*imageMB, 3)
	notes := capacityFile(t, s, "notes.txt", imageMB, 5)
	for _, f := range []repository.File{
		{Kind: "image", Path: "z.png", Local: true, Storage: "local"},
		{Kind: "image", Path: "b.webp", Local: true, WebDAV: true, Storage: "both", RemoteURL: "remote"},
	} {
		if err := repo.SaveFile(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	s.config.Image.CleanupMB = 10
	check := func(want int64) {
		t.Helper()
		if used, err := s.cleanupBySize(ctx, int64(s.config.Image.CleanupMB)<<20); err != nil || used != want {
			t.Fatalf("used=%d want=%d err=%v", used, want, err)
		}
	}
	check(10 * imageMB)
	newest := capacityFile(t, s, "a.jpg", 1, 0)
	s.config.Image.CleanupMB = 0
	check(0)
	if stats, err := s.Stats(); err != nil || stats["image_size_bytes"] != int64(10*imageMB+1) {
		t.Fatal(stats, err)
	}
	s.config.Image.CleanupMB = 10
	check(1)
	for _, path := range []string{old, both, thumb} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("not removed: %s", path)
		}
	}
	for _, path := range []string{newest, notes} {
		if _, err := os.Stat(path); err != nil {
			t.Error(err)
		}
	}
	if _, err := repo.File(ctx, "z.png"); !errors.Is(err, repository.ErrNotFound) {
		t.Fatal("stale local index", err)
	}
	if f, err := repo.File(ctx, "b.webp"); err != nil || f.Local || !f.WebDAV || f.Storage != "webdav" || f.RemoteURL != "remote" {
		t.Fatal(f, err)
	}
}

func TestImageCapacityBatches(t *testing.T) {
	s := &ImageService{config: &config.Config{}, root: t.TempDir(), writing: map[string]int{"saving.png": 1}}
	s.config.Image.CleanupMB = 1
	inProgress := capacityFile(t, s, "saving.png", imageMB, 5)
	for i := range 257 {
		capacityFile(t, s, fmt.Sprintf("%03d.png", i), imageMB/128, 2)
	}
	if used, err := s.cleanupBySize(t.Context(), imageMB); err != nil || used != imageMB/128 {
		t.Fatal(used, err)
	}
	if _, err := os.Stat(inProgress); err != nil {
		t.Fatal(err)
	}
	delete(s.writing, "saving.png")
	big := capacityFile(t, s, "new.png", 2*imageMB, 0)
	if used, err := s.cleanupBySize(t.Context(), imageMB); err != nil || used != 2*imageMB {
		t.Fatal(used, err)
	}
	if _, err := os.Stat(big); err != nil {
		t.Fatal(err)
	}
}

func TestImageCapacityWholeFiles(t *testing.T) {
	s := &ImageService{config: &config.Config{}, root: t.TempDir()}
	s.config.Image.CleanupMB = 1
	capacityFile(t, s, "old.png", imageMB+10, 3)
	capacityFile(t, s, "middle.png", imageMB/2, 2)
	capacityFile(t, s, "recent.png", imageMB/2, 1)
	// The first whole-file removal already reaches the exact threshold.
	if used, err := s.cleanupBySize(t.Context(), imageMB); err != nil || used != imageMB {
		t.Fatal(used, err)
	}
}

func TestImageCapacityWatcher(t *testing.T) {
	t.Setenv("CHATGPT2API_AUTH_KEY", "test-only")
	cfg, err := config.Load(filepath.Join(t.TempDir(), "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "files.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	s := NewImageService(repo, cfg)
	s.root = t.TempDir()
	old := capacityFile(t, s, "old.png", imageMB, 4)
	other := capacityFile(t, s, "other.png", imageMB, 3)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); s.watchLocalUsage(ctx) }()
	defer func() { stop(); <-done }()
	waitRemoved := func(path string) {
		t.Helper()
		until := time.Now().Add(5 * time.Second)
		for time.Now().Before(until) {
			if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("not removed: %s", path)
	}
	if _, err := cfg.Update(map[string]any{"image_cleanup_mb": 1}); err != nil {
		t.Fatal(err)
	}
	waitRemoved(old)
	if _, err := s.Save(ctx, makeValidPNG(t, 5, 6, 7), ""); err != nil {
		t.Fatal(err)
	}
	waitRemoved(other)
}
