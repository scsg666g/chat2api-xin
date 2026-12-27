package service

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
	upstream "github.com/basketikun/chatgpt2api/internal/upstream"
)

func TestTenImagesBoundedAndOrdered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := testImagePlan(t)
		var active, peak atomic.Int32
		items, failure := p.run(10, nil, func(ctx context.Context, i int, _ map[string]bool, _ imageRetry, _ *int) (ImageResult, bool, *ImageError) {
			n := active.Add(1)
			defer active.Add(-1)
			for prev := peak.Load(); n > prev && !peak.CompareAndSwap(prev, n); prev = peak.Load() {
			}
			time.Sleep(time.Duration(10-i) * time.Millisecond)
			return ImageResult{}, false, nil
		})
		if failure != nil || len(items) != 10 || peak.Load() != 4 {
			t.Fatal(failure, len(items), peak.Load())
		}
		for i, item := range items {
			if item.Position != i {
				t.Fatal(i, item.Position)
			}
		}
	})
}

func TestBudgetPinnedBeforeQueueAndAdminCancellation(t *testing.T) {
	cfg, l := queueFixture(t, 2, 300)
	a, _ := l.ReserveRequest(RequestInfo{Kind: "/v1/images/generations"})
	b, _ := l.ReserveRequest(RequestInfo{Kind: "/v1/images/edits"})
	if b.deadline.Sub(b.at) != 240*time.Second || len(b.ID) != 32 {
		t.Fatal("queue exceeds budget")
	}
	if _, err := cfg.Update(map[string]any{"image_api_budget_secs": 180, "image_poll_timeout_secs": 80}); err != nil {
		t.Fatal(err)
	}
	c, _ := l.ReserveRequest(RequestInfo{Kind: "/v1/images/generations"})
	if c.deadline.Sub(c.at) != 180*time.Second || c.settings.PollTimeoutSeconds != 80 || b.settings.PollTimeoutSeconds != 100 {
		t.Fatal("request settings were not pinned")
	}
	if !l.CancelRequest(b.ID) || l.CancelRequest(b.ID) || !errors.Is(b.Wait(b.Context()), ErrAdminCancelled) {
		t.Fatal("queued cancel")
	}
	if !l.CancelRequest(a.ID) || !errors.Is(context.Cause(a.Context()), ErrAdminCancelled) {
		t.Fatal("running cancel")
	}
	snap := l.Snapshot()
	if len(snap.Running) != 1 || !snap.Running[0].Cancelling || len(snap.Waiting) != 1 {
		t.Fatal("slot released prematurely")
	}
	a.Release()
	if err := c.Wait(c.Context()); err != nil {
		t.Fatal(err)
	}
	c.Release()
	snap = l.Snapshot()
	if len(snap.Running) != 0 || snap.Today.Cancelled != 1 || snap.Today.Granted != 1 {
		t.Fatal(snap)
	}
}

func TestBudgetDeadlineAndNonImageIsolation(t *testing.T) {
	cfg, l := queueFixture(t, 2, 60)
	a, _ := l.ReserveRequest(RequestInfo{Kind: "/v1/audio/speech"})
	defer a.Release()
	if _, ok := a.Context().Deadline(); ok {
		t.Fatal("budget leaked to audio")
	}
	ctx, stop := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer stop()
	b, err := l.ReserveContext(ctx, RequestInfo{Kind: "/v1/images/edits"})
	if err != nil {
		t.Fatal(err)
	}
	if deadline, _ := ctx.Deadline(); !b.deadline.Equal(deadline) {
		t.Fatal("caller deadline ignored")
	}
	if err = b.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) || l.Snapshot().Today.Timeout != 1 {
		t.Fatal(err)
	}
	cfgImage := cfg.ImageSnapshot()
	ctx = context.WithValue(context.Background(), arrivalKey{}, arrival{time.Now().Add(-361 * time.Second), cfgImage})
	if _, err = l.ReserveContext(ctx, RequestInfo{Source: "创作台"}); !errors.Is(err, ErrImageBudget) {
		t.Fatal(err)
	}
}

func testImagePlan(t *testing.T) imagePlan {
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(stop)
	return imagePlan{settings: config.ImageSettings{AccountRetries: 3, PollRetries: 1, LogReplies: true}, result: ctx, generate: ctx, arrived: time.Now()}
}
func TestMultiImagePartialPreservesOrderAndStrictMode(t *testing.T) {
	plan := testImagePlan(t)
	try := func(_ context.Context, i int, _ map[string]bool, _ imageRetry, _ *int) (ImageResult, bool, *ImageError) {
		if i == 1 {
			return ImageResult{}, false, &ImageError{Err: errors.New("rejected"), Code: "content_policy_violation", Status: 400}
		}
		return ImageResult{URL: "saved"}, false, nil
	}
	results, first := plan.run(3, nil, try)
	if len(results) != 2 || results[0].Position != 0 || results[1].Position != 2 || first.Code != "content_policy_violation" {
		t.Fatal(results, first)
	}
	if got, err := plan.finish(nil, 3, results, first); err == nil || len(got) != 0 {
		t.Fatal("strict mode")
	}
	plan.partial = true
	if got, err := plan.finish(nil, 3, results, first); err != nil || len(got) != 2 {
		t.Fatal(got, err)
	}
	if _, err := plan.finish(nil, 3, nil, first); err == nil {
		t.Fatal("empty success")
	}
	if _, err := plan.finish(nil, 3, results, ImageContextError(ErrAdminCancelled)); err == nil {
		t.Fatal("cancelled request returned partial")
	}
}
func TestPollRetryAndTransferLimits(t *testing.T) {
	plan := testImagePlan(t)
	calls := 0
	poll := func(context.Context, int, map[string]bool, imageRetry, *int) (ImageResult, bool, *ImageError) {
		calls++
		return ImageResult{}, true, newImageError(upstream.ErrImagePollTimeout)
	}
	log := &CallLog{started: time.Now(), detail: map[string]any{}}
	if _, e := plan.one(0, log, poll); e.Code != "image_poll_timeout" || calls != 2 {
		t.Fatal(calls, e)
	}
	last := log.events[len(log.events)-1]["detail"].(map[string]any)
	if last["retry_stop"] != true || last["generation_round"] != 2 || last["retry_reason"] != "轮询超时重试上限为 1 次" {
		t.Fatal(last)
	}
	plan.settings.AccountRetries = 0
	plan.one(0, log, poll)
	if last := log.events[len(log.events)-1]["detail"].(map[string]any); last["retry_reason"] != "单图重试总上限为 0 次" {
		t.Fatal(last)
	}
	plan.settings.AccountRetries = 3
	plan.settings.RetryMinimum = 60
	calls = 0
	if _, e := plan.one(0, nil, poll); e.Code != "insufficient_retry_budget" || calls != 1 {
		t.Fatal(calls, e)
	}
	calls = 0
	left := 1
	if err := retryTransfer(plan.result, 2, &left, "下载图片", nil, 0, func() error {
		calls++
		if calls == 1 {
			return errors.New("temporary")
		}
		return nil
	}); err != nil || left != 0 || calls != 2 {
		t.Fatal(calls, err)
	}
	if err := retryTransfer(plan.result, 1, &left, "保存图片", nil, 0, func() error { calls++; return errors.New("storage") }); err == nil || calls != 3 {
		t.Fatal("shared retry ceiling")
	}
}
func TestImageDeadlineLeavesResultReserve(t *testing.T) {
	cfg, l := queueFixture(t, 1, 60)
	settings := cfg.ImageSnapshot()
	settings.APIBudget = 2
	settings.ResultReserve = 1
	ctx := context.WithValue(context.Background(), arrivalKey{}, arrival{time.Now().Add(-1100 * time.Millisecond), settings})
	slot, err := l.ReserveContext(ctx, RequestInfo{Kind: "/v1/images/generations"})
	if err != nil {
		t.Fatal(err)
	}
	defer slot.Release()
	call := &CallLog{started: time.Now(), detail: map[string]any{}}
	plan, stop := (&AIService{config: cfg}).imagePlan(slot.Context(), call, 2)
	defer stop()
	if context.Cause(plan.generate) != ErrImageBudget || plan.result.Err() != nil {
		t.Fatal("reserve lost")
	}
	if _, e := plan.one(0, nil, nil); e.Code != "request_budget_exceeded" {
		t.Fatal(e)
	}
}
func TestImageQualityAndRequestLog(t *testing.T) {
	cfg, l := queueFixture(t, 1, 60)
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "quality.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	slot, _ := l.ReserveRequest(RequestInfo{Source: "创作台", Kind: "image_generation"})
	defer slot.Release()
	call := NewLogService(repo).NewCallLog(slot.Context(), Identity{}, "test", "test", "test", "", time.Now())
	plan, stop := (&AIService{config: cfg}).imagePlan(slot.Context(), call, 2)
	defer stop()
	direct := &lookupStub{early: []string{"ready"}}
	if _, err := plan.resolveImage(plan.generate, direct, imageReply{text: "说明"}, 0, imageRetry{}, call); err != nil {
		t.Fatal(err)
	}
	plan.settings.RecheckWait = 0
	for _, late := range [][]string{{"recovered"}, nil} {
		m := &lookupStub{pollErr: upstream.ErrImagePollTimeout, late: late}
		_, _ = plan.resolveImage(plan.generate, m, imageReply{}, 1, imageRetry{}, call)
	}
	call.Add("多图共享重试额度不足", map[string]any{"position": 1})
	call.Add("下载图片", map[string]any{"position": 1})
	call.Add("图片已保存", map[string]any{"position": 0})
	if stage := l.Snapshot().Running[0].Stage; stage != "下载图片" || call.detail["stage"] != stage {
		t.Fatal("saved image masked active worker", stage)
	}
	call.Add("下载图片重试", map[string]any{"attempt": 1, "position": 1})
	if r := l.Snapshot().Running[0]; r.Saved != 1 || r.Retries != 1 || r.Total != 2 || r.LogID != slot.ID {
		t.Fatal(r)
	}
	call.Add("单图失败", map[string]any{"position": 1})
	if stage := l.Snapshot().Running[0].Stage; stage != "汇总结果" {
		t.Fatal(stage)
	}
	_, err = plan.finish(call, 2, []ImageResult{{URL: "test"}}, newImageError(upstream.ErrImagePollTimeout))
	if err != nil {
		t.Fatal(err)
	}
	item, err := repo.RequestLog(context.Background(), slot.ID)
	if err != nil || item.Status != "partial" {
		t.Fatal(item, err)
	}
	rows, err := repo.ImageMetrics(context.Background(), 0)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	q := SummarizeImages(rows)
	if q.DirectHits != 1 || q.Rechecks != 2 || q.RecheckHits != 1 || q.SharedStops != 1 {
		t.Fatal("lookup metrics", q)
	}
	if q.Partial != 1 || q.RetryPartial != 1 || q.Saved != 1 || q.Reasons["image_poll_timeout"] != 1 {
		t.Fatal(q)
	}
}

func TestImagePlanTimeoutAndCancellationPrecedence(t *testing.T) {
	plan := testImagePlan(t)
	generation, expire := context.WithCancelCause(plan.result)
	defer expire(nil)
	plan.generate = generation
	_, err := plan.one(0, nil, func(context.Context, int, map[string]bool, imageRetry, *int) (ImageResult, bool, *ImageError) {
		expire(ErrImageBudget)
		return ImageResult{}, false, newImageError(context.DeadlineExceeded)
	})
	if err == nil || err.Code != "request_budget_exceeded" {
		t.Fatal(err)
	}
	result, cancel := context.WithCancelCause(plan.result)
	plan.result, plan.partial = result, true
	cancel(ErrAdminCancelled)
	_, failure := plan.finish(nil, 2, []ImageResult{{URL: "saved"}}, err)
	var imageErr *ImageError
	if !errors.As(failure, &imageErr) || imageErr.Code != "admin_cancelled" {
		t.Fatal(failure)
	}
}

func TestImageLogSeparatesSwitchesRetriesAndTransfers(t *testing.T) {
	_, l := queueFixture(t, 1, 30)
	slot, err := l.Reserve()
	if err != nil {
		t.Fatal(err)
	}
	defer slot.Release()
	call := &CallLog{slot: slot, started: time.Now(), detail: map[string]any{}}
	call.Add("已选择上游账号", map[string]any{"position": 0, "account_email": "a@test"})
	call.Add("请求上游对话", nil)
	call.Add("账号限流或失效，切换其他账号", map[string]any{"position": 0, "switch": 1})
	if call.detail["account_switches"] != 0 {
		t.Fatal("a switch without a replacement must not count")
	}
	call.Add("已选择上游账号", map[string]any{"position": 0, "account_email": "b@test", "account_switch": true})
	call.Add("请求 Codex 图片生成", nil)
	call.Add("图片查询结束", map[string]any{"lookup_source": "原会话复查"})
	call.Add("更换账号重试 1/3", map[string]any{"attempt": 1, "max_retries": 3})
	call.Add("已选择上游账号", map[string]any{"position": 1, "account_email": "a@test"})
	call.Add("请求上游对话", nil)
	call.Add("下载图片重试", map[string]any{"attempt": 1})
	call.Add("保存图片重试", map[string]any{"attempt": 1})
	if live := l.Snapshot().Running[0]; live.Retries != 3 || live.AccountSwitches != 1 || live.GenerationAttempts != 3 {
		t.Fatal("live progress disagrees with the log", live)
	}
	call.Save("调用完成", "success", nil)
	for key, want := range map[string]int{"account_count": 2, "account_switches": 1, "generation_attempts": 3, "generation_retries": 1, "transfer_retries": 2, "retry_count": 3, "rechecks": 1} {
		if call.detail[key] != want {
			t.Errorf("%s: got %v, want %d", key, call.detail[key], want)
		}
	}
	q := SummarizeImages([]repository.ImageMetric{{PollMetrics: call.polling}})
	if q.GenerationRetries != 1 || q.AccountSwitches != 1 || q.GenerationAttempts != 3 {
		t.Fatal("missing aggregate retry details")
	}
}

func TestImagePollTimeoutCountAndRateLimit(t *testing.T) {
	plan := testImagePlan(t)
	_, l := queueFixture(t, 1, 30)
	slot, err := l.Reserve()
	if err != nil {
		t.Fatal(err)
	}
	defer slot.Release()
	call := &CallLog{slot: slot, started: time.Now(), detail: map[string]any{}}
	plan.settings.PollRetries = 0
	_, failure := plan.run(1, call, func(context.Context, int, map[string]bool, imageRetry, *int) (ImageResult, bool, *ImageError) {
		return ImageResult{}, true, newImageError(upstream.ErrImagePollTimeout)
	})
	if failure == nil || call.pollTimeouts != 1 || call.retries != 0 {
		t.Fatal(failure, call.pollTimeouts, call.retries)
	}
	for _, e := range []*upstream.UpstreamHTTPError{{StatusCode: 429}, {StatusCode: 503, RetryAfter: "30"}} {
		if imageRetryable(newImageError(e)) {
			t.Fatal("unexpected retry", e)
		}
	}
}
