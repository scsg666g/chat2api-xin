package service

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/upstream"
	http "github.com/bogdanfinn/fhttp"
	tlsclient "github.com/bogdanfinn/tls-client"
)

// Replay conversation snapshots through the real poller, with no outbound requests.
type editReplay struct {
	tlsclient.HttpClient
	started  time.Time
	reads    int
	snapshot func(time.Duration) string
}

func (m *editReplay) UpstreamClearance(context.Context, string) (string, map[string]string) {
	return "", nil
}
func (m *editReplay) TLSClient(string, bool, ...int) (tlsclient.HttpClient, error) { return m, nil }
func (m *editReplay) Do(req *http.Request) (*http.Response, error) {
	if req.Method != "GET" || req.URL.Path != "/backend-api/conversations/edit" {
		panic("unexpected generation or fallback")
	}
	m.reads++
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(m.snapshot(time.Since(m.started))))}, nil
}

func TestImageTimeoutDiagnosticEvent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, reference := range []bool{false, true} {
			p := adaptivePlan(t)
			p.settings.PollInitialWaitSeconds = 5
			p.settings.PollIntervalSeconds = 5
			p.settings.PollTimeoutSeconds = 15
			p.settings.RecheckWait = 5
			ctx, stop := context.WithTimeout(t.Context(), 100*time.Second)
			m := &editReplay{started: time.Now(), snapshot: func(t time.Duration) string {
				if t < time.Second {
					return `{"async_status":{"state":"private-one"}}`
				}
				return `{"async_status":{"state":"private-two"},"messages":[{"author":{"role":"assistant"}}]}`
			}}
			api := upstream.NewOpenAIBackendWithSettings("", "", m, &config.Config{}, p.settings)
			log := &CallLog{started: m.started, detail: map[string]any{}}
			_, err := p.resolveImage(ctx, api.ImageProbe("edit"), imageReply{text: "description", reference: reference}, 0, imageRetry{limit: 3}, log)
			stop()
			if !errors.Is(err, upstream.ErrImagePollTimeout) {
				t.Fatal(err)
			}
			last := log.events[len(log.events)-1]
			d := last["detail"].(map[string]any)
			if last["message"] != "图片查询结束" || d["error_code"] != "image_poll_timeout" || d["async_changes"] != 1 || d["async_type"] != "object" || d["last_message_role"] != "assistant" || d["async_value"] != "state=未识别（已隐藏）" || d["timeout_processing"] != false {
				t.Fatal(d)
			}
			if (d["edit_confirmation"] != nil) != reference {
				t.Fatal("changed recheck policy", d)
			}
		}
	})
}

func TestEditRecovery(t *testing.T) {
	const (
		textOnly  = `{"messages":[{"author":{"role":"assistant"},"id":"a","channel":"final","end_turn":true,"status":"finished_successfully","metadata":{"finish_details":{"type":"stop"}},"content":{"content_type":"text","parts":["description"]}}]}`
		uncertain = `{"async_status":"unknown","messages":[]}`
		running   = `{"async_status":"processing"}`
		ready     = `{"messages":[{"author":{"role":"tool","name":"image_gen"},"content":{"parts":[{"content_type":"image_asset_pointer","asset_pointer":"sediment://output","metadata":{"generation":true}}]}}]}`
		denied    = `{"error":{"code":"content_policy_violation"}}`
	)
	for _, tc := range []struct {
		name, initial, next string
		switchAt, doneAt    int
		want                error
	}{
		{"immediate", ready, "", 0, 0, nil},
		{"text_then_result", textOnly, ready, 3, 4, nil},
		{"text_then_running", textOnly, running, 3, 7, nil},
		{"text_only", textOnly, "", 0, 4, upstream.ErrImageNotGenerated},
		{"text_then_refusal", textOnly, denied, 2, 4, upstream.ErrImagePolicy},
		{"uncertain_then_result", uncertain, ready, 31, 32, nil},
		{"uncertain_only", uncertain, "", 0, 32, upstream.ErrImagePollTimeout},
		{"uncertain_then_idle", uncertain, `{}`, 29, 30, upstream.ErrImagePollTimeout},
		{"idle", `{}`, "", 0, 30, upstream.ErrImagePollTimeout},
		{"refusal", denied, "", 0, 0, upstream.ErrImagePolicy},
		{"rate_limit", `{"error":{"code":"rate_limit_exceeded"}}`, "", 0, 0, upstream.ErrImageRateLimit},
		{"cancel", textOnly, "", 0, 2, ErrAdminCancelled},
		{"disabled", textOnly, "", 0, 1, upstream.ErrImageNotGenerated},
		{"short_budget", textOnly, "", 0, 1, upstream.ErrImageNotGenerated},
		{"no_reference", textOnly, "", 0, 1, upstream.ErrImageNotGenerated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := adaptivePlan(t)
				p.settings.PollInitialWaitSeconds = 5
				p.settings.PollTimeoutSeconds = 20
				p.settings.RecheckWait = 5
				p.settings.AdaptivePoll = tc.name != "disabled"
				budget := 100 * time.Second
				if tc.name == "short_budget" {
					budget = 3 * time.Second
				}
				ctx, stop := context.WithTimeout(t.Context(), budget)
				defer stop()
				ctx, cancel := context.WithCancelCause(ctx)
				defer cancel(nil)
				if tc.name == "cancel" {
					time.AfterFunc(2*time.Second, func() { cancel(ErrAdminCancelled) })
				}
				m := &editReplay{started: time.Now(), snapshot: func(elapsed time.Duration) string {
					if tc.next == running && elapsed >= 6*time.Second {
						return ready
					}
					if tc.next != "" && elapsed >= time.Duration(tc.switchAt)*time.Second {
						return tc.next
					}
					return tc.initial
				}}
				api := upstream.NewOpenAIBackendWithSettings("", "", m, &config.Config{}, p.settings)
				ids, err := p.resolveImage(ctx, api.ImageProbe("edit"), imageReply{text: "description", reference: tc.name != "no_reference"}, 0, imageRetry{limit: 3}, nil)
				elapsed := time.Since(m.started)
				t.Logf("GET=%d elapsed=%v ids=%v err=%v", m.reads, elapsed, ids, err)
				if !errors.Is(err, tc.want) || elapsed != time.Duration(tc.doneAt)*time.Second || (err == nil && (len(ids) != 1 || ids[0] != "output")) || (err != nil && len(ids) != 0) {
					t.Errorf("want %v at %ds", tc.want, tc.doneAt)
				}
			})
		})
	}
}
