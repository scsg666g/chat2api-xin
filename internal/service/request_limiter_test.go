package service

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
)

func queueFixture(t *testing.T, size, seconds int) (*config.Config, *RequestLimiter) {
	t.Helper()
	t.Setenv("CHATGPT2API_AUTH_KEY", "test-only")
	cfg, err := config.Load(filepath.Join(t.TempDir(), "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = cfg.Update(map[string]any{"request_concurrency": 1, "request_queue_size": size, "request_queue_timeout_secs": seconds})
	if err != nil {
		t.Fatal(err)
	}
	return cfg, NewRequestLimiter(cfg)
}

func TestQueueResizeFIFO(t *testing.T) {
	cfg, l := queueFixture(t, 3, 30)
	initial, err := l.Reserve()
	if err != nil {
		t.Fatal(err)
	}
	var waiting []*Reservation
	for range 3 {
		r, err := l.Reserve()
		if err != nil {
			t.Fatal(err)
		}
		waiting = append(waiting, r)
	}
	if _, err := l.Reserve(); err != ErrQueueFull {
		t.Fatal("queue overfilled")
	}
	if _, err := cfg.Update(map[string]any{"request_queue_size": 0, "request_queue_timeout_secs": 1, "request_concurrency": 2}); err != nil {
		t.Fatal(err)
	}
	l.Reschedule()
	if !waiting[0].granted || waiting[1].granted || time.Until(waiting[1].deadline) < 10*time.Second {
		t.Fatal("queue order or deadline changed")
	}
	if _, err := l.Reserve(); err != ErrRequestConcurrency {
		t.Fatal("queue should be disabled for new requests")
	}
	if _, err := cfg.Update(map[string]any{"request_concurrency": 1}); err != nil {
		t.Fatal(err)
	}
	initial.Release()
	if waiting[1].granted {
		t.Fatal("reduced concurrency ignored")
	}
	waiting[0].Release()
	if !waiting[1].granted || waiting[2].granted {
		t.Fatal("FIFO order lost")
	}
	if _, err := cfg.Update(map[string]any{"request_concurrency": 0}); err != nil {
		t.Fatal(err)
	}
	l.Reschedule()
	if !waiting[2].granted || l.pending.Len() != 0 {
		t.Fatal("unlimited setting did not drain queue")
	}
	waiting[1].Release()
	waiting[2].Release()
}

func TestCancellationDuringHandoff(t *testing.T) {
	_, l := queueFixture(t, 2, 30)
	for range 200 {
		initial, err := l.Reserve()
		if err != nil {
			t.Fatal(err)
		}
		first, err := l.Reserve()
		if err != nil {
			t.Fatal(err)
		}
		second, err := l.Reserve()
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		wg.Go(initial.Release)
		cancel()
		if err := first.Wait(ctx); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		wg.Wait()
		if !second.granted || len(l.running) != 1 || l.pending.Len() != 0 {
			t.Fatal("lost or duplicated slot")
		}
		second.Release()
	}
}

func TestQueuedTaskTimeout(t *testing.T) {
	cfg, l := queueFixture(t, 1, 1)
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	ctx := context.Background()
	initial, err := l.Reserve()
	if err != nil {
		t.Fatal(err)
	}
	tasks := NewTaskService(repo, nil, cfg, l)
	submitCtx, cancel := context.WithCancel(ctx)
	item, err := tasks.SubmitImage(submitCtx, Identity{ID: "local"}, ImageRequest{Prompt: "test", Count: 1}, nil, nil, "image_generation")
	cancel()
	if err != nil || item.Status != "queued" || item.ID == 0 || item.HistoryID == nil || *item.HistoryID != item.ID {
		t.Fatalf("submit: %v %v", item, err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		item, err = repo.Task(ctx, "local", item.ID)
		if err != nil {
			t.Fatal(err)
		}
		if item.Status == "error" {
			if item.Error != ErrQueueTimeout.Error() || item.StartedAt != nil || item.EndedAt == nil {
				t.Fatal("incorrect task state")
			}
			initial.Release()
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("task remained queued after deadline")
}
