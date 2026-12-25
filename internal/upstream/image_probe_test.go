package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	http "github.com/bogdanfinn/fhttp"
	tlsclient "github.com/bogdanfinn/tls-client"
)

func TestPictureStreamSignals(t *testing.T) {
	for _, tc := range []struct {
		event string
		want  error
	}{
		{`{"error":{"code":"content_policy_violation"}}`, ErrImagePolicy},
		{`{"error":{"type":"image_generation_user_error","code":"moderation_blocked","moderation_details":{"moderation_stage":"output","categories":["sexual"]}}}`, ErrImagePolicy},
		{`{"error":{"type":"image_generation_user_error","message":"Please modify the input."}}`, ErrImageInput},
		{`{"error":{"type":"image_generation_user_error","code":"rate_limit_exceeded"}}`, ErrImageRateLimit},
		{`{"error_code":"invalid_image"}`, ErrImageReference},
		{`{"type":"error","code":"rate_limit_exceeded"}`, ErrImageRateLimit},
		{`{"type":"error","error":{"message":"not for logs"}}`, ErrImageStream},
		{`{"error":"你提交的消息过长，请编辑后重新发送。"}`, ErrImageMessageTooLong},
		{`{"error":{"message":"你提交的消息过长，请编辑后重新发送。"}}`, ErrImageMessageTooLong},
		{`{"type":"error","message":"The message you submitted is too long. Please edit it and resubmit."}`, ErrImageMessageTooLong},
		{`{"error":{"message":"消息过长"},"error_code":"rate_limit_exceeded"}`, ErrImageRateLimit},
		{`{"message":` + strings.Replace(imageTurnText, "A description of the picture", "你提交的消息过长，请编辑后重新发送。", 1) + `}`, nil},
		{`{"type":"error","message":"海报上的提示词过长，请更换字体。"}`, ErrImageStream},
		{`{"type":"progress","error":null}`, nil},
	} {
		stream := "data: {\"conversation_id\":\"task\"}\n\ndata: " + tc.event + "\n\ndata: [DONE]\n"
		id, _, err := readConversationSSEWithMessage(strings.NewReader(stream), nil, false, true)
		if id != "task" || !errors.Is(err, tc.want) {
			t.Fatal(tc, id, err)
		}
		var event map[string]any
		if err := json.Unmarshal([]byte(tc.event), &event); err != nil {
			t.Fatal(err)
		}
		_, _, textErr := readConversationSSEWithMessage(strings.NewReader(stream), nil, false, false)
		inline := event["error"] != nil || event["error_code"] != nil
		if (textErr != nil) != inline || (inline && !strings.Contains(textErr.Error(), "ChatGPT SSE upstream error")) {
			t.Fatal(tc.event, textErr)
		}
	}
	if !InterruptedImageStream(io.ErrUnexpectedEOF) || InterruptedImageStream(ErrImagePolicy) || InterruptedImageStream(&UpstreamHTTPError{StatusCode: 503}) {
		t.Fatal("stream interruption classification")
	}
}

type probeTransport struct {
	tlsclient.HttpClient
	paths    []string
	statuses []int
	body     string
}

func (m *probeTransport) UpstreamClearance(context.Context, string) (string, map[string]string) {
	return "", nil
}
func (m *probeTransport) TLSClient(string, bool, ...int) (tlsclient.HttpClient, error) { return m, nil }
func (m *probeTransport) Do(req *http.Request) (*http.Response, error) {
	m.paths = append(m.paths, req.URL.Path)
	if len(m.statuses) == 0 {
		return nil, errors.New("unexpected extra request")
	}
	status := m.statuses[0]
	m.statuses = m.statuses[1:]
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(m.body))}, nil
}
func TestProbeOneFinalGET(t *testing.T) {
	m := &probeTransport{statuses: []int{404, 200, 503}, body: `{"messages":[{"author":{"role":"user"},"content":{"parts":[{"content_type":"image_asset_pointer","asset_pointer":"file-service://input"}]}}]}`}
	p := (&OpenAIBackendAPI{baseURL: "https://test.invalid", proxy: m}).ImageProbe("task")
	if ids, err := p.Check(t.Context(), false); err != nil || len(ids) > 0 {
		t.Fatal(ids, err)
	}
	if _, err := p.Check(t.Context(), true); err == nil || len(m.paths) != 3 || m.paths[1] != m.paths[2] || m.paths[2] != "/backend-api/conversation/task" {
		t.Fatal(m.paths, err)
	}
}
func TestProbeRetriesRetrievalRateLimit(t *testing.T) {
	m := &probeTransport{statuses: []int{429, 200}, body: `{"messages":[]}`}
	p := (&OpenAIBackendAPI{baseURL: "https://test.invalid", proxy: m}).ImageProbe("task")
	if _, err := p.Check(t.Context(), false); err != nil || len(m.paths) != 2 || m.paths[0] != m.paths[1] {
		t.Fatal(err, m.paths)
	}
}

func TestProbeRefreshesTokenAndResumesSameConversationOnce(t *testing.T) {
	m := &probeTransport{statuses: []int{401, 200}, body: `{"messages":[]}`}
	api := (&OpenAIBackendAPI{baseURL: "https://test.invalid", proxy: m}).ImageProbe("existing-turn")
	refreshes := 0
	api.SetTokenRefresh(func(context.Context) (string, error) {
		refreshes++
		return "refreshed-token", nil
	})
	if ids, err := api.Check(t.Context(), true); err != nil || len(ids) != 0 {
		t.Fatal(ids, err)
	}
	if refreshes != 1 || len(m.paths) != 2 || m.paths[0] != m.paths[1] || !strings.Contains(m.paths[0], "existing-turn") {
		t.Fatalf("refresh=%d paths=%v", refreshes, m.paths)
	}
	d := map[string]any{}
	api.AddDiagnostics(d)
	if d["poll_auth_refresh_attempted"] != true || d["poll_auth_refresh_succeeded"] != true {
		t.Fatal(d)
	}
}

func TestProbeDoesNotRetryGenerationWhenPollingAuthRefreshFails(t *testing.T) {
	m := &probeTransport{statuses: []int{401}, body: `{"messages":[]}`}
	api := (&OpenAIBackendAPI{baseURL: "https://test.invalid", proxy: m}).ImageProbe("existing-turn")
	refreshes := 0
	api.SetTokenRefresh(func(context.Context) (string, error) {
		refreshes++
		return "", errors.New("refresh unavailable")
	})
	if _, err := api.Check(t.Context(), true); err == nil || refreshes != 1 || len(m.paths) != 1 {
		t.Fatalf("err=%v refresh=%d paths=%v", err, refreshes, m.paths)
	}
}

func TestImageProbeStates(t *testing.T) {
	for _, tc := range []struct {
		msg  string
		want error
		hits int
	}{
		{`{"author":{"role":"tool","name":"image_gen"},"status":"in_progress"}`, nil, 0},
		{`{"author":{"role":"tool","name":"image_gen"},"status":"failed"}`, ErrImageStream, 0},
		{`{"author":{"role":"tool","name":"other"},"status":"failed"}`, nil, 0},
		{`{"author":{"role":"tool","name":"image_gen"},"metadata":{"error_code":"content_policy_violation"}}`, ErrImagePolicy, 0},
		{`{"author":{"role":"tool","name":"image_gen"},"content":{"parts":[{"content_type":"image_asset_pointer","asset_pointer":"sediment://input"}]}}`, nil, 0},
		{`{"author":{"role":"tool","name":"image_gen"},"content":{"parts":[{"content_type":"image_asset_pointer","asset_pointer":"sediment://result","metadata":{"generation":true}}]}}`, nil, 1},
	} {
		m := &probeTransport{statuses: []int{200}, body: `{"messages":[` + tc.msg + `]}`}
		p := (&OpenAIBackendAPI{baseURL: "https://test.invalid", proxy: m}).ImageProbe("task")
		ids, err := p.Check(t.Context(), false)
		n, state := p.Stats()
		if !errors.Is(err, tc.want) || len(ids) != tc.hits || n != 1 || state == "" {
			t.Fatal(tc, ids, err, state)
		}
	}
}
