package upstream

import (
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
