package service

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/upstream"
)

func TestBatchFourVerification(t *testing.T) {
	for _, tc := range []struct {
		name                string
		count, calls, saved int
	}{
		{"all empty", 3, 4, 0},
		{"ten empty", 10, 11, 0},
		{"recovered", 4, 8, 4},
		{"later first succeeds", 10, 19, 10},
		{"single", 1, 3, 0},
		{"unshared", 3, 9, 0},
		{"ordinary timeout", 3, 6, 0},
		{"different error", 3, 6, 2},
		{"one anomalous position", 2, 4, 0},
		{"slow verifier", 3, 6, 3},
		{"cancel", 4, 5, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := testImagePlan(t)
				ctx, cancel := context.WithCancelCause(p.generate)
				defer cancel(nil)
				p.generate = ctx
				p.settings.SharedRetries = tc.name != "unshared"
				p.settings.PollRetries = 2
				if tc.name == "slow verifier" {
					p.settings.RetryMinimum = 3
				}
				var calls, first, active atomic.Int32
				var verifying atomic.Bool
				items, failure := p.run(tc.count, nil, func(ctx context.Context, i int, _ map[string]bool, r imageRetry, _ *int) (ImageResult, bool, *ImageError) {
					if active.Add(1) > 4 {
						t.Error("too many concurrent requests")
					}
					defer active.Add(-1)
					calls.Add(1)
					if r.number == 0 {
						first.Add(1)
						if tc.name == "one anomalous position" && i == 1 {
							return ImageResult{}, false, newImageError(upstream.ErrImageInput)
						}
						if tc.name == "later first succeeds" && i == 9 {
							return ImageResult{}, false, nil
						}
					} else {
						if tc.name == "slow verifier" {
							if verifying.CompareAndSwap(false, true) {
								time.Sleep(3 * time.Second)
							}
							return ImageResult{}, false, nil
						}
						if tc.name == "different error" {
							if verifying.CompareAndSwap(false, true) {
								time.Sleep(500 * time.Millisecond)
								return ImageResult{}, false, newImageError(upstream.ErrImageInput)
							}
							return ImageResult{}, false, nil
						}
						time.Sleep(time.Second)
						if tc.name == "ten empty" && first.Load() != 10 {
							t.Error("waiting retries blocked the first attempts")
						}
						if tc.name == "cancel" {
							cancel(ErrAdminCancelled)
						}
						if tc.name == "recovered" || tc.name == "later first succeeds" {
							return ImageResult{}, false, nil
						}
					}
					e := newImageError(upstream.ErrImagePollTimeout)
					if tc.name != "ordinary timeout" {
						e.confirmedFour = "助手终态：未分类错误"
					}
					return ImageResult{}, true, e
				})
				if int(calls.Load()) != tc.calls || len(items) != tc.saved || int(first.Load()) != tc.count ||
					(failure == nil) != (tc.count == tc.saved) {
					t.Fatal(calls.Load(), first.Load(), len(items), failure)
				}
				if tc.name == "cancel" && failure.Code != "admin_cancelled" {
					t.Fatal(failure)
				}
			})
		})
	}
}

func TestInvalidReferenceBeforeBatch(t *testing.T) {
	var valid bytes.Buffer
	if err := png.Encode(&valid, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	// No account service: selecting even the first account would panic.
	s := &AIService{config: &config.Config{Image: config.ImageSettings{APIBudget: 240}}}
	log := &CallLog{started: time.Now(), detail: map[string]any{}, identity: Identity{Routes: []string{"web"}}}
	_, err := s.Images(t.Context(), ImageRequest{Count: 10, Images: [][]byte{valid.Bytes(), []byte("bad")}}, log)
	var e *ImageError
	if !errors.As(err, &e) || e.Code != "invalid_image_reference" || e.Status != 400 || e.Param != "image" ||
		!strings.Contains(e.Error(), "第 2 张") || log.detail["saved_count"] != 0 || log.detail["requested_count"] != 10 ||
		log.detail["error_param"] != "image" || imageRetryable(e) {
		t.Fatal(err, log.detail)
	}
}

func TestPartialImageHints(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := testImagePlan(t)
		p.settings.ErrorMode = "redacted"
		p.partial = true
		log := &CallLog{started: time.Now(), detail: map[string]any{}}
		items, first := p.run(3, log, func(_ context.Context, i int, _ map[string]bool, _ imageRetry, _ *int) (ImageResult, bool, *ImageError) {
			switch i {
			case 0:
				time.Sleep(time.Second)
				return ImageResult{}, false, newImageError(withImageReply(upstream.ErrImageReference, "请重新上传。", "AI 最终回复"))
			case 2:
				return ImageResult{}, false, newImageError(errors.New("private storage information"))
			}
			return ImageResult{URL: "ok"}, false, nil
		})
		saved, failures, err := p.finishAPI(log, 3, items, first)
		if err != nil || len(saved) != 1 || saved[0].Position != 1 || len(failures) != 2 || failures[0].Index != 0 || failures[1].Index != 2 || failures[0].Error.Message != "请重新上传。" || failures[1].Error.Message != "图片生成失败，请稍后重试" || log.detail["http_status"] != 200 || log.detail["public_message"] != nil {
			t.Fatal(saved, failures, err, log.detail)
		}
		for _, event := range log.events {
			if event["message"] == "单图失败" {
				d := event["detail"].(map[string]any)
				if d["position"] == 0 && (d["public_message"] != failures[0].Error.Message || d["message_source"] != "AI 最终回复") {
					t.Fatal(d)
				}
			}
		}
	})
}
