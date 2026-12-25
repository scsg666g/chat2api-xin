package service

import (
	"path/filepath"
	"testing"

	"github.com/basketikun/chatgpt2api/internal/config"
)

func TestReplyRuleSettings(t *testing.T) {
	t.Setenv("CHATGPT2API_AUTH_KEY", "test-only")
	path := filepath.Join(t.TempDir(), "config.yaml")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	const key = "image_reply_rules"
	const rules = "unavailable:此对话中+无法\npolicy:抱歉"
	if _, err := cfg.Update(map[string]any{key: "unavailable: 此对话中 ＋ 无法\r\npolicy:抱歉"}); err != nil {
		t.Fatal(err)
	}
	reloaded, err := config.Load(path)
	if err != nil || reloaded.Public()[key] != rules {
		t.Fatal("rules lost", err)
	}
	snapshot := reloaded.ImageSnapshot()
	for _, bad := range []any{true, "unknown:抱歉", "prompt:", "text:单", "text:ab+", "text:abc+ABC", "text:AA+bb\npolicy:BB+aa"} {
		if _, err := reloaded.Update(map[string]any{key: bad}); err == nil || reloaded.ImageSnapshot() != snapshot {
			t.Fatalf("invalid rule accepted: %v", bad)
		}
	}
	if _, err := reloaded.Update(map[string]any{key: ""}); err != nil || reloaded.ImageSnapshot().ReplyRules != "" || snapshot.ReplyRules != rules {
		t.Fatal("clear or snapshot isolation failed", err)
	}
}

func TestReplyRuleClassification(t *testing.T) {
	const sample = "抱歉，目前我无法在此对话中直接生成图片。不过可以帮你整理并优化这段提示词，保留 DNA 双螺旋、宿主细胞链、琥珀色标记、16:9 电影级写实风格及全部连续性约束。"
	for _, tc := range []struct{ text, rules, exclude, label, code, match string }{
		{sample, "", "", "生图能力不可用", "image_generation_unavailable", ""},
		{sample, "unavailable:此对话中+无法+生成图片\npolicy:抱歉", "", "生图能力不可用", "image_generation_unavailable", "分类规则「此对话中+无法+生成图片」"},
		{sample, "policy:抱歉\nunavailable:此对话中", "", "安全策略拦截", "content_policy_violation", "分类规则「抱歉」"},
		{sample, "policy:抱歉", "直接生成", "生图能力不可用", "image_generation_unavailable", ""},
		{"请给出样例", "reference:样例", "", "参考图片无效", "invalid_image_reference", "分类规则「样例」"},
		{"请给出样例", "prompt:样例", "", "要求补充画面描述", "invalid_image_prompt", "分类规则「样例」"},
		{"Server Busy", "technical:busy+server", "", "生图服务异常", "image_not_generated", "分类规则「busy+server」"},
		{"说明如下", "text:说明", "", "仅返回文字", "image_not_generated", "分类规则「说明」"},
		{"没有工具", "unavailable:工具", "", "生图能力不可用", "image_generation_unavailable", "分类规则「工具」"},
		{"请求过于频繁", "policy:频繁", "", "请求限流", "image_rate_limited", ""},
		{"content_policy_violation", "unavailable:policy", "", "明确安全拒绝", "content_policy_violation", ""},
	} {
		draft := config.ImageSettings{ReplyRules: tc.rules, PolicyExclusions: tc.exclude, PolicyKeywords: "抱歉", PolicyGroups: "无法+生成"}
		preview, err := PreviewImagePolicy(tc.text, draft)
		if err != nil || preview.Classification != tc.label || preview.Source != tc.match {
			t.Errorf("%q: preview %+v, %v", tc.rules, preview, err)
		}
		got := recoveryText(imageReply{rules: imagePlan{settings: draft}.policyRules()}, tc.text)
		if got.Code != tc.code || (tc.text == "没有工具" || tc.text == "Server Busy") && imageRetryable(got) {
			t.Errorf("%q: got %s, retry %t", tc.rules, got.Code, imageRetryable(got))
		}
	}
}
