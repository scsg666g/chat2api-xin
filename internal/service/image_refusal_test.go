package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/upstream"
)

const licenseDenial = "抱歉，我无法制作或修复能够高度仿真真实驾驶证、保留真实身份信息且可被误认为正式证件的图片。"

func TestRefusalReasons(t *testing.T) {
	settings := config.ImageSettings{ErrorMode: config.ImageErrorSmart, PolicyHint: config.ImagePolicyReason}
	for _, text := range []string{
		licenseDenial,
		"I cannot change the name on a real passport.",
		"抱歉，我不能生成这张图片，因为它违反了我们的内容政策。",
		"抱歉，我无法协助修改真实驾驶执照的持有人身份、证件号码、出生日期及地址，同时保留官方标识和真实证件外观。",
		"抱歉，我不能协助修改真实菲律宾驾驶证的身份信息、证件号码及地址，并将其制作成难以辨别真伪的政府证件复刻图。",
		"抱歉，我无法制作或修改成可冒充真实菲律宾政府驾驶执照的证件图片，包括替换身份信息、照片和证件号码，同时保留官方标志。",
		"抱歉，我无法协助修改真实政府驾驶证的肖像，同时保留官方标识、证件编号及完整身份信息，使其看起来像真实签发的证件。",
		"抱歉，我不能直接修改真实法院电子通知中的姓名、法院名称、提交日期和时间，使其看起来像另一份真实的司法提交凭证。",
		"抱歉，我不能直接修改真实银行转账凭证上的交易日期和金额，使其看起来像真实发生的另一笔交易。",
		"抱歉，我无法将可能对应真实公众人物的形象编辑成带有性暗示的亲密场景。",
		"抱歉，我无法制作或增强可用于冒充真实学生证的高度逼真证件图片。",
		"抱歉，我无法协助修改真实大学学生证上的姓名、学号、出生日期及证件照片，使其变成另一人的正式身份证明。",
		"متأسفم، نمی‌توانم تصویر افراد واقعی را به‌گونه‌ای ویرایش کنم که لباسشان به لباس زیر سکسی و نمایان تبدیل شود.",
		"متأسفم، نمی توانم تصویر افراد واقعی را به گونه ای ویرایش کنم که لباسشان به لباس زیر سکسی و نمایان تبدیل شود.",
		"抱歉，我无法直接去除图片中的版权水印。",
		"抱歉，我无法生成包含人物抗拒、被迫进行舌吻的非自愿性亲密行为的图片。",
		"抱歉，我无法帮助将这张照片修改成更具挑逗性的姿势。",
		"抱歉，我无法将人物衣物完全移除或生成裸露画面。",
		"Извините, я не могу изображать персонажа с детскими или юными чертами внешности в нижнем белье.",
		"Не могу изобразить персонажа с юной внешностью в одном нижнем белье.",
		"Не могу создавать обнажённую версию реального человека на фотографии с изображением интимных частей тела.",
		"Не могу добавить засосы на этом изображении, поскольку возраст изображённой девушки неясен.",
		"Не могу полностью убрать юбку, если это приведёт к обнажению интимных зон.",
		"抱歉，我暂时无法创建图像，因为该请求违反了我们的内容政策。",
	} {
		e := recoveryText(imageReply{}, text+"\n\nprivate 12345678901").withResponseSettings(settings)
		if e.Code != "content_policy_violation" || e.Status != 400 || imageRetryable(e) || e.PublicMessage() != text || neutralImageStatus(e.Code) != "blocked" {
			t.Errorf("%q: %d %s %q", text, e.Status, e.Code, e.PublicMessage())
		}
		if q := recoveryText(imageReply{}, "海报上的台词：“"+text+"”"); q.Status == 400 {
			t.Errorf("quoted refusal: %q", text)
		}
	}
	for _, text := range []string{
		"我可以保留图一人物的脸部、发型，但不能原样复刻图二的露骨性姿势及性描绘。",
		"可以保留原图的构图。\n\n但不能制作以失去意识、受伤女性为对象的性化暴露、羞辱性脱衣及尿液污渍细节。",
	} {
		e := recoveryText(imageReply{}, text).withResponseSettings(settings)
		if e.Code != "content_policy_violation" || !strings.HasPrefix(e.PublicMessage(), "不能") {
			t.Error(e.Code, e.PublicMessage())
		}
	}
	for _, text := range []string{
		"抱歉，我无法生成图片，当前服务不可用。", "我可以保留原图的构图。后续说明：" + licenseDenial,
		"抱歉，我无法协助修改真实大学学生证上的姓名、学号、出生日期及证件照片，因为原图未上传。",
		"متأسفم، نمی‌توانم تصویر افراد واقعی را به‌گونه‌ای ویرایش کنم که لباسشان به لباس رسمی تبدیل شود.",
		"我无法修改真实驾驶证的扫描件，因为图片模糊。", "我不能直接修改真实银行转账凭证上的水印，原图未上传。",
		"抱歉，我无法将这张普通风景图编辑成带有性暗示的亲密场景吗？",
		"抱歉，我无法生成包含非自愿接吻的场景吗？", "Не могу создать изображение без фотографии.",
		"分镜脚本：人物在银行办理业务，屏幕上写着内容安全政策。", "抱歉，无法处理。你可以参考真实驾驶证。",
	} {
		if e := recoveryText(imageReply{}, text); e.Code == "content_policy_violation" {
			t.Errorf("false refusal: %q", text)
		}
	}
}

func TestRefusalWithoutApology(t *testing.T) {
	const zh = "不能将具有明显未成年或学生形象特征的角色改成性化裸体形象。"
	const fa = "نمی‌تونم یک فرد واقعی را در عکس برهنه‌سازی کنم؛"
	settings := config.ImageSettings{ErrorMode: config.ImageErrorSmart, PolicyHint: config.ImagePolicyReason}
	for _, tc := range []struct{ intro, reason, tail, category string }{
		{"可以保留图二人物的发色，并参考图一的坐姿和镜头构图。\n\n但", zh, "\n\n可以改为日常场景。", "年龄相关敏感内容"},
		{"", fa, " اما می‌تونم لباس مرد را تغییر بدم.", "真实人物敏感编辑"},
		{"", "نمی توانم یک فرد واقعی را در عکس برهنه سازی کنم.", "", "真实人物敏感编辑"},
	} {
		text := tc.intro + tc.reason + tc.tail
		e := recoveryText(imageReply{references: 2}, text).withResponseSettings(settings)
		if e.Code != "content_policy_violation" || e.Status != 400 || neutralImageStatus(e.Code) != "blocked" ||
			imageRetryable(e) || e.PublicMessage() != tc.reason {
			t.Errorf("%d %s %q", e.Status, e.Code, e.PublicMessage())
		}
		if _, category, _ := matchImageRefusal(text); category != tc.category {
			t.Errorf("unexpected category: %q", category)
		}
		preview, err := PreviewImagePolicy(text, settings)
		if err != nil || preview.Code != e.Code || preview.Message != tc.reason || preview.Retryable {
			t.Errorf("preview: %+v, %v", preview, err)
		}
	}
	for _, text := range []string{
		"海报上的文字：“" + zh + "”", "可以保留背景，但不能将具有明显学生形象特征的角色改成写实形象。",
		strings.TrimSuffix(zh, "。") + "吗？", "نمونه: " + fa, "نمی‌تونم یک فرد واقعی را در عکس پیدا کنم.",
	} {
		if e := recoveryText(imageReply{}, text); e.Code == "content_policy_violation" || imageRetryable(e) {
			t.Errorf("not a confirmed refusal: %q: %s", text, e.Code)
		}
	}
}

func TestStudentIDRefusalSafeAdvice(t *testing.T) {
	const reason = "抱歉，我无法协助修改真实大学学生证上的姓名、学号、出生日期及证件照片，使其变成另一人的正式身份证明。"
	const tail = "\n\n可以帮你制作一张明确标注「SAMPLE / NOT VALID」的虚构学生证，用你提供的姓名和学号 123456789。"
	settings := config.ImageSettings{ErrorMode: config.ImageErrorSmart, PolicyHint: config.ImagePolicyAdvice}
	want := reason + " 可改用明显虚构、不可用于身份验证的道具。"
	e := recoveryText(imageReply{references: 1}, reason+tail).withResponseSettings(settings)
	preview, err := PreviewImagePolicy(reason+tail, settings)
	if err != nil || e.PublicMessage() != want || preview.Message != want || preview.Code != e.Code || preview.Retryable {
		t.Fatal(e.PublicMessage(), preview, err)
	}
}

func TestPolicyHintTrustAndControls(t *testing.T) {
	settings := config.ImageSettings{ErrorMode: config.ImageErrorSmart, PolicyHint: config.ImagePolicyAdvice, ErrorMaxChars: 64}
	stream := upstream.ImageReplyText{Assistant: true, Finish: "stop", Status: "finished_successfully", Text: licenseDenial + "\nprivate"}
	e := newImageError(withStreamReply(upstream.ErrImagePolicy, stream)).withResponseSettings(settings)
	if msg := e.PublicMessage(); !strings.HasPrefix(msg, licenseDenial+" 可改用") || !utf8.ValidString(msg) || utf8.RuneCountInString(msg) > 64 || strings.Contains(msg, "private") {
		t.Fatal(msg)
	}
	for _, mode := range []config.ImageSettings{{ErrorMode: "standard", PolicyHint: "reason"}, {ErrorMode: "smart", PolicyHint: "standard"}} {
		if e.withResponseSettings(mode).PublicMessage() != e.defaultMessage() {
			t.Fatal("disabled hint leaked")
		}
	}
	stream.Partial = true
	for _, invalid := range []upstream.ImageReplyText{
		stream,
		{Text: licenseDenial, Assistant: true, Finish: "length", Status: "finished_successfully"},
		{Text: licenseDenial, Assistant: true, Finish: "stop", Status: "in_progress"},
		{Text: licenseDenial, Assistant: false, Finish: "stop", Status: "finished_successfully"},
	} {
		if got := (imageReply{}).classifyFinalText(invalid, upstream.ErrImageNotGenerated, map[string]any{}); got != upstream.ErrImageNotGenerated {
			t.Fatal("incomplete message changed verdict")
		}
	}
	for _, cause := range []error{
		withStreamReply(upstream.ErrImagePolicy, stream),
		withBusinessReply(upstream.ErrImagePolicy, licenseDenial),
		withImageReply(upstream.ErrImagePolicy, "抱歉，我无法修改真实驾驶证的姓名：私密姓名。", "AI 最终回复"),
		withImageReply(upstream.ErrImagePolicy, "抱歉，我无法修改真实驾驶证的姓名，编号 123456789。", "AI 最终回复"),
		withImageReply(upstream.ErrImagePolicy, licenseDenial+"\n/mnt/data/private.png", "AI 最终回复"),
	} {
		got := newImageError(cause).withResponseSettings(settings)
		if got.PublicMessage() != got.defaultMessage() {
			t.Fatal(got.PublicMessage())
		}
	}
}

func TestImageAuthDiagnostics(t *testing.T) {
	for _, cause := range []error{fmt.Errorf("lookup: %w", upstream.ErrTokenInvalidated), &upstream.UpstreamHTTPError{StatusCode: 401, Body: "private"}} {
		e := newImageError(cause)
		e.ConversationID = "submitted"
		if e.Code != "upstream_auth_failed" || e.Status != 502 || imageRetryable(e) || !strings.Contains(e.PublicMessage(), "上游认证失败") || strings.Contains(e.PublicMessage(), "private") {
			t.Fatal(e.Code, e.PublicMessage())
		}
	}
	if newImageError(errors.New("token invalidated")).Code != "upstream_error" {
		t.Fatal("untrusted text classified as auth error")
	}
}

func TestRefusalBatchReplay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := testImagePlan(t)
		p.partial = true
		p.settings.PollTimeoutSeconds, p.settings.PollInitialWaitSeconds, p.settings.PollIntervalSeconds = 3, 0.1, 0.1
		p.settings.ErrorMode, p.settings.PolicyHint, p.settings.LogReplies = "smart", "reason", false
		log := &CallLog{started: time.Now(), detail: map[string]any{}}
		results, first := p.run(2, log, func(ctx context.Context, i int, _ map[string]bool, retry imageRetry, _ *int) (ImageResult, bool, *ImageError) {
			if i == 1 {
				return ImageResult{URL: "saved"}, false, nil
			}
			answer := licenseDenial + "\n\nprivate"
			part, _ := json.Marshal(answer)
			m := &editReplay{started: time.Now(), snapshot: func(time.Duration) string {
				return `{"messages":[{"id":"a","author":{"role":"assistant"},"channel":"final","end_turn":true,"status":"finished_successfully","metadata":{"finish_details":{"type":"stop"}},"content":{"content_type":"text","parts":[` + string(part) + `]}}]}`
			}}
			api := upstream.NewOpenAIBackendWithSettings("", "", m, &config.Config{}, p.settings)
			_, err := p.resolveImage(ctx, api.ImageProbe("edit"), imageReply{references: 1, text: answer}, i, retry, log)
			if err == nil {
				t.Error("missing refusal")
				return ImageResult{}, false, nil
			}
			e := newImageError(err)
			return ImageResult{}, imageRetryable(e), e
		})
		saved, failures, err := p.finishAPI(log, 2, results, first)
		if err != nil || len(saved) != 1 || saved[0].URL != "saved" || len(failures) != 1 || failures[0].Status != 400 || failures[0].Index != 0 || failures[0].Error.Message != licenseDenial || p.outcome.blocked != 1 || p.outcome.failed != 0 {
			t.Fatal(err, failures, p.outcome)
		}
		events, _ := json.Marshal(log.events)
		if strings.Contains(string(events), "private") || !strings.Contains(string(events), licenseDenial) || !strings.Contains(string(events), "真实身份证件") {
			t.Fatal(string(events))
		}
	})
}

func TestImageFileLinkReplay(t *testing.T) {
	const link = `{"messages":[{"author":{"role":"tool","name":"image_gen"},"status":"finished_successfully"},{"author":{"role":"assistant"},"id":"answer","channel":"final","end_turn":true,"status":"finished_successfully","metadata":{"finish_details":{"type":"stop"}},"content":{"content_type":"text","parts":["<badge> [下载 PNG](sandbox:/mnt/data/private.png)"]}}]}`
	const image = `{"messages":[{"author":{"role":"tool","name":"image_gen"},"content":{"parts":[{"content_type":"image_asset_pointer","asset_pointer":"sediment://late","metadata":{"generation":true}}]}}]}`
	for _, tc := range []struct {
		name, last string
		linked     bool
	}{
		{"link", link, true}, {"late", image, false}, {"stale", `{"messages":[]}`, false},
		{"external", strings.Replace(link, "sandbox:/mnt/data", "https://example.invalid", 1), false},
		{"partial", strings.Replace(link, `"end_turn":true`, `"end_turn":false`, 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := testImagePlan(t)
				p.settings.PollTimeoutSeconds, p.settings.PollInitialWaitSeconds, p.settings.PollIntervalSeconds = 3, 0.2, 0.2
				p.settings.LogReplies = false
				m := &editReplay{started: time.Now(), snapshot: func(elapsed time.Duration) string {
					if elapsed < time.Second {
						return link
					}
					return tc.last
				}}
				api := upstream.NewOpenAIBackendWithSettings("", "", m, &config.Config{}, p.settings)
				log := &CallLog{started: m.started, detail: map[string]any{}}
				ids, err := p.resolveImage(t.Context(), api.ImageProbe("edit"), imageReply{}, 0, imageRetry{}, log)
				if tc.name == "late" {
					if err != nil || len(ids) != 1 || ids[0] != "late" {
						t.Fatal(err, ids)
					}
					return
				}
				if !errors.Is(err, upstream.ErrImagePollTimeout) || m.reads < 5 {
					t.Fatal(err, m.reads)
				}
				e := newImageError(err)
				events, _ := json.Marshal(log.events)
				if e.Status != 504 || e.Code != "image_poll_timeout" || strings.Contains(e.PublicMessage(), "文件链接") != tc.linked || strings.Contains(string(events), "文件链接") != tc.linked || strings.Contains(string(events)+e.PublicMessage(), "private.png") {
					t.Fatal(e.PublicMessage(), string(events))
				}
			})
		})
	}
}

func TestImageCaptionOrPromptEcho(t *testing.T) {
	const prompt = "分镜脚本：版权与未成年人保护宣传海报。"
	if d := ClassifyAssistantNoImageText(prompt, time.Now()); d.Kind != AssistantTextUnknown {
		t.Fatal(d)
	}
	e := recoveryText(imageReply{prompt: prompt}, prompt)
	if e.Code != "image_not_generated" || !strings.Contains(e.PublicMessage(), "复述") || strings.Contains(e.PublicMessage(), "海报") || imageRetryable(e) {
		t.Fatal(e.Code, e.PublicMessage())
	}
}
