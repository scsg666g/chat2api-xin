package upstream

import (
	"errors"
	"strings"
	"testing"
)

func TestImageReplyStream(t *testing.T) {
	start := `data: {"message":{"author":{"role":"assistant"},"channel":"final","content":{"content_type":"text","parts":["draft"]}}}` + "\n"
	for _, tc := range []struct {
		stream, want string
		partial      bool
	}{
		{`data: {"message":` + imageTurnText + `}`, "A description of the picture", false},
		{start + `data: {"p":"/message/content/parts/0","o":"replace","v":"替换"}`, "替换", true},
		{start + `data: {"v":" text"}` + "\ndata: [DONE]", "draft text", false},
		{`data: {"message":` + imageTurnError + `}`, "生成的图片可能违反了关于第三方内容的防护限制。", false},
		{start + `data: {"message":` + imageTurnCall + `}` + "\n" + `data: {"v":"sensitive"}`, "draft", true},
		{`data: {"message":{"author":{"role":"assistant"},"channel":"analysis","content":{"content_type":"text","parts":["hidden"]}}}`, "", false},
	} {
		var r ImageReplyText
		readConversationStream(strings.NewReader(tc.stream), nil, false, true, &r)
		if r.Text != tc.want || r.Partial != tc.partial {
			t.Fatalf("unexpected capture %+v", r)
		}
	}
}

func TestCodexImageFinalAndBusinessError(t *testing.T) {
	const final = `{"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"请标明位置。"}]}`
	const image = `{"type":"image_generation_call","result":"b2s="}`
	api := &CodexAPI{}
	for _, tc := range []struct {
		event  string
		signal error
		want   string
	}{
		{`{"type":"response.completed","response":{"output":[` + final + `]}}`, ErrImageNotGenerated, "请标明位置。"},
		{`{"type":"response.completed","response":{"output":[` + final + "," + image + `]}}`, nil, "ok"},
		{`{"type":"response.failed","response":{"error":{"code":"invalid_prompt","message":"请修改提示词。"}}}`, ErrImagePrompt, "请修改提示词。"},
	} {
		data, err := api.ReadImage(strings.NewReader("data: " + tc.event + "\n"))
		if tc.signal == nil {
			if err != nil || string(data) != tc.want {
				t.Fatal(err, string(data))
			}
			continue
		}
		var failure *CodexImageError
		if !errors.As(err, &failure) || !errors.Is(err, tc.signal) || failure.Message != tc.want || strings.Contains(err.Error(), tc.want) {
			t.Fatal(err)
		}
	}
}

func TestImageStreamIgnoresSupersededReply(t *testing.T) {
	var r ImageReplyText
	var capture bool
	r.observeStream(map[string]any{"message": map[string]any{"author": map[string]any{"role": "assistant"}, "channel": "final", "status": "finished_successfully", "end_turn": true, "content": map[string]any{"content_type": "text", "parts": []any{"旧回复"}}}}, &capture)
	r.observeStream(map[string]any{"message": map[string]any{"author": map[string]any{"role": "tool"}}}, &capture)
	if !r.Partial {
		t.Fatal("superseded reply remained eligible for display")
	}
}
