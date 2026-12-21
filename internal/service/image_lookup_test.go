package service

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/basketikun/chatgpt2api/internal/upstream"
)

type lookupStub struct {
	early, polled, late     []string
	pollErr, lateErr        error
	checks, polls, rechecks int
	block, active           bool
}

func (m *lookupStub) Check(ctx context.Context, once bool) ([]string, error) {
	if once {
		m.rechecks++
		if m.block {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return m.late, m.lateErr
	}
	m.checks++
	return m.early, nil
}
func (m *lookupStub) Poll(context.Context) ([]string, error) { m.polls++; return m.polled, m.pollErr }
func (m *lookupStub) ImageProcessing() bool                  { return m.active }
func (m *lookupStub) ImageActive() bool                      { return m.active }
func (m *lookupStub) Stats() (int, string)                   { return m.checks + m.polls + m.rechecks, "test" }

func TestImageLookupEarlyResultAndText(t *testing.T) {
	plan := testImagePlan(t)
	for _, tc := range []struct {
		text  string
		early bool
		want  error
		polls int
	}{
		{"这是生成的图片", true, nil, 0},
		{"正在生成，请稍等", false, nil, 1},
		{"海报上的文字是：违反了我们的内容政策", false, nil, 1},
		{"Your request violates the content policy.", false, upstream.ErrImagePolicy, 0},
		{"套餐目前额度不足，无法创建图像", false, errImageQuotaText, 0},
	} {
		m := &lookupStub{polled: []string{"later"}}
		if tc.early {
			m.early = []string{"ready"}
		}
		ids, err := plan.resolveImage(plan.generate, m, imageReply{text: tc.text}, 0, imageRetry{}, nil)
		if !errors.Is(err, tc.want) || m.checks != 1 || m.polls != tc.polls || m.rechecks != 0 || (tc.early && ids[0] != "ready") || (tc.polls == 1 && ids[0] != "later") {
			t.Fatal(tc, ids, err, m)
		}
	}
}

func TestImageFinalCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		plan := testImagePlan(t)
		plan.settings.PollRecheck = true
		plan.settings.RecheckWait = 5
		plan.settings.RetryMinimum = 60
		for _, tc := range []struct {
			name            string
			budget          int
			late            []string
			failure         error
			block           bool
			checks, seconds int
			want            error
		}{
			{"late", 90, []string{"late"}, nil, false, 1, 5, nil},
			{"no result", 90, nil, nil, false, 1, 5, upstream.ErrImagePollTimeout},
			{"query bound", 90, nil, nil, true, 1, 8, upstream.ErrImagePollTimeout},
			{"keep retry minimum", 67, nil, nil, false, 0, 0, upstream.ErrImagePollTimeout},
			{"not enough time", 7, nil, nil, false, 0, 0, upstream.ErrImagePollTimeout},
			{"last chance", 12, []string{"last"}, nil, false, 1, 5, nil},
			{"refusal", 90, nil, upstream.ErrImagePolicy, false, 1, 5, upstream.ErrImagePolicy},
		} {
			start := time.Now()
			ctx, cancel := context.WithTimeout(t.Context(), time.Duration(tc.budget)*time.Second)
			m := &lookupStub{pollErr: upstream.ErrImagePollTimeout, late: tc.late, lateErr: tc.failure, block: tc.block}
			ids, err := plan.resolveImage(ctx, m, imageReply{}, 0, imageRetry{limit: 3}, nil)
			cancel()
			if !errors.Is(err, tc.want) || m.polls != 1 || m.rechecks != tc.checks || len(ids) != len(tc.late) || time.Since(start) != time.Duration(tc.seconds)*time.Second {
				t.Fatal(tc.name, ids, err, m, time.Since(start))
			}
		}
	})
}

func TestImageRecheckCancellationAndDisabled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := testImagePlan(t)
		p.settings.RecheckWait = 5
		m := &lookupStub{pollErr: upstream.ErrImagePollTimeout}
		ctx, done := context.WithTimeout(t.Context(), time.Minute)
		defer done()
		if _, err := p.resolveImage(ctx, m, imageReply{}, 0, imageRetry{}, nil); err != upstream.ErrImagePollTimeout || m.rechecks != 0 {
			t.Fatal(err, m)
		}
		p.settings.PollRecheck = true
		ctx, cancel := context.WithCancelCause(ctx)
		time.AfterFunc(time.Second, func() { cancel(ErrAdminCancelled) })
		if _, err := p.resolveImage(ctx, m, imageReply{}, 0, imageRetry{}, nil); err != ErrAdminCancelled || m.rechecks != 0 {
			t.Fatal(err, m)
		}
	})
}

func TestImageSharedRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, tc := range []struct {
			count, limit int
			enabled      bool
			want         int
		}{
			{4, 0, true, 8}, {4, 2, true, 6}, {4, 0, false, 12}, {1, 1, true, 3}, {3, 3, true, 6},
		} {
			p := testImagePlan(t)
			p.settings.PollRetries = 2
			p.settings.SharedRetries = tc.enabled
			p.settings.MultiRetries = tc.limit
			calls := make([]int, tc.count)
			_, err := p.run(tc.count, nil, func(_ context.Context, index int, _ map[string]bool, _ imageRetry, _ *int) (ImageResult, bool, *ImageError) {
				calls[index]++
				if index == 0 && calls[index] == 1 {
					time.Sleep(time.Second)
				}
				return ImageResult{}, true, newImageError(upstream.ErrImagePollTimeout)
			})
			total := 0
			for _, n := range calls {
				total += n
				if tc.count > 1 && tc.enabled && (tc.limit == 0 || tc.limit == tc.count) && n != 2 {
					t.Fatal("first retries not reserved", tc, calls)
				}
			}
			if total != tc.want || err.Code != "image_poll_timeout" {
				t.Fatal(tc, calls, err)
			}
		}
	})
}

func TestSharedRetryExhaustionReleasesLookupBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := testImagePlan(t)
		p.settings.SharedRetries = true
		p.settings.MultiRetries = 1
		p.settings.PollRetries = 2
		p.settings.RetryMinimum = 2
		end, _ := p.generate.Deadline()
		// Like AIService.Images, the lookup reads the plan captured by the
		// callback. With no shared retries left it can use the full deadline.
		items, failure := p.run(2, nil, func(ctx context.Context, index int, _ map[string]bool, r imageRetry, _ *int) (ImageResult, bool, *ImageError) {
			if index == 0 {
				return ImageResult{}, false, nil
			}
			until, eligible := p.lookupDeadline(ctx, r, true)
			if r.number == 0 {
				if !eligible || !until.Before(end) {
					t.Error("first lookup did not reserve a shared retry")
				}
				return ImageResult{}, true, newImageError(upstream.ErrImagePollTimeout)
			}
			if eligible || !until.Equal(end) {
				t.Error("lookup reserved time for an unavailable retry")
			}
			return ImageResult{}, false, nil
		})
		if failure != nil || len(items) != 2 {
			t.Fatal(failure, items)
		}
	})
}

func TestImageSharedRetryUnusedReservation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := testImagePlan(t)
		p.settings.SharedRetries = true
		p.settings.PollRetries = 2
		items, err := p.run(2, nil, func(_ context.Context, index int, _ map[string]bool, r imageRetry, _ *int) (ImageResult, bool, *ImageError) {
			if index == 0 || r.number == 2 {
				return ImageResult{URL: "saved"}, false, nil
			}
			return ImageResult{}, true, newImageError(upstream.ErrImagePollTimeout)
		})
		if err != nil || len(items) != 2 || items[1].Position != 1 {
			t.Fatal(items, err)
		}
	})
}

func TestImageInputErrorsStop(t *testing.T) {
	for _, body := range []string{`{"detail":"Invalid conversation body"}`, `{"error":{"code":"invalid_image_size"}}`, `{"detail":[{"loc":["body","messages"],"type":"missing"}]}`} {
		err := newImageError(&upstream.UpstreamHTTPError{StatusCode: 422, Context: "/backend-api/f/conversation", Body: body})
		if err.Code != "invalid_image_request" || imageRetryable(err) {
			t.Fatal(err)
		}
	}
	for _, e := range []error{upstream.ErrImagePolicy, upstream.ErrImageInput, upstream.ErrImageRateLimit, upstream.ErrImageStream} {
		if imageRetryable(newImageError(e)) {
			t.Fatal(e)
		}
	}
}

func TestImageFileLimitStopsAtFirstResponse(t *testing.T) {
	const body = `{"detail":[{"msg":"Value error, Too many files, a maximum of 20 is allowed","input":"private"}]}`
	for _, refs := range []int{21, 20, 0} {
		plan := testImagePlan(t)
		calls := 0
		fields := map[string]any{}
		_, failure := plan.run(1, nil, func(context.Context, int, map[string]bool, imageRetry, *int) (ImageResult, bool, *ImageError) {
			calls++
			raw := &upstream.UpstreamHTTPError{StatusCode: 422, Body: body}
			return ImageResult{}, true, newImageError(classifyImageFileLimit(raw, refs, fields))
		})
		if calls != 1 || failure == nil || imageRetryable(failure) || fields["file_limit"] != 20 || fields["reference_count"] != refs {
			t.Fatal(refs, calls, failure, fields)
		}
		if refs == 21 {
			if failure.Status != 400 || failure.Code != "invalid_image_request" || failure.Param != "image" ||
				plan.outcome.invalid != 1 || plan.outcome.failed != 0 ||
				failure.PublicMessage() != "输入文件数量超过限制，最多允许20个文件，请减少文件数量后重试。" {
				t.Fatal(failure, plan.outcome)
			}
		} else if failure.Status != 502 || plan.outcome.invalid != 0 || plan.outcome.failed != 1 {
			t.Fatal(failure, plan.outcome)
		}
	}
}

func TestImageFileLimitRequiresExplicitHTTPError(t *testing.T) {
	const msg = "Too many files, a maximum of 8 is allowed."
	for _, err := range []error{
		errors.New(msg),
		&upstream.UpstreamHTTPError{StatusCode: 503, Body: msg},
		&upstream.UpstreamHTTPError{StatusCode: 422, Body: `{"input":"` + msg + `","detail":"unexpected"}`},
		&upstream.UpstreamHTTPError{StatusCode: 422, Body: "caption: " + msg},
	} {
		if got := classifyImageFileLimit(err, 30, nil); got != err {
			t.Fatal(got)
		}
	}
	raw := &upstream.UpstreamHTTPError{StatusCode: 422, Body: msg}
	if e := newImageError(classifyImageFileLimit(raw, 9, map[string]any{})); e.Status != 400 {
		t.Fatal(e)
	}
}

func TestRepeatedOpaqueInputFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, tc := range []struct{ status, calls int }{{400, 2}, {422, 2}, {503, 4}} {
			p := testImagePlan(t)
			calls := 0
			_, err := p.run(1, nil, func(context.Context, int, map[string]bool, imageRetry, *int) (ImageResult, bool, *ImageError) {
				calls++
				raw := &upstream.UpstreamHTTPError{Context: "/backend-api/f/conversation", StatusCode: tc.status, Body: "unexpected"}
				e := newImageError(classifyImageFileLimit(raw, 21, map[string]any{}))
				return ImageResult{}, imageRetryable(e), e
			})
			if err == nil || calls != tc.calls {
				t.Fatal(tc, calls, err)
			}
		}
	})
}

func TestStreamRejectionStillChecksForAnImage(t *testing.T) {
	plan := testImagePlan(t)
	for _, tc := range []struct {
		stub  lookupStub
		polls int
	}{
		{lookupStub{}, 0},
		{lookupStub{early: []string{"ready"}}, 0},
		{lookupStub{active: true, polled: []string{"late"}}, 1},
	} {
		for _, signal := range []error{upstream.ErrImagePolicy, upstream.ErrImageMessageTooLong} {
			m := tc.stub
			ids, err := plan.resolveImage(plan.generate, &m, imageReply{streamRejection: signal}, 0, imageRetry{}, nil)
			want := signal
			if len(m.early)+len(m.polled) > 0 {
				want = nil
			}
			if !errors.Is(err, want) || m.checks != 1 || m.polls != tc.polls || m.rechecks != 0 || (err == nil && len(ids) != 1) {
				t.Fatal(ids, err, m)
			}
		}
	}
}

func TestOversizeMessageStopsFirstAttempt(t *testing.T) {
	plan := testImagePlan(t)
	calls := 0
	_, failure := plan.run(1, nil, func(context.Context, int, map[string]bool, imageRetry, *int) (ImageResult, bool, *ImageError) {
		calls++
		return ImageResult{}, true, newImageError(upstream.ErrImageMessageTooLong)
	})
	if calls != 1 || failure == nil || failure.Status != 400 || failure.Code != "invalid_image_request" ||
		plan.outcome.invalid != 1 || plan.outcome.failed != 0 || imageRetryable(failure) ||
		failure.PublicMessage() != "提交的消息过长，请精简提示词或减少参考图片后重试" {
		t.Fatal(calls, failure, plan.outcome)
	}
}

func TestTerminalImageOutcomesPreservePartialAndRetryBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		plan := testImagePlan(t)
		plan.settings.SharedRetries = true
		plan.settings.MultiRetries = 1
		plan.partial = true
		calls := [4]int{}
		items, first := plan.run(4, nil, func(_ context.Context, i int, _ map[string]bool, r imageRetry, _ *int) (ImageResult, bool, *ImageError) {
			calls[i]++
			var failure error
			switch {
			case i == 0:
				failure = upstream.ErrImagePolicy
			case i == 1:
				failure = upstream.ErrImageNotGenerated
			case i == 2 && r.number == 0:
				failure = upstream.ErrImagePollTimeout
			default:
				return ImageResult{URL: "saved"}, false, nil
			}
			e := newImageError(failure)
			return ImageResult{}, imageRetryable(e), e
		})
		if calls != [4]int{1, 1, 2, 1} || first == nil || first.Status != 400 || first.Code != "content_policy_violation" {
			t.Fatal(calls, first)
		}
		got, err := plan.finish(nil, 4, items, first)
		if err != nil || len(got) != 2 || got[0].Position != 2 || got[1].Position != 3 {
			t.Fatal(got, err)
		}
		text := newImageError(upstream.ErrImageNotGenerated)
		if text.Status != 502 || text.Code != "image_not_generated" || text.Type != "server_error" || imageRetryable(text) {
			t.Fatal(text)
		}
	})
}
