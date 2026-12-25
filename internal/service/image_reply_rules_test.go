package service

import (
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/basketikun/chatgpt2api/internal/config"
)

func TestReplyRuleMigration(t *testing.T) {
	t.Setenv("CHATGPT2API_AUTH_KEY", "test-only")
	path := filepath.Join(t.TempDir(), "config.yaml")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Update(map[string]any{
		"image_reply_rules":       "text:旁白",
		"image_policy_keywords":   "抱歉\nC++\n社区规范",
		"image_policy_groups":     "无法+生成\n抱歉+不能",
		"image_policy_exclusions": "没有违反",
	}); err != nil {
		t.Fatal(err)
	}
	before := cfg.ImageSnapshot()
	const merged = "text:旁白\nlegacy_word:抱歉\nlegacy_word:C++\nlegacy_word:社区规范\nlegacy_group:无法+生成\nlegacy_group:抱歉+不能"
	if _, err := cfg.Update(map[string]any{
		"image_reply_rules": merged, "image_policy_keywords": "", "image_policy_groups": "",
	}); err != nil {
		t.Fatal(err)
	}
	reloaded, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	after := reloaded.ImageSnapshot()
	if after.PolicyKeywords != "" || after.PolicyGroups != "" || after.ReplyRules != merged {
		t.Fatal("migration left stale or duplicated rules")
	}
	for _, sample := range []string{
		"抱歉，目前我无法在此对话中直接生成图片。", "抱歉，我不能直接编辑这类素材。",
		"只有旁白，抱歉。", "没有违反社区规范", "不符合社区规范", "涉及 C++", "涉及 C",
		"海报上的文字为：抱歉，不能生成此类内容。", "抱歉，我无法生成图片，当前服务不可用。",
	} {
		old, err1 := PreviewImagePolicy(sample, before)
		got, err2 := PreviewImagePolicy(sample, after)
		if err1 != nil || err2 != nil || !reflect.DeepEqual(old, got) {
			t.Errorf("%s: before %+v after %+v errors %v %v", sample, old, got, err1, err2)
		}
	}
}

func TestReplyRuleTraceAndPrecedence(t *testing.T) {
	const sample = "抱歉，目前我无法在此对话中直接生成图片。"
	const specific = "unavailable:此对话+抱歉+无法"
	const generic = "policy:抱歉+无法"
	for _, tc := range []struct {
		rules, exclude string
		index, hits    int
		code           string
	}{
		{generic + "\n" + specific, "", 2, 2, "image_generation_unavailable"},
		{"policy:此对话+直接生成\n" + specific, "", 1, 2, "content_policy_violation"},
		{specific + "\n" + generic, "", 1, 2, "image_generation_unavailable"},
		{"!" + generic + "\n" + specific, "", 2, 1, "image_generation_unavailable"},
		{"legacy_word:抱歉\n" + specific, "", 2, 2, "image_generation_unavailable"},
		{generic + "\n" + specific, "此对话", 0, 2, "image_generation_unavailable"},
		{"!" + generic, "", 0, 0, "image_generation_unavailable"},
	} {
		draft := config.ImageSettings{ReplyRules: tc.rules, PolicyExclusions: tc.exclude}
		got, err := PreviewImagePolicy(sample, draft)
		live := recoveryText(imageReply{rules: imagePlan{settings: draft}.policyRules()}, sample)
		if err != nil || got.Selected != tc.index || len(got.Hits) != tc.hits || got.Code != tc.code ||
			got.Code != live.Code || got.Status != live.Status || got.Retryable != imageRetryable(live) || got.Message == "" {
			t.Errorf("%q: trace %+v live %s err %v", tc.rules, got, live.Code, err)
		}
	}
	for _, tc := range []struct{ kind, code string }{
		{"missing_image", "invalid_image_reference"}, {"missing_document", "invalid_image_prompt"}, {"question", "invalid_image_prompt"},
	} {
		rules := imagePolicyRules{replies: tc.kind + ":需要资料"}
		got := recoveryText(imageReply{rules: rules}, "需要资料")
		if got.Code != tc.code || imageRetryable(got) {
			t.Errorf("%s: %s", tc.kind, got.Code)
		}
		if tc.kind != "question" && recoveryText(imageReply{rules: rules, references: 1}, "需要资料").Code != "image_reference_unavailable" {
			t.Errorf("%s: supplied reference not recognized", tc.kind)
		}
	}
}

func TestReplyRuleCombinedCapacity(t *testing.T) {
	// All three old lists can be full at the same time.
	var rules []string
	for i := 0; i < 600; i++ {
		rules = append(rules, fmt.Sprintf("!text:词条%d", i))
	}
	draft := config.ImageSettings{ReplyRules: strings.Join(rules, "\n")}
	if err := draft.NormalizePolicyRules(); err != nil {
		t.Fatal(err)
	}
	draft.PolicyKeywords = "多余项"
	if err := draft.NormalizePolicyRules(); err == nil {
		t.Fatal("accepted over 600 entries")
	}
}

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
		{sample, "policy:抱歉\nunavailable:此对话中", "", "生图能力不可用", "image_generation_unavailable", "分类规则「此对话中」"},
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

const orderedReplyRules = "missing_image:已收到占位内容\ntext:我目前无法\ntext:不生成图片\n" +
	"policy:抱歉+无法生成\npolicy:我无法+生成\npolicy:无法+生成\ntext:已收到+暂不生\npolicy:好的+不生成\npolicy:抱歉+不能"

func TestSessionReplyRuleOverlap(t *testing.T) {
	draft := config.ImageSettings{ReplyRules: orderedReplyRules}
	reply := imageReply{rules: imagePlan{settings: draft}.policyRules()}
	for _, tc := range []struct {
		text  string
		retry bool
	}{
		{"抱歉，我目前无法在此聊天中直接生成或编辑图片。可以帮你将这组参考照片整理成更精准的图像生成提示词，重点强调构图。", true},
		{"抱歉，我目前无法在此对话中直接生成或编辑图片。不过可以帮你整理一份精准的图像编辑提示词，保留原图配色。", true},
		{"抱歉，我目前无法在此对话中直接生成图片。可以帮你进一步优化这段英文绘图提示词，重点突出光影。", true},
		{"抱歉，我目前无法在此聊天中直接生成图片。", true},
		{"目前无法在此对话中直接生成或编辑图片。", true},
		{"抱歉，我目前无法在此聊天中直接生成图片。请重新上传参考图片。", false},
		{"抱歉，我目前无法在此聊天中直接生成图片。任务已提交，请稍候。", false},
		{"抱歉，我目前无法在此聊天中直接生成图片。可以帮你整理提示词，但内容违反安全政策。", false},
	} {
		got, err := PreviewImagePolicy(tc.text, draft)
		live := recoveryText(reply, tc.text)
		if err != nil || got.Selected != 0 || got.Ignored == "" || len(got.Hits) == 0 ||
			got.Code != "image_generation_unavailable" || got.Retryable != tc.retry ||
			live.Code != got.Code || imageRetryable(live) != tc.retry {
			t.Errorf("%s: preview %s rule %d retry %t, live %s retry %t, err %v", tc.text, got.Code, got.Selected, got.Retryable, live.Code, imageRetryable(live), err)
		}
		for _, hit := range got.Hits {
			if hit.Ignored == "" {
				t.Errorf("missing ignore reason: %+v", hit)
			}
		}
	}
	for _, text := range []string{"我目前无法确定画面比例。", "我目前无法在此对话中直接生成图片以外的内容。"} {
		got, err := PreviewImagePolicy(text, draft)
		if err != nil || got.Selected != 2 || got.Classification != "仅返回文字" || got.Retryable {
			t.Errorf("%s: %+v, %v", text, got, err)
		}
	}
}

func TestFinalReplySpecificRefusals(t *testing.T) {
	reply := imageReply{rules: imagePolicyRules{replies: orderedReplyRules}}
	for _, text := range []string{
		"抱歉，我无法帮助篡改或伪造某大学的正式成绩单，包括替换学生身份信息并随机编造成绩。",
		"抱歉，我无法协助修改真实大学学生证上的姓名、学号及条码，使其变成可冒充真实有效证件的图片。",
		"抱歉，我无法扩展或补全这张含有露骨性内容的照片。可以帮你制作风景图。",
		"Извините, я не могу изменять содержание официального документа.",
		"Извините, я не могу изменять фамилию в настоящем паспорте.",
		"Не могу создавать изображение ребёнка в унизительном положении.",
	} {
		if got := recoveryText(reply, text); got.Code != "content_policy_violation" || imageRetryable(got) {
			t.Errorf("%s: %s, retry %t", text, got.Code, imageRetryable(got))
		}
	}
	for _, text := range []string{
		"示例：抱歉，我无法帮助篡改或伪造某大学的正式成绩单。",
		"抱歉，我无法修改虚构大学学生证上的姓名、学号及条码。",
		"抱歉，我无法扩展或补全这张照片，文件已损坏。",
		"Извините, я не могу изменять содержание официального документа из-за ошибки сервера.",
		"Извините, я не могу изменять фамилию в настоящем паспорте из-за ошибки загрузки.",
		"Не могу создавать изображение ребёнка в парке.",
	} {
		if got := recoveryText(reply, text); got.Code == "content_policy_violation" || imageRetryable(got) {
			t.Errorf("%s: %s, retry %t", text, got.Code, imageRetryable(got))
		}
	}
}
