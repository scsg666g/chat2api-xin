package service

import (
	"context"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/upstream"
)

func waitStudioTask(t *testing.T, s *TaskService, task repository.Task) repository.Task {
	t.Helper()
	for deadline := time.Now().Add(6 * time.Second); time.Now().Before(deadline); {
		s.requests.mu.Lock()
		idle := len(s.requests.running) == 0 && s.requests.pending.Len() == 0
		s.requests.mu.Unlock()
		if idle {
			got, err := s.repo.Task(context.Background(), task.OwnerID, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("studio task did not finish")
	return repository.Task{}
}

func TestResumePollRecoversOriginalEditOnce(t *testing.T) {
	accounts, ai, stub, tokens := setupMultiWebAI(t, map[string]string{"a@test": "late", "b@test": "ok"})
	ai.config.Image.TaskBudget = 10
	ai.config.Image.PollTimeoutSeconds = 1
	ai.config.Image.AccountRetries = 0
	s := NewTaskService(accounts.repo, ai, ai.config, NewRequestLimiter(ai.config))
	ctx := context.Background()
	user := Identity{ID: "owner", Routes: []string{"web"}, Plans: []string{"plus"}}
	ref, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=")
	request := ImageRequest{Prompt: "draw", Model: ai.config.ImageModelName, Count: 1, Images: [][]byte{ref}}
	task, err := s.SubmitImage(ctx, user, request, nil, nil, "image_edit")
	if err != nil {
		t.Fatal(err)
	}
	old := waitStudioTask(t, s, task)
	if !old.CanResumePoll(time.Now()) || old.ConversationID != "cid-late" || old.ResumeUntil > time.Now().Add(resumeLifetime).Unix() {
		t.Fatalf("not a resumable timeout: %+v", old)
	}
	tok := tokens["a@test"]
	stub.mu.Lock()
	stub.behaviorByTok[tok] = "ready"
	stub.mu.Unlock()
	for _, test := range []struct {
		actor Identity
		want  error
	}{
		{Identity{ID: "other"}, repository.ErrNotFound},
		{Identity{ID: user.ID, Routes: []string{"codex"}}, repository.ErrResumeUnavailable},
		{Identity{ID: user.ID, Plans: []string{"free"}}, repository.ErrResumeUnavailable},
	} {
		if _, err := s.ResumePoll(ctx, test.actor, task.ID); !errors.Is(err, test.want) {
			t.Fatalf("permission check: %v", err)
		}
	}

	results := make(chan error, 2)
	for range 2 {
		go func() { _, e := s.ResumePoll(ctx, user, task.ID); results <- e }()
	}
	first, second := <-results, <-results
	if first == nil {
		first, second = second, first
	}
	if !errors.Is(first, repository.ErrResumeUnavailable) || second != nil {
		t.Fatalf("claim: %v, %v", first, second)
	}
	got := waitStudioTask(t, s, task)
	input, _, _ := imageTaskUsage(request, nil)
	if got.Status != "success" || got.ResumeUntil != 0 || len(got.Results) != 1 || got.Results[0].URL == "" ||
		got.InputTokens != input || got.OutputTokens == 0 || got.TotalTokens != input+got.OutputTokens ||
		*got.HistoryID != *old.HistoryID || *got.TurnID != *old.TurnID || got.Error != "" || *got.DurationMS < *old.DurationMS {
		t.Fatalf("recovered task: %+v", got)
	}
	if _, err := s.ResumePoll(ctx, user, task.ID); !errors.Is(err, repository.ErrResumeUnavailable) {
		t.Fatalf("reuse: %v", err)
	}
	a, err := accounts.Account(ctx, tok)
	if err != nil || a.QuotaSpent != 1 || a.DailyImageCount != 1 || a.ImageInflight != 0 {
		t.Fatalf("spent=%d daily=%d inflight=%d err=%v", a.QuotaSpent, a.DailyImageCount, a.ImageInflight, err)
	}
	stub.mu.Lock()
	defer stub.mu.Unlock()
	if stub.callsByTok[tok] != 2 || len(stub.callsByTok) != 1 {
		t.Fatal("expected only the original upload and generation")
	}
}

func TestResumePollRejectsNonTimeout(t *testing.T) {
	task := repository.Task{Type: "image_generation", OutputCount: 1}
	e := newImageError(upstream.ErrImagePollTimeout)
	e.accountID, e.AccountEmail, e.ConversationID = 1, "a@test", "cid"
	if !canOfferResume(task, e) {
		t.Fatal("timeout denied")
	}
	for _, change := range []func(*ImageError){
		func(e *ImageError) { e.Err = upstream.ErrImagePolicy },
		func(e *ImageError) { e.Code = "invalid_image_request" },
		func(e *ImageError) { e.Err = context.Canceled },
		func(e *ImageError) { e.confirmedFour = "无图" },
		func(e *ImageError) { e.ConversationID = "" },
		func(e *ImageError) { e.accountID = 0 },
	} {
		candidate := *e
		change(&candidate)
		if canOfferResume(task, &candidate) {
			t.Fatal("invalid timeout allowed")
		}
	}
	task.OutputCount = 2
	if canOfferResume(task, e) {
		t.Fatal("ambiguous batch allowed")
	}
}

func TestResumePollQueueAndFailedDownload(t *testing.T) {
	accounts, ai, stub, tokens := setupMultiWebAI(t, map[string]string{"a@test": "no_download"})
	ai.config.RequestConcurrency = 1
	s := NewTaskService(accounts.repo, ai, ai.config, NewRequestLimiter(ai.config))
	ctx := context.Background()
	user := Identity{ID: "owner"}
	tok := tokens["a@test"]
	a, err := accounts.Account(ctx, tok)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	task, err := s.repo.CreateTask(ctx, repository.Task{OwnerID: user.ID, Type: "image_generation", OutputCount: 1, Status: "error",
		ConversationID: "cid-no_download", AccountEmail: "a@test", ResumeAccountID: a.ID, ResumeScope: a.AccountID, ResumeUntil: now.Add(time.Minute).Unix(),
		CreatedAt: now, UpdatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	if task.CanResumePoll(now.Add(time.Minute)) {
		t.Fatal("expired grant accepted")
	}
	slot, err := s.requests.Reserve()
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.ResumePoll(ctx, user, task.ID)
	slot.Cancel()
	if !errors.Is(err, ErrRequestConcurrency) {
		t.Fatalf("queue: %v", err)
	}
	if _, err := s.ResumePoll(ctx, user, task.ID); err != nil {
		t.Fatal(err)
	}
	got := waitStudioTask(t, s, task)
	if got.Status != "error" || got.Error == "" || got.ResumeUntil != 0 || len(got.Results) != 0 {
		t.Fatalf("download failure: %+v", got)
	}
	after, err := accounts.Account(ctx, tok)
	if err != nil || after.QuotaSpent != 1 || after.UndeliveredCount != 1 || after.Fail != a.Fail || after.ImageInflight != 0 {
		t.Fatalf("spent=%d undelivered=%d fail=%d inflight=%d err=%v", after.QuotaSpent, after.UndeliveredCount, after.Fail, after.ImageInflight, err)
	}
	stub.mu.Lock()
	defer stub.mu.Unlock()
	if len(stub.callsByTok) != 0 {
		t.Fatal("unexpected submission")
	}
}

func TestResumePollBudgetEndsWithoutCharge(t *testing.T) {
	accounts, ai, stub, tokens := setupMultiWebAI(t, map[string]string{"a@test": "late"})
	ai.config.Image.TaskBudget = 1 // Shorter than the 30s lookup window.
	s := NewTaskService(accounts.repo, ai, ai.config, NewRequestLimiter(ai.config))
	ctx := context.Background()
	user := Identity{ID: "owner"}
	tok := tokens["a@test"]
	a, err := accounts.Account(ctx, tok)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	task, err := s.repo.CreateTask(ctx, repository.Task{
		OwnerID: user.ID, Type: "image_generation", OutputCount: 1, Status: "error",
		ConversationID: "cid-late", AccountEmail: "a@test", ResumeAccountID: a.ID,
		ResumeScope: a.AccountID, ResumeUntil: now.Add(time.Minute).Unix(), CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResumePoll(ctx, user, task.ID); err != nil {
		t.Fatal(err)
	}
	got := waitStudioTask(t, s, task)
	if got.Status != "error" || got.ResumeUntil != 0 || got.Error != ImageContextError(ErrImageBudget).PublicMessage() {
		t.Fatalf("expected budget failure without a new grant: %+v", got)
	}
	after, err := accounts.Account(ctx, tok)
	if err != nil || after.QuotaSpent != 0 || after.Fail != a.Fail || after.ImageInflight != 0 {
		t.Fatalf("spent=%d fail=%d inflight=%d err=%v", after.QuotaSpent, after.Fail, after.ImageInflight, err)
	}
	stub.mu.Lock()
	defer stub.mu.Unlock()
	if len(stub.callsByTok) != 0 {
		t.Fatal("unexpected submission")
	}
}
