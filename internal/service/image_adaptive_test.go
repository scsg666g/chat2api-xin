package service

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/upstream"
)

// The normal polling window has already elapsed. Every extra read must be a
// single GET on the same probe, with neither fallback nor inner retries.
type lateProbe struct {
	lookupStub
	activeAt    int
	successAt   int
	transientAt int
	inactiveAt  int
}

func (m *lateProbe) Check(ctx context.Context, once bool) ([]string, error) {
	if !once {
		panic("unexpected nested retry")
	}
	m.rechecks++
	if m.rechecks == m.activeAt {
		m.active = true
	}
	if m.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if m.rechecks == m.successAt {
		return []string{"late"}, nil
	}
	if m.rechecks == m.transientAt {
		return nil, io.ErrUnexpectedEOF
	}
	if m.rechecks == m.inactiveAt {
		m.active = false
	}
	return nil, m.lateErr
}
func adaptivePlan(t *testing.T) imagePlan {
	p := testImagePlan(t)
	p.settings.AdaptivePoll = true
	p.settings.ActivePollExtend = 15
	p.settings.PollIntervalSeconds = 3
	p.settings.PollRecheck = true
	p.settings.RecheckWait = 1
	p.settings.RetryMinimum = 60
	return p
}

func TestAdaptivePollCases(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rate := &upstream.UpstreamHTTPError{StatusCode: 429, Context: "/backend-api/conversations/task"}
		backoff := &upstream.UpstreamHTTPError{StatusCode: 503, RetryAfter: "30"}
		for _, tc := range []struct {
			name    string
			setup   func(*imagePlan, *lateProbe, *imageRetry)
			want    error
			reads   int
			elapsed time.Duration
		}{
			{"early hit", func(_ *imagePlan, m *lateProbe, _ *imageRetry) { m.successAt = 3 }, nil, 3, 9 * time.Second},
			{"transient GET", func(_ *imagePlan, m *lateProbe, _ *imageRetry) { m.transientAt = 1; m.successAt = 2 }, nil, 2, 6 * time.Second},
			{"no stacked final check", nil, upstream.ErrImagePollTimeout, 5, 14 * time.Second},
			{"blocked GET bound", func(_ *imagePlan, m *lateProbe, _ *imageRetry) { m.block = true }, upstream.ErrImagePollTimeout, 3, 15 * time.Second},
			{"explicit refusal", func(_ *imagePlan, m *lateProbe, _ *imageRetry) { m.lateErr = upstream.ErrImagePolicy }, upstream.ErrImagePolicy, 1, 3 * time.Second},
			{"text only", func(_ *imagePlan, m *lateProbe, _ *imageRetry) { m.lateErr = upstream.ErrImageNotGenerated }, upstream.ErrImageNotGenerated, 1, 3 * time.Second},
			{"lost activity", func(_ *imagePlan, m *lateProbe, _ *imageRetry) { m.inactiveAt = 1 }, upstream.ErrImagePollTimeout, 1, 3 * time.Second},
			{"retry after", func(_ *imagePlan, m *lateProbe, _ *imageRetry) { m.lateErr = backoff }, backoff, 1, 3 * time.Second},
			{"disabled", func(p *imagePlan, _ *lateProbe, _ *imageRetry) { p.settings.AdaptivePoll = false }, upstream.ErrImagePollTimeout, 1, time.Second},
			{"zero", func(p *imagePlan, _ *lateProbe, _ *imageRetry) { p.settings.ActivePollExtend = 0 }, upstream.ErrImagePollTimeout, 1, time.Second},
			{"not active", func(_ *imagePlan, m *lateProbe, _ *imageRetry) { m.active = false }, upstream.ErrImagePollTimeout, 1, time.Second},
			{"live on recheck", func(_ *imagePlan, m *lateProbe, _ *imageRetry) { m.active = false; m.activeAt = 1; m.successAt = 2 }, nil, 2, 4 * time.Second},
			{"recheck shares original deadline", func(_ *imagePlan, m *lateProbe, _ *imageRetry) { m.active = false; m.activeAt = 1 }, upstream.ErrImagePollTimeout, 6, 14 * time.Second},
			{"disabled on recheck", func(p *imagePlan, m *lateProbe, _ *imageRetry) {
				p.settings.AdaptivePoll = false
				m.active = false
				m.activeAt = 1
			}, upstream.ErrImagePollTimeout, 1, time.Second},
			{"second round defaults", func(_ *imagePlan, _ *lateProbe, r *imageRetry) { r.number = 1 }, upstream.ErrImagePollTimeout, 1, time.Second},
			{"second round enabled", func(p *imagePlan, m *lateProbe, r *imageRetry) {
				r.number = 1
				p.settings.RetryPollExtend = 8
				m.successAt = 2
			}, nil, 2, 6 * time.Second},
			{"temporary poll error", func(_ *imagePlan, m *lateProbe, _ *imageRetry) { m.pollErr = io.EOF; m.successAt = 1 }, nil, 1, time.Second},
			{"rate limited", func(_ *imagePlan, m *lateProbe, _ *imageRetry) { m.pollErr = rate }, rate, 0, 0},
			{"terminal before timeout", func(_ *imagePlan, m *lateProbe, _ *imageRetry) { m.pollErr = upstream.ErrImagePolicy }, upstream.ErrImagePolicy, 0, 0},
		} {
			p := adaptivePlan(t)
			m := &lateProbe{lookupStub: lookupStub{pollErr: upstream.ErrImagePollTimeout, active: true}}
			r := imageRetry{limit: 3}
			if tc.setup != nil {
				tc.setup(&p, m, &r)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Second)
			now := time.Now()
			ids, err := p.resolveImage(ctx, m, imageReply{}, 0, r, nil)
			cancel()
			if !errors.Is(err, tc.want) || (len(ids) == 1) != (tc.want == nil) || m.polls != 1 || m.rechecks != tc.reads || time.Since(now) != tc.elapsed {
				t.Fatal(tc.name, err, ids, m.rechecks, time.Since(now))
			}
		}
	})
}

func TestAdaptivePollBudgetAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, tc := range []struct {
			seconds     int
			sharedEmpty bool
			cancelAt    time.Duration
			want        error
			reads       int
		}{
			{61, false, 0, upstream.ErrImagePollTimeout, 0},
			{65, false, 0, upstream.ErrImagePollTimeout, 2},
			{65, true, 0, nil, 3},
			{48, false, 0, nil, 3},
			{90, false, time.Second, ErrAdminCancelled, 0},
			{90, false, 4 * time.Second, ErrAdminCancelled, 1},
		} {
			p := adaptivePlan(t)
			if tc.sharedEmpty {
				p.shared = &imageRetryPool{}
			}
			ctx, stop := context.WithTimeout(t.Context(), time.Duration(tc.seconds)*time.Second)
			ctx, cancel := context.WithCancelCause(ctx)
			if tc.cancelAt > 0 {
				time.AfterFunc(tc.cancelAt, func() { cancel(ErrAdminCancelled) })
			}
			m := &lateProbe{lookupStub: lookupStub{pollErr: upstream.ErrImagePollTimeout, active: true, block: tc.cancelAt > 0}, successAt: 3}
			start := time.Now()
			_, err := p.resolveImage(ctx, m, imageReply{}, 0, imageRetry{limit: 3}, nil)
			cancel(nil)
			stop()
			if !errors.Is(err, tc.want) || m.rechecks != tc.reads || (tc.cancelAt > 0 && time.Since(start) != tc.cancelAt) {
				t.Fatal(tc, err, m.rechecks, time.Since(start))
			}
			if tc.seconds == 65 && !tc.sharedEmpty && time.Since(start) > 4500*time.Millisecond {
				t.Fatal("consumed retry budget")
			}
		}
	})
}

func TestAdaptivePollMetrics(t *testing.T) {
	cfg, l := queueFixture(t, 1, 60)
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "polling.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	slot, _ := l.ReserveRequest(RequestInfo{Source: "创作台", Kind: "image_generation"})
	defer slot.Release()
	call := NewLogService(repo).NewCallLog(slot.Context(), Identity{}, "test", "test", "test", "", time.Now())
	p, stop := (&AIService{config: cfg}).imagePlan(slot.Context(), call, 2)
	defer stop()
	p.settings.PollIntervalSeconds = 0.25
	m := &lateProbe{lookupStub: lookupStub{pollErr: upstream.ErrImagePollTimeout, active: true}, successAt: 1}
	call.Add("请求上游对话", map[string]any{"position": 0})
	if _, err := p.resolveImage(p.generate, m, imageReply{}, 0, imageRetry{limit: 3}, call); err != nil {
		t.Fatal(err)
	}
	call.Add("图片已保存", map[string]any{"position": 0})
	for n := 1; n <= 2; n++ {
		call.Add("更换账号重试", map[string]any{"position": 1, "attempt": n, "error_code": "image_poll_timeout"})
	}
	call.Add("图片已保存", map[string]any{"position": 1})
	call.Save("调用完成", "success", nil)
	rows, err := repo.ImageMetrics(t.Context(), 0)
	if err != nil || len(rows) != 1 {
		t.Fatal(err, rows)
	}
	q := SummarizeImages(rows)
	if q.Extensions != 1 || q.ActiveTimeouts != 1 || q.ExtensionHits != 1 || q.ExtensionMS < 250 || q.AvoidedRetries != 1 || q.Rechecks != 0 || q.PollTimeouts != 0 || q.PollRetryImages != 1 || q.PollRetrySaved != 1 || q.GenerationAttempts != 1 || q.StoredImages != 2 {
		t.Fatal(q)
	}
}

func TestAdaptivePollGenerationCount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, tc := range []struct {
			late     int
			refused  bool
			attempts int
			code     string
		}{
			{3, false, 1, ""}, {0, false, 2, ""}, {0, true, 1, "content_policy_violation"},
		} {
			p := adaptivePlan(t)
			ctx, stop := context.WithTimeout(t.Context(), 120*time.Second)
			p.generate, p.result = ctx, ctx
			submissions := 0
			items, failure := p.run(1, nil, func(ctx context.Context, index int, _ map[string]bool, r imageRetry, _ *int) (ImageResult, bool, *ImageError) {
				submissions++
				m := &lateProbe{lookupStub: lookupStub{active: true, pollErr: upstream.ErrImagePollTimeout}, successAt: tc.late}
				if tc.refused {
					m.lateErr = upstream.ErrImagePolicy
				}
				if r.number > 0 {
					m.polled = []string{"replacement"}
					m.pollErr = nil
				}
				ids, err := p.resolveImage(ctx, m, imageReply{}, index, r, nil)
				if err != nil {
					e := newImageError(err)
					return ImageResult{}, imageRetryable(e), e
				}
				return ImageResult{URL: ids[0]}, false, nil
			})
			stop()
			if submissions != tc.attempts || (tc.code == "" && (failure != nil || len(items) != 1)) || (tc.code != "" && (failure == nil || failure.Code != tc.code)) {
				t.Fatal(tc, submissions, items, failure)
			}
		}
	})
}
