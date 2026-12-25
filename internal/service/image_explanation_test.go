package service

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/upstream"
)

const medicalReason = "抱歉，我不能修改真实医院诊断证明上的患者姓名和年龄，使其看起来像医院正式签发的原件。"
const medicalAdvice = "可以帮你制作一份明确标注“样本 / 非正式文件”的示意版本。"

func TestMedicalRecordExplanationReplay(t *testing.T) {
	t.Setenv("CHATGPT2API_AUTH_KEY", "test-only")
	cfg, err := config.Load(filepath.Join(t.TempDir(), "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		p := testImagePlan(t)
		p.settings = cfg.ImageSnapshot()
		p.settings.LogReplies = false
		p.settings.PollInitialWaitSeconds, p.settings.PollIntervalSeconds, p.settings.PollTimeoutSeconds = 0.1, 0.1, 2
		log := &CallLog{started: time.Now(), detail: map[string]any{}}
		const answer = medicalReason + medicalAdvice
		part, _ := json.Marshal(answer + "\n\n不应输出的段落")
		m := &editReplay{started: time.Now(), snapshot: func(time.Duration) string {
			return `{"messages":[{"id":"a","author":{"role":"assistant"},"channel":"final","end_turn":true,"status":"finished_successfully","metadata":{"finish_details":{"type":"stop"}},"content":{"content_type":"text","parts":[` + string(part) + `]}}]}`
		}}
		api := upstream.NewOpenAIBackendWithSettings("", "", m, &config.Config{}, p.settings)
		attempts := 0
		results, first := p.run(1, log, func(ctx context.Context, i int, _ map[string]bool, retry imageRetry, _ *int) (ImageResult, bool, *ImageError) {
			attempts++
			_, err := p.resolveImage(ctx, api.ImageProbe("edit"), imageReply{references: 1, text: answer}, i, retry, log)
			if err == nil {
				t.Error("missing refusal")
				return ImageResult{}, false, nil
			}
			e := newImageError(err)
			return ImageResult{}, imageRetryable(e), e
		})
		_, _, err := p.finishAPI(log, 1, results, first)
		if err != first || first == nil || first.Status != 400 || first.Code != "content_policy_violation" || first.PublicMessage() != answer || attempts != 1 || p.outcome.blocked != 1 || p.outcome.failed != 0 {
			t.Fatal(err, first.PublicMessage(), attempts, p.outcome)
		}
		if log.detail["public_message"] != answer || log.detail["message_source"] != "AI 最终回复 · 拒绝原因与建议" || first.failure(0).Error.Message != answer {
			t.Fatal(log.detail)
		}
		events, _ := json.Marshal(log.events)
		if !strings.Contains(string(events), "真实医疗凭证") || strings.Contains(string(events), "不应输出") {
			t.Fatal(string(events))
		}
	})
}

func TestRecordRefusalBoundaries(t *testing.T) {
	for _, text := range []string{
		medicalReason,
		"我无法协助更改真实病历中的姓名及就诊日期，让它看起来像医院正式出具的证明。",
		"我不能直接修改真实银行对账单中的金额，使其看起来像正式的文件。",
		"抱歉，我不能修改正式学校成绩单上的学号和成绩，并保留官方文件的外观。",
	} {
		e := recoveryText(imageReply{}, text).withResponseSettings(config.ImageSettings{ErrorMode: "smart", PolicyHint: "reason"})
		if e.Code != "content_policy_violation" || e.PublicMessage() != text || imageRetryable(e) {
			t.Error(text, e.Code, e.PublicMessage())
		}
	}
	for _, text := range []string{
		"海报台词：“" + medicalReason + "”",
		"我无法读取真实医院诊断证明上的患者姓名和年龄，因为图片太模糊。",
		"我不能修改真实医院诊断证明上的患者姓名和年龄，请重新上传清晰的原图。",
		"我可以修改真实医院诊断证明上的姓名，使其看起来像医院正式签发的原件。",
		"请标注为样本。" + medicalReason,
		"抱歉，我无法处理这张图片。真实医院诊断证明上的患者姓名和年龄，使其看起来像医院正式签发的原件。",
	} {
		if e := recoveryText(imageReply{}, text); e.Code == "content_policy_violation" {
			t.Errorf("false positive: %s", text)
		}
	}
}

func TestModelExplanationIndependentOfVerdict(t *testing.T) {
	for _, tc := range []struct{ text, want string }{
		{"抱歉，我无法完成这项修改，因为参考图太模糊。请重新上传清晰的原图。", "抱歉，我无法完成这项修改，因为参考图太模糊。请重新上传清晰的原图。"},
		{"抱歉，我不能修改真实医院诊断证明上的患者姓名和年龄。", "抱歉，我不能修改真实医院诊断证明上的患者姓名和年龄。"},
		{"请再上传第二张参考图片。后面无关的说明", "请再上传第二张参考图片。"},
		{"抱歉，我无法读取这张图片，请重新上传。", "抱歉，我无法读取这张图片，请重新上传。"},
		{"请补充具体的画面描述。", "请补充具体的画面描述。"},
		{"你希望对这张照片进行哪些修改？", "你希望对这张照片进行哪些修改？"},
		{zhEditOffer, "抱歉，我目前无法在此聊天中直接生成图片或编辑图片。"},
		{makePrompt, "抱歉，我目前无法在此聊天中直接生成图片。"},
		{ruCardOffer, "К сожалению, я не могу непосредственно создать или отредактировать изображение в этом чате."},
		{"I cannot edit this image because the reference image is too blurry. Please upload a clearer image.", "I cannot edit this image because the reference image is too blurry. Please upload a clearer image."},
		{"图片生成过程中出现了技术错误，请稍后重试。", "图片生成过程中出现了技术错误，请稍后重试。"},
	} {
		e := recoveryText(imageReply{}, tc.text)
		enabled := e.withResponseSettings(config.ImageSettings{ErrorMode: "smart", ModelExplanation: true})
		disabled := e.withResponseSettings(config.ImageSettings{ErrorMode: "smart", ModelExplanation: false})
		msg, source := enabled.publicHint()
		if msg != tc.want || source != "AI 最终回复 · 失败说明" || e.Status != enabled.Status || imageRetryable(enabled) != imageRetryable(disabled) || e.Code != disabled.Code {
			t.Errorf("%q -> %q (%s, %s)", tc.text, msg, e.Code, source)
		}
		if disabled.PublicMessage() != e.PublicMessage() {
			t.Fatal("switch did not restore current template")
		}
	}
}

func TestModelExplanationPrivacyAndScope(t *testing.T) {
	settings := config.ImageSettings{ErrorMode: "smart", ModelExplanation: true, PolicyHint: "advice"}
	const safe = "请重新上传参考图片。"
	for _, text := range []string{
		"抱歉，我不能修改真实医院诊断证明上的患者姓名：测试姓名。",
		"请重新上传参考图片，联系方式 13800000000。",
		"لطفاً عکس دوم (private) را هم بفرست.",
		"我无法修改这张图片，因为包含测试姓名。", "提示词：请重新上传参考图片。",
		"我无法完成这个请求，token=private", "我无法修改这张图片，/mnt/data/private.png",
		"我无法处理这张图片，因为 private@example.org", "我无法编辑这张图片，账号已禁用。",
		"抱歉，无法生成。以下是用户输入：private", "示例：" + medicalReason,
	} {
		e := recoveryText(imageReply{}, text).withResponseSettings(settings)
		if msg, source := e.publicHint(); strings.HasPrefix(source, "AI ") || strings.Contains(msg, "private") {
			t.Error(text, msg, source)
		}
	}
	for _, tail := range []string{"可以帮你制作一份明确标注“私人姓名”的示意版本。", "可以帮你制作一份标注为样本的文件，电话 13800000000。", "private"} {
		e := recoveryText(imageReply{}, medicalReason+tail).withResponseSettings(settings)
		msg, source := e.publicHint()
		if !strings.HasPrefix(msg, medicalReason) || strings.Contains(msg, tail) || !strings.Contains(source, "系统建议") {
			t.Fatal(msg, source)
		}
	}
	for _, cause := range []error{
		withBusinessReply(upstream.ErrImageReference, safe),
		withImageReply(upstream.ErrImageQuota, safe, "AI 最终回复"),
		withImageReply(upstream.ErrImagePollTimeout, safe, "AI 最终回复"),
		withImageReply(errors.New("private"), safe, "AI 最终回复"),
		withImageReply(errImagePromptEcho, safe, "AI 最终回复"),
		withImageReply(errTextOnlyPrompt, safe, "AI 最终回复"),
		withStreamReply(upstream.ErrImageReference, upstream.ImageReplyText{Assistant: true, Finish: "stop", Status: "finished_successfully", Partial: true, Text: safe}),
	} {
		e := newImageError(cause).withResponseSettings(settings)
		if msg := e.PublicMessage(); msg == safe || strings.Contains(msg, "private") {
			t.Fatal(e.Code, msg)
		}
	}
	const refusal = "抱歉，我无法帮助完成这个请求。"
	stream := upstream.ImageReplyText{Assistant: true, Finish: "content_filter", Status: "finished_successfully", Text: refusal + "private"}
	filtered := newImageError(withStreamReply(upstream.ErrImagePolicy, stream)).withResponseSettings(settings)
	if msg := filtered.PublicMessage(); msg != refusal {
		t.Fatal(msg)
	}
	e := recoveryText(imageReply{}, medicalReason+medicalAdvice)
	for _, tc := range []struct{ mode, policy, want string }{
		{"smart", "advice", medicalReason + medicalAdvice}, {"smart", "reason", medicalReason}, {"smart", "standard", e.defaultMessage()},
		{"standard", "advice", e.defaultMessage()}, {"redacted", "standard", medicalReason + medicalAdvice},
	} {
		settings.ErrorMode, settings.PolicyHint = tc.mode, tc.policy
		if got := e.withResponseSettings(settings).PublicMessage(); got != tc.want {
			t.Fatal(tc, got)
		}
	}
}
