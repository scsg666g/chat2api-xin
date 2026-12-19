package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// Minimal synthetic versions of the observed message shapes. No real prompts,
// references, account information or upstream conversation IDs are needed.
const (
	imageTurnUser    = `{"author":{"role":"user"},"content":{"parts":[{"content_type":"image_asset_pointer","asset_pointer":"file-service://input"}]}}`
	imageTurnCall    = `{"author":{"role":"assistant"},"content":{"content_type":"code"},"recipient":"image_gen.text2im","status":"finished_successfully","end_turn":false}`
	imageTurnError   = `{"author":{"role":"assistant"},"channel":"commentary","status":"finished_successfully","end_turn":true,"metadata":{"is_error":true},"content":{"content_type":"text","parts":["生成的图片可能违反了关于第三方内容的防护限制。"]}}`
	imageTurnText    = `{"id":"answer","author":{"role":"assistant"},"channel":"final","recipient":"all","end_turn":true,"status":"finished_successfully","metadata":{"finish_details":{"type":"stop"}},"content":{"content_type":"text","parts":["A description of the picture"]}}`
	imageTurnRunning = `{"author":{"role":"tool","name":"image_gen"},"status":"in_progress"}`
	imageTurnResult  = `{"author":{"role":"tool","name":"image_gen"},"content":{"parts":[{"content_type":"image_asset_pointer","asset_pointer":"sediment://new","metadata":{"generation":true}}]}}`
)

func imageSnapshot(messages ...string) string {
	return `{"messages":[` + strings.Join(messages, ",") + `]}`
}

func TestImageTurnClassification(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       error
		hits       int
		candidate  bool
	}{
		{"rejected output", imageSnapshot(imageTurnUser, imageTurnCall, imageTurnError), ErrImagePolicy, 0, false},
		{"rejected prompt", imageSnapshot(strings.Replace(imageTurnError, "生成的图片可能违反了关于第三方内容的防护限制。", "该提示可能违反了我们的内容政策。", 1)), ErrImagePolicy, 0, false},
		{"prior thoughts not a running tool", imageSnapshot(`{"author":{"role":"assistant"},"status":"in_progress","content":{"content_type":"thoughts"}}`, imageTurnCall, imageTurnError), ErrImagePolicy, 0, false},
		{"no error flag", imageSnapshot(strings.Replace(imageTurnError, `"is_error":true`, `"is_error":false`, 1)), nil, 0, false},
		{"not terminal", imageSnapshot(strings.Replace(imageTurnError, `"end_turn":true`, `"end_turn":false`, 1)), nil, 0, false},
		{"not a policy error", imageSnapshot(strings.Replace(imageTurnError, "违反", "包含", 1)), nil, 0, false},
		{"plain answer", imageSnapshot(imageTurnUser, imageTurnText), nil, 0, true},
		{"tool called", imageSnapshot(imageTurnCall, imageTurnText), nil, 0, false},
		{"async status", `{"async_status":"in_progress","messages":[` + imageTurnText + `]}`, nil, 0, false},
		{"async tool", imageSnapshot(`{"author":{"role":"assistant"},"metadata":{"image_gen_async":true}}`, imageTurnText), nil, 0, false},
		{"estimated duration", imageSnapshot(`{"author":{"role":"assistant"},"metadata":{"image_gen_estimated_duration_ms":45000}}`, imageTurnText), nil, 0, false},
		{"active tool", imageSnapshot(imageTurnRunning, imageTurnError), nil, 0, false},
		{"uncertain pointer", imageSnapshot(strings.Replace(imageTurnResult, `"generation":true`, `"generation":false`, 1), imageTurnText), nil, 0, false},
		{"valid image wins", imageSnapshot(imageTurnError, imageTurnResult, imageTurnResult), nil, 1, false},
		{"tool error after success", imageSnapshot(imageTurnResult, `{"author":{"role":"tool","name":"image_gen"},"error_code":"content_filter"}`), nil, 1, false},
		{"previous turn excluded", imageSnapshot(imageTurnResult, imageTurnError, imageTurnUser, imageTurnText), nil, 0, true},
		{"empty answer", imageSnapshot(strings.Replace(imageTurnText, "A description of the picture", " ", 1)), nil, 0, false},
		{"not stopped", imageSnapshot(strings.Replace(imageTurnText, `"stop"`, `"length"`, 1)), nil, 0, false},
		{"legacy branch", `{"current_node":"cur","mapping":{"cur":{"message":` + imageTurnError + `},"other":{"message":` + imageTurnResult + `}}}`, ErrImagePolicy, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var d map[string]any
			if err := json.Unmarshal([]byte(tc.body), &d); err != nil {
				t.Fatal(err)
			}
			r := inspectImageTurn(d)
			if !errors.Is(r.err, tc.want) || len(r.ids) != tc.hits || (tc.hits > 0 && r.ids[0] != "new") || (r.textKey != [32]byte{}) != tc.candidate {
				t.Fatalf("got %+v", r)
			}
		})
	}
}

func TestImageCommentarySSEIsImageOnly(t *testing.T) {
	for _, ev := range []string{`{"message":` + imageTurnError + `}`, `{"v":{"message":` + imageTurnError + `}}`} {
		stream := "data: {\"conversation_id\":\"test\"}\n\ndata: " + ev + "\n\ndata: [DONE]\n"
		for _, image := range []bool{false, true} {
			id, _, err := readConversationSSEWithMessage(strings.NewReader(stream), func(string) error { t.Fatal("commentary leaked"); return nil }, false, image)
			if id != "test" || (image && !errors.Is(err, ErrImagePolicy)) || (!image && err != nil) {
				t.Fatal(id, err)
			}
		}
	}
}

func TestTextConfirmationSameAttempt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, early := range []bool{true, false} {
			m := &probeTransport{statuses: []int{200, 200}, body: imageSnapshot(imageTurnUser, imageTurnText)}
			p := (&OpenAIBackendAPI{baseURL: "https://test.invalid", proxy: m, options: OpenAIBackendOptions{ImagePollInitialWait: 5, ImagePollIntervalSeconds: 3, ImagePollTimeoutSeconds: 20}}).ImageProbe("test")
			elapsed := 6 * time.Second
			if early {
				if ids, err := p.Check(t.Context(), false); err != nil || len(ids) > 0 {
					t.Fatal(ids, err)
				}
				elapsed = time.Second
			}
			start := time.Now()
			_, err := p.Poll(t.Context())
			if !errors.Is(err, ErrImageNotGenerated) || p.checks != 2 || time.Since(start) != elapsed || m.paths[0] != m.paths[1] {
				t.Fatal(err, p.checks, time.Since(start))
			}
		}
	})
}

func TestTextCandidateDoesNotDiscardDelayedImage(t *testing.T) {
	for _, second := range []string{imageTurnRunning, imageTurnCall, strings.Replace(imageTurnText, "description", "different description", 1)} {
		m := &probeTransport{statuses: []int{200, 200, 200, 200}}
		p := (&OpenAIBackendAPI{baseURL: "https://test.invalid", proxy: m}).ImageProbe("test")
		for _, msg := range []string{imageTurnText, second, imageTurnText, imageTurnResult} {
			m.body = imageSnapshot(imageTurnUser, msg)
			ids, err := p.Check(t.Context(), false)
			if err != nil || (len(ids) == 1) != (msg == imageTurnResult) {
				t.Fatal(ids, err)
			}
		}
	}
}

func TestDeferredImageRequiresTerminalHelper(t *testing.T) {
	const helper = `{"author":{"role":"tool","name":"search"},"status":"finished_successfully"}`
	answer := strings.Replace(imageTurnText, "A description of the picture", "暂时不生成图片。", 1)
	for _, body := range []string{
		imageSnapshot(helper, imageTurnText),
		imageSnapshot(helper, strings.Replace(answer, "暂时", "海报文案：暂时", 1)),
		imageSnapshot(helper, strings.Replace(answer, "暂时", "如果暂时", 1)),
		imageSnapshot(helper, strings.Replace(answer, "图片。", "图片以外的内容。", 1)),
		imageSnapshot(helper, strings.Replace(answer, "图片。", "图片，稍后自动生成。", 1)),
		imageSnapshot(helper, strings.Replace(answer, "暂时不生成图片。", "```\\n暂时不生成图片。\\n```", 1)),
		imageSnapshot(helper, strings.Replace(answer, "true", "false", 1)),
		imageSnapshot(helper, strings.Replace(answer, "stop", "length", 1)),
		imageSnapshot(answer, helper),
		imageSnapshot(strings.Replace(helper, "finished_successfully", "running", 1), answer),
		imageSnapshot(strings.Replace(helper, "search", "image_gen", 1), answer),
		imageSnapshot(imageTurnCall, helper, answer),
		imageSnapshot(imageTurnRunning, helper, answer),
		imageSnapshot(`{"author":{"role":"assistant"},"metadata":{"image_gen_estimated_duration_ms":20000}}`, helper, answer),
		imageSnapshot(strings.Replace(imageTurnResult, "true", "false", 1), helper, answer),
		`{"async_status":4,` + imageSnapshot(helper, answer)[1:],
	} {
		var d map[string]any
		if err := json.Unmarshal([]byte(body), &d); err != nil {
			t.Fatal(err)
		}
		if out := inspectImageTurn(d); out.textKey != ([32]byte{}) {
			t.Errorf("unexpected early text verdict: %s", body)
		}
	}
}

func TestDeferredImageKeepsLateResults(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const helper = `{"author":{"role":"tool","name":"search"},"status":"finished_successfully"}`
		answer := strings.Replace(imageTurnText, "A description of the picture", "我暂时不会生成图片。", 1)
		candidate := imageSnapshot(helper, answer)
		for _, reads := range [][]string{
			{imageSnapshot(imageTurnCall, helper, answer), candidate, candidate},
			{imageSnapshot(imageTurnRunning), candidate, candidate},
			{candidate, strings.Replace(candidate, `"answer"`, `"replacement"`, 1), candidate},
		} {
			m := &probeTransport{statuses: []int{200, 200, 200, 200}}
			p := (&OpenAIBackendAPI{baseURL: "https://test.invalid", proxy: m}).ImageProbe("test")
			for _, body := range append(reads, imageSnapshot(imageTurnResult)) {
				m.body = body
				ids, err := p.Check(t.Context(), false)
				if err != nil || (len(ids) == 1) != (body == imageSnapshot(imageTurnResult)) {
					t.Fatal(ids, err, body)
				}
				time.Sleep(3 * time.Second)
			}
		}
	})
}

func TestCancelTextConfirmation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &probeTransport{statuses: []int{200}, body: imageSnapshot(imageTurnText)}
		p := (&OpenAIBackendAPI{baseURL: "https://test.invalid", proxy: m, options: OpenAIBackendOptions{ImagePollInitialWait: 5}}).ImageProbe("test")
		if _, err := p.Check(t.Context(), false); err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer stop()
		if _, err := p.Poll(ctx); !errors.Is(err, context.DeadlineExceeded) || len(m.paths) != 1 {
			t.Fatal(err, m.paths)
		}
	})
}

func TestImageProcessingRequiresLiveSignal(t *testing.T) {
	for _, tc := range []struct {
		body string
		want bool
	}{
		{imageSnapshot(imageTurnUser, imageTurnRunning), true},
		{imageSnapshot(strings.Replace(imageTurnRunning, "in_progress", "processing", 1)), true},
		{imageSnapshot(strings.Replace(imageTurnRunning, "in_progress", "queued", 1)), true},
		{`{"async_status":"in_progress"}`, true},
		{`{"async_status":"unknown"}`, false},
		{imageSnapshot(imageTurnRunning, imageTurnUser, imageTurnText), false},
		{imageSnapshot(imageTurnCall), false},
		{imageSnapshot(strings.Replace(imageTurnResult, `"generation":true`, `"generation":false`, 1)), false},
		{imageSnapshot(`{"author":{"role":"tool","name":"other"},"status":"running"}`), false},
	} {
		m := &probeTransport{statuses: []int{200, 503, 200}, body: tc.body}
		probe := (&OpenAIBackendAPI{baseURL: "https://test.invalid", proxy: m}).ImageProbe("task")
		if _, err := probe.Check(t.Context(), true); err != nil || probe.ImageProcessing() != tc.want {
			t.Fatal(tc, err)
		}
		if _, err := probe.Check(t.Context(), true); !TransientImageQuery(err) || probe.ImageProcessing() != tc.want {
			t.Fatal("transient GET lost snapshot", tc, err)
		}
		m.body = imageSnapshot(imageTurnResult)
		if ids, err := probe.Check(t.Context(), true); err != nil || len(ids) != 1 || probe.ImageProcessing() {
			t.Fatal("completed turn", ids, err)
		}
	}
}
