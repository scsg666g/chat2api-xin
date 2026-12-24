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

func TestSelectionLiveAndHistory(t *testing.T) {
	cfg, limiter := queueFixture(t, 1, 60)
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "selection.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	slot, err := limiter.ReserveRequest(RequestInfo{Kind: "/v1/images/edits"})
	if err != nil {
		t.Fatal(err)
	}
	defer slot.Release()
	log := NewLogService(repo).NewCallLog(slot.Context(), Identity{}, "test", "test", "", "", time.Now())
	_, stop := (&AIService{config: cfg}).imagePlan(slot.Context(), log, 2)
	defer stop()
	ctx := slot.Context()
	first, second := startSelection(log, 0, 1), startSelection(log, 1, 1)
	first.move(selectWait)
	second.move(selectQuota)
	row, err := repo.RequestLog(ctx, slot.ID)
	if err != nil || row.Detail["live_selections"] != nil {
		t.Fatalf("unexpected stored live state: %v %v", err, row.Detail)
	}
	limiter.AttachSelections(row)
	active := row.Detail["live_selections"].([]LiveSelection)
	if len(active) != 2 || len(limiter.Snapshot().Running[0].Selections) != 2 {
		t.Fatal(active)
	}
	var workers sync.WaitGroup
	workers.Go(func() {
		first.move(selectCheck)
		first.checked(ctx, 0, nil)
		first.checked(ctx, 0, context.DeadlineExceeded)
		first.finish(ctx, &ImageError{Code: "insufficient_quota"})
	})
	workers.Go(func() {
		second.checked(ctx, 1, nil)
		second.finish(ctx, nil)
	})
	workers.Wait()
	for _, s := range active {
		if s.Phase != []string{selectWait, selectQuota}[s.Position] {
			t.Fatal("snapshot changed after capture", s)
		}
	}
	retry := startSelection(log, 1, 2)
	retry.finish(ctx, nil)
	if len(limiter.Snapshot().Running[0].Selections) != 0 {
		t.Fatal("stale live selections")
	}
	log.Add("单图失败", map[string]any{"position": 0})
	row, err = repo.RequestLog(ctx, slot.ID)
	if err != nil || row.Detail["live_selections"] != nil || log.retries != 0 || log.polling.GenerationAttempts != 0 {
		t.Fatal("selection must not record a generation or retry", err)
	}
	items := row.Detail["account_selections"].([]any)
	if len(items) != 3 || items[2].(map[string]any)["generation_round"] != 2.0 {
		t.Fatal(items)
	}
	for _, item := range items {
		m := item.(map[string]any)
		if m["position"] == 0.0 && (m["account_select_reason"] != "account_check_timeout" ||
			m["account_check_count"] != 2.0 || m["account_quota_empty_count"] != 1.0 ||
			m["account_check_error_count"] != 1.0 || m["account_check_timeout_count"] != 1.0) {
			t.Fatal(m)
		}
	}
}

func TestSelectionBusyDeadline(t *testing.T) {
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "busy.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	ctx := context.Background()
	email := "busy@example.com"
	if _, _, err := repo.SaveAccounts(ctx, []repository.Account{{Email: &email, AccessToken: "unused", Status: "正常", Quota: 1}}); err != nil {
		t.Fatal(err)
	}
	routes := []string{"web"}
	account, ok, err := repo.AcquireImageAccount(ctx, repository.ImageSelectFilter{Routes: routes}, 1)
	if err != nil || !ok {
		t.Fatal("fixture claim", err)
	}
	defer repo.FinishImageLease(ctx, account, repository.ImageOutcome{Kind: repository.ImageOutcomeReleaseOnly})
	service := NewAccountService(repo, NewProxyService(&config.Config{}))
	wait, cancel := context.WithTimeoutCause(ctx, 150*time.Millisecond, ErrImageBudget)
	defer cancel()
	trace := startSelection(nil, 0, 1)
	_, err = service.acquireImageLease(wait, routes, nil, false, nil, map[string]bool{}, trace)
	trace.finish(wait, err)
	if !errors.Is(err, context.DeadlineExceeded) || trace.Reason != "account_wait_timeout" ||
		trace.Checks != 0 || trace.Busy != 1 || trace.WaitMS <= 0 || trace.TotalMS < trace.WaitMS {
		t.Fatal(trace.selectionMetrics, err)
	}
}

func TestSelectionSubmissionBudget(t *testing.T) {
	p := imagePlan{settings: config.ImageSettings{RetryMinimum: 60}}
	short, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	if e := p.submissionError(short, imageRetry{}); e != nil {
		t.Fatal("first submission must not use the retry minimum", e)
	}
	retry := imageRetry{number: 1}
	if e := p.submissionError(short, retry); e == nil || e.Code != "insufficient_retry_budget" || imageRetryable(e) {
		t.Fatal(e)
	}
	enough, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if e := p.submissionError(enough, retry); e != nil {
		t.Fatal(e)
	}
	cancel()
	if e := p.submissionError(enough, retry); e == nil || e.Code != "request_context_cancelled" {
		t.Fatal(e)
	}
}
