package service

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/upstream"
)

func TestMonitorConversationIsolation(t *testing.T) {
	cfg, limiter := queueFixture(t, 2, 30)
	slot, err := limiter.ReserveRequest(RequestInfo{Kind: "/v1/images/edits", Source: "API"})
	if err != nil {
		t.Fatal(err)
	}
	defer slot.Release()
	log := &CallLog{detail: map[string]any{}}
	_, stop := (&AIService{config: cfg}).imagePlan(slot.Context(), log, 2)
	defer stop()
	trace := (&upstream.OpenAIBackendAPI{}).TrackConversation()
	log.setConversation(0, trace)
	log.setConversation(1, (&upstream.OpenAIBackendAPI{}).TrackConversation())
	first := limiter.Snapshot().Running[0]
	trace.Write([]byte("sample"))
	second := limiter.Snapshot().Running[0]
	if len(first.Conversations) != 2 || first.Conversations[0].LastData != 0 ||
		second.Conversations[0].LastData == 0 || second.Conversations[1].LastData != 0 {
		t.Fatalf("live snapshot mixed image attempts: %+v %+v", first, second)
	}
	log.setConversation(0, nil)
	if live := limiter.Snapshot().Running[0].Conversations; len(live) != 1 || live[0].Position != 1 {
		t.Fatalf("wrong active image: %+v", live)
	}
	log.setConversation(0, (&upstream.OpenAIBackendAPI{}).TrackConversation())
	retry := limiter.Snapshot().Running[0]
	if retry.Conversations[0].LastData != 0 || retry.Until != first.Until {
		t.Fatalf("retry inherited activity or changed budget: %+v", retry)
	}
}

func TestMonitorPersistenceAndIsolation(t *testing.T) {
	cfg, l := queueFixture(t, 2, 30)
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "monitor.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	stop, err := l.StartMonitor(repo)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	a, _ := l.ReserveRequest(RequestInfo{Kind: "/v1/messages", Source: "API"})
	a.SetModel("example")
	b, _ := l.ReserveRequest(RequestInfo{Kind: "image_generation", Source: "创作台"})
	c, _ := l.Reserve()
	if _, err := l.Reserve(); err != ErrQueueFull {
		t.Fatal(err)
	}
	live := l.Snapshot()
	if len(live.Running) != 1 || live.Running[0].Model != "example" || len(live.Waiting) != 2 || live.Waiting[0].Kind != "image_generation" || live.Waiting[0].Deadline-live.Waiting[0].Started != 30000 {
		t.Fatal(live)
	}
	c.Cancel()
	c.Cancel()
	a.Release()
	if err = b.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	d, _ := l.Reserve()
	d.Expire()
	d.Cancel()
	stop()
	live = l.Snapshot()
	today := live.Today
	if today.Queued != 3 || today.Granted != 1 || today.Cancelled != 1 || today.Full != 1 || today.Timeout != 1 || today.Active != 1 || today.Waiting != 2 {
		t.Fatal(today)
	}
	p, err := repo.QueueRecords(ctx, repository.QueueFilter{}, 1, 20)
	if err != nil || p.Total != 4 {
		t.Fatal(p, err)
	}
	if n, err := repo.ClearQueueRecords(ctx, repository.QueueFilter{}, p.Through); n != 4 || err != nil {
		t.Fatal(n, err)
	}
	if v := l.Snapshot(); v.Today != today || len(v.Running) != 1 {
		t.Fatal(v)
	}
	b.Release()
	restored := NewRequestLimiter(cfg)
	done, err := restored.StartMonitor(repo)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if v := restored.Snapshot(); v.Today != today || len(v.Running) != 0 || len(v.Waiting) != 0 {
		t.Fatal(v)
	}
	points, err := restored.Trend(ctx, repo, time.Hour, time.Minute)
	if err != nil || len(points) != 60 {
		t.Fatal(err)
	}
	found := false
	for _, p := range points {
		if p.Waiting == 2 {
			found = true
		}
	}
	if !found {
		t.Fatal("queue peak lost")
	}
}
