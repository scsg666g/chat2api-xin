package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

func TestReplyRulePreviewDetails(t *testing.T) {
	cfg := &config.Config{}
	cfg.Image.ErrorMode = config.ImageErrorStandard
	cfg.Image.PolicyKeywords = "已保存"
	router := gin.New()
	NewSystemHandler(cfg, nil, nil).RegisterRoutes(router.Group("/api"))
	rec := httptest.NewRecorder()
	body := `{"text":"已保存，缺失附件","image_reply_rules":"missing_image:缺失附件\ntext:已保存"}`
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/settings/policy/preview", strings.NewReader(body)))
	var got service.PolicyPreviewDetails
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil ||
		got.Status != 400 || got.Selected != 1 || got.Code != "invalid_image_reference" || len(got.Hits) != 2 ||
		got.Retryable || got.Message == "" || strings.Contains(got.Message, "已保存") || cfg.Image.ReplyRules != "" {
		t.Fatalf("unexpected preview: %d %s", rec.Code, rec.Body)
	}
}

func TestReplyRuleBlockDraftAndReplay(t *testing.T) {
	cfg := &config.Config{}
	cfg.Image.ReplyRules = "text:我目前无法"
	cfg.Image.BlockReplyRules = true
	router := gin.New()
	NewSystemHandler(cfg, nil, nil).RegisterRoutes(router.Group("/api"))
	for _, saved := range []bool{false, true} {
		body, _ := json.Marshal(map[string]any{
			"text": "我目前无法直接编辑图片。", "image_reply_rules": cfg.Image.ReplyRules,
			"image_block_reply_rules": false, "use_saved_rules": saved,
		})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest("POST", "/api/settings/policy/preview", strings.NewReader(string(body))))
		var got service.PolicyPreviewDetails
		expected := cfg.ImageSnapshot()
		expected.BlockReplyRules = saved
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.Version != expected.ReplyRuleVersion() ||
			!cfg.Image.BlockReplyRules || got.Selected != 1 ||
			(saved && (got.Original != "仅返回文字" || got.Code != "content_policy_violation")) ||
			(!saved && (got.Original != "" || got.Code != "image_not_generated")) {
			t.Fatal(saved, rec.Code, rec.Body)
		}
	}
}

func TestReplaySavedRules(t *testing.T) {
	cfg := &config.Config{}
	cfg.Image.ReplyRules = "missing_image:请先+上传\ntext:上传"
	before := cfg.ImageSnapshot().ReplyRuleVersion()
	router := gin.New()
	NewSystemHandler(cfg, nil, nil).RegisterRoutes(router.Group("/api"))
	for refs, code := range []string{"invalid_image_reference", "image_reference_unavailable"} {
		body, _ := json.Marshal(map[string]any{
			"text": "请先上传商品实物图", "image_reply_rules": "policy:商品", "reference_count": refs, "use_saved_rules": true,
		})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest("POST", "/api/settings/policy/preview", strings.NewReader(string(body))))
		var result service.PolicyPreviewDetails
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &result) != nil || result.Code != code || result.Selected != 1 ||
			result.Version != before || cfg.ImageSnapshot().ReplyRuleVersion() != before || result.Retryable {
			t.Fatal(rec.Code, rec.Body)
		}
	}
}

func TestPolicyPreview(t *testing.T) {
	cfg := &config.Config{}
	cfg.Image.PolicyKeywords = "已保存的规则"
	router := gin.New()
	NewSystemHandler(cfg, nil, nil).RegisterRoutes(router.Group("/api"))
	for _, tc := range []struct {
		name, text, keywords, groups, exclusions string
		want                                     service.PolicyPreview
	}{
		{"temporal", "我目前无法生成图片。", "我目前无法", "", "",
			service.PolicyPreview{Ignored: "泛化普通词", Classification: "仅返回文字，原因不明"}},
		{"session", "抱歉，我目前无法在此对话中直接生成图片。", "我目前无法\n抱歉\n无法", "无法+生成\n抱歉+无法", "",
			service.PolicyPreview{Ignored: "泛化组合词", Classification: "生图能力不可用"}},
		{"direct refusal", "抱歉，我无法生成这种类型的画面。", "抱歉", "无法+生成\n 抱歉 ＋ 无法 ", "",
			service.PolicyPreview{Source: "自定义组合词「抱歉+无法」", Ignored: "泛化组合词", Classification: "自定义安全规则"}},
		{"reversed pair", "很抱歉，我不能直接编辑这类素材。", "", "不能+抱歉", "",
			service.PolicyPreview{Source: "自定义组合词「不能+抱歉」", Classification: "自定义安全规则"}},
		{"excluded pair", "抱歉，我不能直接编辑这类素材。", "", "抱歉+不能", "这类素材",
			service.PolicyPreview{Excluded: "这类素材", Classification: "仅返回文字，原因不明"}},
		{"quoted pair", "海报文字：“抱歉，我不能直接编辑这类素材。”", "", "抱歉+不能", "",
			service.PolicyPreview{Ignored: "泛化组合词", Classification: "仅返回文字，原因不明"}},
		{"service unavailable", "抱歉，我无法生成图片，当前服务不可用。", "", "抱歉+无法", "",
			service.PolicyPreview{Ignored: "泛化组合词", Classification: "生图服务异常"}},
		{"specific group", "平台规则暂时无法显示。", "暂时无法", " 无法 ＋ 平台规则 ", "",
			service.PolicyPreview{Source: "自定义组合词「无法+平台规则」", Ignored: "泛化普通词", Classification: "自定义安全规则"}},
		{"excluded", "没有违反社区规范。", "社区规范", "没有+社区规范", "没有违反",
			service.PolicyPreview{Excluded: "没有违反", Classification: "仅返回文字，原因不明"}},
		{"priority", "请求过于频繁，请稍后再试。", "请求过于频繁", "", "",
			service.PolicyPreview{Source: "自定义违规词「请求过于频繁」", Classification: "请求限流"}},
		{"draft", "A SAFETY NOTICE applies here.", " Safety Notice \nsafety notice", "", "",
			service.PolicyPreview{Source: "自定义违规词「Safety Notice」", Classification: "自定义安全规则"}},
		{"invalid group", "普通回复", "", "重复+重复", "", service.PolicyPreview{}},
		{"blank", "  ", "", "", "", service.PolicyPreview{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := json.Marshal(map[string]string{
				"text": tc.text, "image_policy_keywords": tc.keywords,
				"image_policy_groups": tc.groups, "image_policy_exclusions": tc.exclusions,
			})
			if err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/settings/policy/preview", strings.NewReader(string(body))))
			if cfg.Image.PolicyKeywords != "已保存的规则" || cfg.Image.PolicyGroups != "" || cfg.Image.PolicyExclusions != "" {
				t.Fatal("试匹配改写了已保存的规则")
			}
			if tc.want.Classification == "" {
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("invalid draft: %d %s", rec.Code, rec.Body)
				}
				return
			}
			var got service.PolicyPreview
			if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got != tc.want {
				t.Fatalf("got %d %s, want %+v", rec.Code, rec.Body, tc.want)
			}
		})
	}
}
