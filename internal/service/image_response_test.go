package service

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/upstream"
)

func TestImageResponseSettings(t *testing.T) {
	t.Setenv("CHATGPT2API_AUTH_KEY", "test-only")
	path := filepath.Join(t.TempDir(), "config.yaml")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	before := cfg.ImageSnapshot()
	if !before.ModelExplanation || before.PolicyHint != "advice" || before.ErrorMode != "smart" || before.ErrorMaxChars != 300 || !before.LogReplies {
		t.Fatal("unsafe defaults")
	}
	const mode, limit, logs = "image_error_mode", "image_error_max_chars", "image_log_replies"
	for _, bad := range []map[string]any{
		{"image_model_explanation": "false"}, {"image_model_explanation": nil}, {"image_policy_hint": "raw"}, {"image_policy_hint": nil}, {mode: "raw"}, {mode: nil}, {limit: 63}, {limit: 2049}, {limit: 72.5}, {logs: "false"},
	} {
		if _, err := cfg.Update(bad); err == nil {
			t.Fatal("invalid option accepted")
		}
	}
	for _, value := range []string{"standard", "smart", "redacted"} {
		pub, err := cfg.Update(map[string]any{mode: value, "image_model_explanation": false, "image_policy_hint": "reason", limit: float64(64), logs: false})
		if err != nil || pub["image_model_explanation"] != false || pub["image_policy_hint"] != "reason" || pub[mode] != value || pub[limit] != 64 || pub[logs] != false {
			t.Fatal("settings update failed", err)
		}
	}
	reloaded, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	s := reloaded.ImageSnapshot()
	if s.ModelExplanation || s.PolicyHint != "reason" || s.ErrorMode != "redacted" || s.ErrorMaxChars != 64 || s.LogReplies {
		t.Fatal("response settings not persisted")
	}
	errText := newImageError(withImageReply(upstream.ErrImageNotGenerated, strings.Repeat("🌼", 170), "AI 最终回复"))
	if strings.Contains(errText.withResponseSettings(before).PublicMessage(), "🌼") {
		t.Fatal("existing request changed mode")
	}
	if got := errText.withResponseSettings(s).PublicMessage(); got != strings.Repeat("🌼", 63)+"…" || !utf8.ValidString(got) {
		t.Fatal("expected Unicode-safe truncation")
	}
}

func TestSecondMaterialAlreadySubmitted(t *testing.T) {
	for _, text := range []string{
		"请再上传第二张目标人脸照片。", "请上传**第二份文档**（Word、PDF 或图片均可）。",
		"请上传两张人物参考照片（左侧人物和右侧人物各一张）。", "Please upload two reference photos.",
		"请上传图1和图2两张参考图片，收到后可以继续。", "请再上传第二位人物的肖像照，我目前只收到一张。",
	} {
		r := upstream.ImageReplyText{Assistant: true, Status: "finished_successfully", Finish: "stop", Text: text}
		reply := imageReply{references: 2}
		e := newImageError(reply.classifyFinalText(r, upstream.ErrImageNotGenerated, map[string]any{}))
		if e.Status != 502 || e.Code != "image_reference_unavailable" || imageRetryable(e) {
			t.Fatal(e.Status, e.Code)
		}
	}
}

func TestSmartImageHints(t *testing.T) {
	for _, tc := range []struct {
		cause          error
		text, category string
	}{
		{upstream.ErrImageNotGenerated, "# 提示词（中文翻译）\n**PROMPT**", "提示词翻译"},
		{upstream.ErrImageNotGenerated, "## 优化后的提示词：", "提示词整理"},
		{upstream.ErrImageNotGenerated, "**图片分析**", "图片分析"},
		{upstream.ErrImageNotGenerated, "## 分镜脚本：", "分镜脚本"},
		{upstream.ErrImageNotGenerated, "Кадр 1: сцена", "分镜脚本"},
		{upstream.ErrImageNotGenerated, "以下是说明，正文里提到了中文翻译", "仅返回文字"},
		{upstream.ErrImageNotGenerated, "OK", "仅返回文字"},
		{upstream.ErrImageNotGenerated, "抱歉，我无法制作广告图片，当前服务不可用。", "生图服务异常"},
		{upstream.ErrImageNotGenerated, "图片暂时无法处理，很抱歉，请稍后再试。", "生图服务异常"},
		{upstream.ErrImageNotGenerated, "抱歉，图片生成过程中出现了技术错误，暂时未能成功生成图片。", "生图服务异常"},
		{upstream.ErrImageNotGenerated, "抱歉，我无法完成请求。", "仅返回文字"},
		{upstream.ErrImageNotGenerated, "我可以按两张参考图融合成 3:4 电影级写实画面。请问希望呈现怎样的场景？", "场景追问"},
		{upstream.ErrImageReference, "抱歉，请上传图一和图二，我就可以继续。", "缺少第二张参考图"},
		{upstream.ErrImageReference, "请上传参考图片。", "缺少参考图"},
		{upstream.ErrImageReference, "请上传 a.png 和 b.png。目前没有检测到可供编辑的源文件。", "缺少源图片"},
		{upstream.ErrImageReference, "请再上传第二张目标人脸照片。", "缺少第二张参考图"},
		{upstream.ErrImageReference, "请再上传视频，或提供视频中人物的清晰截图。", "缺少视频截图"},
		{upstream.ErrImagePrompt, "请上传第一份文档。", "缺少文档"},
		{upstream.ErrImagePrompt, "请上传**第二份文档**（Word、PDF 或图片均可）。", "缺少第二份文档"},
		{upstream.ErrImagePrompt, "请告诉我希望三张参考图中的人物以什么场景和方式出现在同一张图片中？", "合成场景"},
		{errImageUnavailable, "目前無法在此對話中直接生成圖片。", "生图能力不可用"},
		{errReferenceUnavailable, "请上传第二份文档。", "文档内容未识别"},
		{errReferenceUnavailable, "请上传第二张照片。", "参考图未识别"},
		{upstream.ErrImageReference, "无法读取图片。", "参考图无效"},
		{upstream.ErrImagePrompt, "请标明位置。", "修改区域"},
		{upstream.ErrImagePrompt, "请告诉我这张素材合集的**主题是什么？**（例如：花朵。）", "图片主题"},
		{upstream.ErrImagePrompt, "请补充图片描述。", "提示词"},
		{upstream.ErrImagePolicy, "请求违反了内容政策。", "安全审核"},
	} {
		t.Run(tc.category, func(t *testing.T) {
			answer := tc.text + "\nprivate"
			e := newImageError(withImageReply(tc.cause, answer, "AI 最终回复"))
			message, source := e.publicHint()
			if source != "智能分类 · "+tc.category || strings.Contains(message, "private") || message == "" {
				t.Fatal(message, source)
			}
			standard := e.withResponseSettings(config.ImageSettings{ErrorMode: "standard"})
			if standard.PublicMessage() != e.defaultMessage() || e.Code != standard.Code || e.Status != standard.Status ||
				imageRetryable(e) != imageRetryable(standard) {
				t.Fatal("mode changed the verdict")
			}
		})
	}
	for _, mode := range []string{"smart", "standard", "redacted"} {
		for _, cause := range []error{upstream.ErrImageQuota, upstream.ErrImageRateLimit, upstream.ErrImageStream, upstream.ErrImagePollTimeout} {
			e := newImageError(withImageReply(cause, "private", "AI 最终回复")).withResponseSettings(config.ImageSettings{ErrorMode: mode})
			if e.PublicMessage() != e.defaultMessage() {
				t.Fatal("operational detail leaked", mode, e.Code)
			}
		}
	}
}

func TestImageTranslationReplyPipeline(t *testing.T) {
	synctest.Test(t, replayImageTranslation)
}

func replayImageTranslation(t *testing.T) {
	const want = "本次仅返回了文字内容，未生成图片。请明确要求直接生成图片，避免仅翻译或整理提示词。"
	answer := "# 提示词（中文翻译）\n\n**PROMPT（正向提示词）：**\n" + strings.Repeat("private 测试段落。", 136)
	for _, partial := range []bool{false, true} {
		p := testImagePlan(t)
		p.partial = partial
		p.settings.ErrorMode = "smart"
		p.settings.PollTimeoutSeconds = 15
		p.settings.LogReplies = !partial
		log := &CallLog{started: time.Now(), detail: map[string]any{}}
		results, first := p.run(2, log, func(ctx context.Context, i int, _ map[string]bool, retry imageRetry, _ *int) (ImageResult, bool, *ImageError) {
			if i == 1 {
				return ImageResult{URL: "saved"}, false, nil
			}
			part, _ := json.Marshal(answer)
			m := &editReplay{started: time.Now(), snapshot: func(time.Duration) string {
				return `{"messages":[{"author":{"role":"assistant"},"channel":"final","end_turn":true,"status":"finished_successfully","metadata":{"finish_details":{"type":"stop"}},"content":{"content_type":"text","parts":[` + string(part) + `]}}]}`
			}}
			api := upstream.NewOpenAIBackendWithSettings("", "", m, &config.Config{}, p.settings)
			_, err := p.resolveImage(ctx, api.ImageProbe("edit"), imageReply{text: answer}, i, retry, log)
			return ImageResult{}, false, newImageError(err)
		})
		_, failures, err := p.finishAPI(log, 2, results, first)
		if first == nil || first.Code != "image_not_generated" || first.Status != 502 || first.PublicMessage() != want || imageRetryable(first) {
			t.Fatal("unexpected verdict", first)
		}
		if partial {
			if err != nil || len(failures) != 1 || failures[0].Error.Message != want || failures[0].Status != 502 {
				t.Fatal("partial response mismatch")
			}
		} else if err != first || log.detail["public_message"] != want || log.detail["message_source"] != "智能分类 · 提示词翻译" {
			t.Fatal("strict response mismatch")
		}
		events, _ := json.Marshal(log.events)
		if strings.Contains(string(events), "private") != p.settings.LogReplies || !strings.Contains(string(events), want) {
			t.Fatal("diagnostics or public message mismatch")
		}
	}
}
