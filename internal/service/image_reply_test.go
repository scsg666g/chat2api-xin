package service

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/upstream"
)

func TestImageReplyPerAttempt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := adaptivePlan(t)
		p.settings.PollInitialWaitSeconds = 1
		p.settings.PollIntervalSeconds = 1
		p.settings.PollTimeoutSeconds = 15
		log := &CallLog{started: time.Now(), detail: map[string]any{}}
		for n, answer := range []string{"原文\n第一轮", "第二轮🌼"} {
			part, _ := json.Marshal(answer)
			m := &editReplay{started: time.Now(), snapshot: func(time.Duration) string {
				return `{"messages":[{"author":{"role":"assistant"},"channel":"final","end_turn":true,"status":"finished_successfully","metadata":{"finish_details":{"type":"stop"}},"content":{"content_type":"text","parts":["其他轮"]}},{"author":{"role":"user"}},{"author":{"role":"assistant"},"channel":"final","end_turn":true,"status":"finished_successfully","metadata":{"finish_details":{"type":"stop"}},"content":{"content_type":"text","parts":[` + string(part) + `]}}]}`
			}}
			api := upstream.NewOpenAIBackendWithSettings("", "", m, &config.Config{}, p.settings)
			stream := answer
			if n == 1 {
				stream = "不同的流式文字"
			}
			_, err := p.resolveImage(t.Context(), api.ImageProbe("edit"), imageReply{stream: upstream.ImageReplyText{Text: stream}}, n, imageRetry{number: n}, log)
			if !errors.Is(err, upstream.ErrImageNotGenerated) || m.reads != 2 {
				t.Fatal(err, m.reads)
			}
			d := log.events[len(log.events)-1]["detail"].(map[string]any)
			rows := d["upstream_replies"].([]map[string]any)
			if d["generation_round"] != n+1 || d["position"] != n || len(rows) != n+1 || rows[0]["text"] != answer || rows[n]["text"] != stream || rows[0]["finish"] != "stop" {
				t.Fatal(d)
			}
			if strings.Contains(newImageError(err).PublicMessage(), answer) {
				t.Fatal("public response contains reply")
			}
		}
	})
}

func TestReplyPrivacyAndLimit(t *testing.T) {
	h := &upstream.UpstreamHTTPError{StatusCode: 429, Body: `{"error":{"message":"稍后重试","secret":"private"},"input":"private"}`}
	fields := map[string]any{}
	recordImageReplies(fields, h, upstream.ImageReplyText{Text: "Authorization: Bearer private\nCookie: sid=private\napi_key=private\n" + strings.Repeat("🌼", 9000)}, upstream.ImageReplyText{})
	rows := fields["upstream_replies"].([]map[string]any)
	data, _ := json.Marshal(fields)
	if strings.Contains(string(data), "private") || strings.Contains(imageLogError(newImageError(h)), "private") || rows[1]["text"] != "稍后重试" || rows[0]["truncated"] != true || rows[0]["redacted"] != true || utf8.RuneCountInString(rows[0]["text"].(string)) != imageReplyLimit {
		t.Fatal("expected bounded redacted reply")
	}
}
