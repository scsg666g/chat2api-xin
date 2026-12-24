package service

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
)

func TestImageHealthLifecycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var h imageHealth
		log := &CallLog{started: time.Now(), detail: map[string]any{}}
		const email = "health@example.com"
		failure := recoveryText(imageReply{}, "当前会话无法调用图片生成工具。")
		fail := func() { h.failed(email, failure, time.Now(), log, 1) }
		check := func(low, blocked bool) {
			t.Helper()
			preferred, eligible := h.exclusions(nil, time.Now())
			if preferred[email] != low || eligible[email] != blocked || h.cooling(email) != blocked {
				t.Fatal(preferred, eligible, h.accounts)
			}
		}
		fail()
		check(true, false)
		time.Sleep(2 * time.Hour)
		check(false, false)
		fail()
		time.Sleep(119 * time.Minute)
		fail()
		check(true, true)
		time.Sleep(29 * time.Minute)
		fail() // a late concurrent failure cannot escalate or extend the pause
		time.Sleep(time.Minute)
		check(false, false)
		fail()
		time.Sleep(119 * time.Minute)
		check(true, true)
		time.Sleep(time.Minute)
		check(false, false)
		h.succeeded(email, log, 1)
		check(false, false)
		if len(log.events) != 5 || log.events[2]["detail"].(map[string]any)["capability_failures"] != 2 ||
			log.events[3]["detail"].(map[string]any)["retry_at"] == nil || log.events[4]["message"] != "账号生图能力已恢复" {
			t.Fatal(log.events)
		}
	})
}

func TestImageHealthOnlyConfirmedFailure(t *testing.T) {
	var h imageHealth
	const chat = "我目前无法在此对话中直接生成图片。"
	for _, failure := range []*ImageError{
		newImageError(errImageUnavailable),
		recoveryText(imageReply{}, chat+"正在生成，请等待。"),
		recoveryText(imageReply{}, chat+"请补充原图。"),
		recoveryText(imageReply{}, chat+"内容违反安全政策。"),
		recoveryText(imageReply{}, "当前请求过于频繁，请稍后重试。"),
		recoveryText(imageReply{}, "图片暂时无法处理，请稍后重试。"),
		recoveryText(imageReply{}, "抱歉，该请求违反了内容政策。"),
		recoveryText(imageReply{}, "仅有一段文字。"),
		{Code: "image_poll_timeout"},
	} {
		h.failed("test", failure, time.Now(), nil, 0)
	}
	if len(h.accounts) != 0 {
		t.Fatal(h.accounts)
	}
}

func TestImageHealthConcurrent(t *testing.T) {
	var h imageHealth
	var wg sync.WaitGroup
	now := time.Now()
	failure := recoveryText(imageReply{}, "我无法在此聊天中直接生成图片。")
	for range 32 {
		wg.Go(func() {
			h.failed("a", failure, now, nil, 0)
			h.exclusions(nil, now)
			h.cooling("a")
			h.succeeded("b", nil, 0)
		})
	}
	wg.Wait()
	if h.accounts["a"].failures != 2 || !h.cooling("a") {
		t.Fatal(h.accounts)
	}
}

func TestImageHealthSelection(t *testing.T) {
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "health.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	ctx := t.Context()
	a, b := "first@example.com", "second@example.com"
	for _, email := range []string{a, b} {
		if _, _, err := repo.SaveAccounts(ctx, []repository.Account{{Email: &email, AccessToken: "unused", Quota: 3}}); err != nil {
			t.Fatal(err)
		}
	}
	s := NewAccountService(repo, NewProxyService(&config.Config{}))
	routes := []string{"web"}
	failure := recoveryText(imageReply{}, "我目前无法在此聊天中直接生成图片。")
	s.imageHealth.failed(a, failure, time.Now(), nil, 0)
	used := map[string]bool{}
	pick := func(want string) {
		t.Helper()
		preferred, eligible := s.imageHealth.exclusions(used, time.Now())
		item, ok, err := s.acquireImageCandidate(ctx, routes, nil, true, preferred, eligible)
		if err != nil || !ok || *item.Email != want {
			t.Fatalf("want %s, acquired=%v err=%v", want, ok, err)
		}
		if err := repo.ReleaseImageAccountByID(ctx, item.ID); err != nil {
			t.Fatal(err)
		}
	}
	pick(b)
	if len(used) != 0 {
		t.Fatal("priority polluted attempted set")
	}
	used[b] = true
	pick(a)
	s.imageHealth.failed(a, failure, time.Now(), nil, 0)
	_, err = s.ImageToken(ctx, routes, nil, false, used)
	if !errors.Is(err, errImageUnavailable) || imageRetryable(newImageError(err)) {
		t.Fatal("expected immediate non-retryable cooldown", err)
	}
	log := &CallLog{started: time.Now(), identity: Identity{Routes: routes}, detail: map[string]any{}}
	api := AIService{accounts: s}
	left := 1
	_, again, cause := api.generateImage(ctx, ImageRequest{}, log, 0, used, imageRetry{number: 1, previous: failure}, testImagePlan(t), &left)
	if again || cause != failure || len(log.events) != 1 || log.events[0]["message"] != "图片重试已跳过" {
		t.Fatal("no substitute must preserve previous error", cause, log.events)
	}
	text, err := repo.NextTextAccount(ctx, nil, []string{b})
	if err != nil || *text.Email != a || text.Quota != 3 || text.ImageInflight != 0 || text.Fail != 0 {
		t.Fatal("image cooldown affected text or account counters", err)
	}
	s.imageHealth.succeeded(a, nil, 0)
	pick(a)
}
