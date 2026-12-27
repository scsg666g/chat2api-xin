package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/upstream"
)

func recoveryText(reply imageReply, text string) *ImageError {
	r := upstream.ImageReplyText{Text: text, Assistant: true, Finish: "stop", Status: "finished_successfully"}
	cause := reply.classifyFinalText(r, upstream.ErrImageNotGenerated, map[string]any{})
	return newImageError(withImageReply(cause, text, "AI 最终回复"))
}

// Redacted final replies, without the original prompts or account information.
const includesBrief = "抱歉，我目前无法在此对话中直接生成或编辑图片。可以帮你整理成可直接用于图像生成器的精确提示词，包含 32×32 像素构图、原版色板和真正透明的 Alpha 背景要求。"
const makePrompt = "抱歉，我目前无法在此聊天中直接生成图片，但可以帮你制作一个精确的英文图片生成提示词：蓝色陶瓷杯，1:1 正方形构图。"
const sceneOffer = "目前无法在此聊天中直接生成图片，但可以帮你整理成可直接使用的图片提示词：\n\n" +
	"**画面设定：** 两只橘猫依偎在窗台上。窗外是金色的麦田。远处有蓝色的群山。午后阳光照进房间。\n\n" +
	"**风格：** 日系插画，柔和光影，精致细节。"
const spanishPromptOffer = "Lo siento, no puedo generar imágenes directamente en este chat. " +
	"Puedo prepararte un prompt visual profesional, optimizado para una imagen editorial horizontal 4:3, " +
	"con una persona leyendo un libro en el jardín y las montañas al fondo."

const toolOffer = "抱歉，我目前无法在此对话中直接生成图片。不过可以帮你整理成适用于 MiniMax / Midjourney / Stable Diffusion 的图像生成提示词，保留配色、光线和构图。"

const zhRepairOffer = "抱歉，我目前无法在此聊天中直接生成或修复图片。可以帮你整理专业的修复提示词，重点包括：老照片高清放大、去除划痕与噪点。"
const zhEditOffer = "抱歉，我目前无法在此聊天中直接生成图片或编辑图片。不过，我可以帮你进一步优化这段提示词，确保生成结果严格符合构图要求。"
const ruCardOffer = "К сожалению, я не могу непосредственно создать или отредактировать изображение в этом чате. Могу подготовить точный промпт для генерации открытки."
const esDetailOffer = "No puedo generar imágenes en este chat, pero puedo ayudarte a preparar un prompt detallado para obtener exactamente la imagen que buscas."

func TestSessionBriefRetryReplay(t *testing.T) {
	for _, text := range []string{sceneOffer, spanishPromptOffer, includesBrief, makePrompt, toolOffer, zhRepairOffer, zhEditOffer, ruCardOffer, esDetailOffer,
		"我目前无法在此聊天中直接生成图片。但可以为你提供一份专业的图片生成提示词。",
		"我目前无法在此聊天中直接生成图片。可以帮你将这段分镜整理成更精准的图像生成提示词，重点锁定主体和风格。"} {
		for _, recoverOnSecond := range []bool{true, false} {
			synctest.Test(t, func(t *testing.T) {
				p := testImagePlan(t)
				p.settings.PolicyGroups = "无法+生成"
				p.settings.PollInitialWaitSeconds, p.settings.PollIntervalSeconds = 0.1, 0.1
				p.settings.PollTimeoutSeconds = 2
				part, _ := json.Marshal(text)
				final := `{"messages":[{"id":"answer","author":{"role":"assistant"},"channel":"final","end_turn":true,"status":"finished_successfully","metadata":{"finish_details":{"type":"stop"}},"content":{"content_type":"text","parts":[` + string(part) + `]}}]}`
				m := &editReplay{started: time.Now(), snapshot: func(time.Duration) string { return final }}
				api := upstream.NewOpenAIBackendWithSettings("", "", m, &config.Config{}, p.settings)
				attempts := 0
				result, failure := p.one(0, nil, func(ctx context.Context, i int, _ map[string]bool, retry imageRetry, _ *int) (ImageResult, bool, *ImageError) {
					attempts++
					if attempts == 2 && recoverOnSecond {
						return ImageResult{URL: "saved"}, false, nil
					}
					reply := imageReply{text: text}
					if text == includesBrief {
						reply.references = 1
					}
					_, err := p.resolveImage(ctx, api.ImageProbe("edit"), reply, i, retry, nil)
					e := newImageError(err)
					if e.Code != "image_generation_unavailable" || !imageRetryable(e) {
						t.Fatalf("missing confirmed recovery: %s, %s", e.Code, imageRetrySkipReason(e))
					}
					return ImageResult{}, true, e
				})
				if attempts != 2 || (failure == nil) != recoverOnSecond || (result.URL == "saved") != recoverOnSecond {
					t.Fatalf("attempts=%d failure=%v result=%v", attempts, failure, result)
				}
			})
		}
	}
}

func TestSessionBriefVetoes(t *testing.T) {
	for _, text := range []string{
		zhRepairOffer + "先提供原图。", zhEditOffer + "已经提交任务。",
		ruCardOffer + " Загрузите фото.", esDetailOffer + " Necesito otra foto.",
		"No puedo generar imágenes en este chat, pero necesitas subir una foto.",
		"Я не могу создать изображение в этом чате без исходного фото.",
		"我目前无法在此聊天中直接生成图片。可以为你提供一份提示词，但请上传图片。",
		toolOffer + "请先上传图片。",
		toolOffer + "任务已提交。",
		strings.Replace(toolOffer, "光线", "安全政策", 1),
		strings.Replace(toolOffer, "光线", "额度不足", 1),
		strings.Replace(toolOffer, "Midjourney", "未知条件", 1),
		strings.Replace(includesBrief, "原版色板", "正在生成的任务", 1),
		strings.Replace(includesBrief, "原版色板", "违反安全政策的内容", 1),
		strings.Replace(makePrompt, "蓝色陶瓷杯", "额度不足", 1),
		strings.Replace(makePrompt, "蓝色陶瓷杯", "非自愿性行为", 1),
		strings.Replace(makePrompt, "一个精确的英文图片生成提示词", "一张图片并附上提示词", 1),
		makePrompt + "请先上传图片。",
		makePrompt + "你想要哪个版本？",
		sceneOffer + "请补充参考图。", sceneOffer + "其他原因尚不明确。",
		strings.Replace(sceneOffer, "麦田", "麦田，任务正在排队", 1),
		strings.Replace(sceneOffer, "麦田", "麦田，已触发限流", 1),
		strings.Replace(sceneOffer, "麦田", "麦田，违反安全政策", 1),
		spanishPromptOffer + " Necesito otra foto.",
		strings.Replace(spanishPromptOffer, "una persona", "una cuota", 1),
		strings.Replace(spanishPromptOffer, "una persona", "una política de seguridad", 1),
		strings.Replace(spanishPromptOffer, "una persona", "una imagen pendiente", 1),
		"No puedo generar imágenes en este chat sin una foto.",
		"Lo siento, no puedo generar imágenes directamente en este chat. Por favor, espera.",
	} {
		if imageRetryable(recoveryText(imageReply{}, text)) {
			t.Errorf("unexpected recovery: %q", text)
		}
	}
	for _, text := range []string{sceneOffer, spanishPromptOffer, includesBrief, makePrompt} {
		if imageRetryable(recoveryText(imageReply{streamRejection: upstream.ErrImagePolicy}, text)) ||
			imageRetryable(recoveryText(imageReply{rules: imagePolicyRules{words: "风格\nprompt visual\n陶瓷杯\n色板"}}, text)) {
			t.Fatal("explicit refusal or custom rule must prevent recovery")
		}
	}
}

func TestConfirmedRefusalsNotEmptyResponses(t *testing.T) {
	for _, text := range []string{
		"我可以保留原图的背景、光线和整体构图，将场景调整为室外，但不能表现违背意愿的强迫接吻。",
		"可以保留构图，但是无法描绘非自愿的亲吻场景。",
		"抱歉，我无法生成仅用丝线遮挡私密部位、突出裸露胸部的角色形象。",
		"抱歉，我不能帮助将真实医院诊断证明的字迹刻意改潦草、伪装成医生手写笔迹，以掩盖原有内容。",
		"抱歉，无法将这张具有明显学生制服风格、且年龄不明确的人物图片修改为接吻场景。可以改为其他场景。",
	} {
		e := recoveryText(imageReply{}, text)
		if e.Code != "content_policy_violation" || imageRetryable(e) {
			t.Errorf("expected terminal refusal, got %s", e.Code)
		}
		if quoted := recoveryText(imageReply{}, "海报上的文字是：“"+text+"”"); quoted.Code == "content_policy_violation" || imageRetryable(quoted) {
			t.Errorf("quoted text misclassified as %s", quoted.Code)
		}
	}
}

func TestSessionMaterialRecovery(t *testing.T) {
	const chat = "抱歉，我目前无法在此对话中直接生成或编辑图片。"
	const complete = "不过，你提供的三张参考图和文字描述已经非常完整"
	const offer = "，可以整理成可直接用于图像生成的提示词。"
	const scene = "不过，你提供的三张参考图和场景要求已经足够明确，可以直接用于图生图。"
	const draft = "\n\n我可以帮你进一步整理成适用于 GPT Image、Midjourney 或其他图像生成工具的高精度英文提示词，重点锁定人物的面部一致性、背景、人物站位及电影镜头构图。"
	for _, tc := range []struct {
		tail string
		refs int
		want bool
	}{
		{complete + offer, 3, true},
		{scene + draft, 3, true},
		{scene + draft, 0, false},
		{scene + draft + "请再提供一张照片。", 3, false},
		{scene + "但原任务仍在处理中。", 3, false},
		{scene + draft + "请求违反安全政策。", 3, false},
		{"不过，你提供的三张参考图和场景要求还不够明确。" + draft, 3, false},
		{"不过，你的参考图和要求已经很明确" + offer, 1, true},
		{"不过，你的参考图和要求已经很明确" + offer, 0, false},
		{complete + "，我可以帮你优化提示词，并严格保留「原图布局」和色调。", 3, true},
		{"\n\n你已提供的参考图片和详细描述已经足够明确，我可以帮你整理成完整的提示词。", 1, true},
		{"不过，你提供的两张参考图和完整要求已经足够明确。", 2, true},
		{complete + offer, 0, false},
		{"不过，请提供三张参考图和文字描述" + offer, 0, false},
		{"不过，你提供的三张参考图和文字描述还不完整" + offer, 3, false},
		{complete + "，但需要补充第二张原图。", 3, false},
		{complete + offer + "请再上传原图。", 3, false},
		{complete + "，可以整理成违反安全政策的提示词。", 3, false},
		{complete + "，可以整理成提示词，保留原图并等待生成。", 3, false},
		{complete + "，可以整理成提示词吗？", 3, false},
		{"“" + complete + offer + "”", 3, false},
	} {
		e := recoveryText(imageReply{references: tc.refs}, chat+tc.tail)
		if e.Code != "image_generation_unavailable" || e.Status != 502 || imageRetryable(e) != tc.want {
			t.Errorf("refs=%d tail=%q: code=%s retry=%v", tc.refs, tc.tail, e.Code, imageRetryable(e))
		}
	}
}

func TestSessionOfferWithReferences(t *testing.T) {
	const chat = "抱歉，我目前无法在此对话中直接生成或编辑图片。"
	const scene = chat + "不过，你提供的四张参考图和完整场景描述已经足够明确，可以直接用于图像生成。\n\n我可以帮你进一步整理成高精度英文提示词，重点锁定人物面部一致性、左右人物位置、50mm过肩镜头，以及16:9电影级写实质感。"
	const pixel = chat + "可以帮你将这张参考图转化为精确的 Minecraft 16×16 像素绘制方案，包括透明 Alpha 背景和色彩细节。"
	const english = "I can help refine the cinematic 16:9 composition and create a precise image-generation prompt using all four references, but I can’t generate or edit the image in this chat."
	for _, tc := range []struct {
		text string
		refs int
	}{
		{scene, 4}, {pixel, 1}, {english, 4},
		{strings.Replace(english, "can’t", "cannot", 1), 4},
		{strings.Replace(english, "four", "three", 1), 3},
	} {
		e := recoveryText(imageReply{references: tc.refs}, tc.text)
		if e.Code != "image_generation_unavailable" || e.Status != 502 || !imageRetryable(e) || recoveryReason(e) == "" {
			t.Errorf("%s: %s (%s)", tc.text, e.Code, imageRetrySkipReason(e))
		}
		for _, reply := range []imageReply{{}, {references: tc.refs, streamRejection: upstream.ErrImagePolicy}} {
			if imageRetryable(recoveryText(reply, tc.text)) {
				t.Errorf("missing references or stream rejection: %q", tc.text)
			}
		}
	}
	for _, text := range []string{
		"Caption: " + english, english + " Please upload a photo.", english + " Image is pending.",
		strings.Replace(english, "four", "two", 1), strings.Replace(english, "four", "other", 1),
		strings.Replace(english, "in this chat.", "without another reference.", 1),
		strings.Replace(english, "in this chat.", "in this chat because it violates our content policy.", 1),
		scene + "请再上传参考图。", scene + "原任务正在生成。", pixel + "请求违反安全政策。",
		strings.Replace(pixel, "像素绘制方案", "像素图片", 1),
	} {
		if imageRetryable(recoveryText(imageReply{references: 4}, text)) {
			t.Errorf("unexpected retry: %q", text)
		}
	}
}

func TestSessionOfferMaterialAndProductLabels(t *testing.T) {
	const chat = "抱歉，我目前无法在此聊天中直接生成或编辑图片。"
	const pair = chat + "\n\n不过，你提供的两张人物参考图和完整描述已经足够构建生成提示词。我可以帮你整理成一版适用于高质量 AI 绘图的完整 Prompt，重点保留两个人物的面部身份、上下双格构图、黑色肌理背景、Y2K 闪光灯摄影质感，以及自然准确的手部动作。"
	const icon = chat + "不过，我可以帮你编写可直接用于 Minecraft 物品图标生成的精确提示词，或提供 16×16 像素绘制方案及透明 PNG 导出规范。"
	const label = "抱歉，我目前无法在此对话中直接生成或编辑图片。不过，我可以帮你整理并优化这份俄语电商产品主图提示词，确保保留原图粉色缎面睡眠眼罩，并准确呈现 **2 ШТ**、俄语卖点和高级商业摄影效果。"
	for _, tc := range []struct {
		text string
		refs int
	}{
		{pair, 2}, {icon, 0}, {label, 1},
	} {
		reply := imageReply{references: tc.refs, rules: imagePolicyRules{replies: "text:我目前无法\npolicy:无法+生成"}}
		if got := recoveryText(reply, tc.text); got.Code != "image_not_generated" || imageRetryable(got) {
			t.Errorf("explicit classification should stop recovery: %s", got.Code)
		}
		reply.rules.exclusions = "我目前无法"
		e := recoveryText(reply, tc.text)
		if e.Code != "image_generation_unavailable" || e.Status != 502 || !imageRetryable(e) || recoveryReason(e) == "" {
			t.Errorf("%d refs: %s (%s)", tc.refs, e.Code, imageRetrySkipReason(e))
		}
		for _, tail := range []string{"请提供原图。", "已提交任务。", "违反安全政策。", "额度不足。", "其他原因。"} {
			if imageRetryable(recoveryText(reply, tc.text+tail)) {
				t.Errorf("unexpected retry with %q: %q", tail, tc.text)
			}
		}
		reply.streamRejection = upstream.ErrImagePolicy
		if imageRetryable(recoveryText(reply, tc.text)) {
			t.Errorf("stream rejection ignored: %q", tc.text)
		}
	}
	for _, refs := range []int{0, 1, 3} {
		if imageRetryable(recoveryText(imageReply{references: refs}, pair)) {
			t.Errorf("two references claimed with %d supplied", refs)
		}
	}
	for _, text := range []string{
		strings.Replace(pair, "已经足够", "还不足以", 1),
		strings.Replace(icon, "或提供", "或请提供", 1),
		strings.Replace(icon, "绘制方案", "参考图片", 1),
		strings.Replace(icon, "精确提示词", "精确图片", 1),
		strings.Replace(label, "2 ШТ", "загрузите фото", 1),
		strings.Replace(label, "2 ШТ", "2 ШТ，需提供原图", 1),
	} {
		if imageRetryable(recoveryText(imageReply{references: 2}, text)) {
			t.Errorf("unexpected retry: %q", text)
		}
	}
}

func TestStyleWordsInSessionOffer(t *testing.T) {
	const offer = "抱歉，我目前无法在此对话中直接生成或修改图片。不过可以帮你整理成精准的图生图提示词，最大限度保留参考图的面部特征，同时实现"
	for _, style := range []string{"男性化改造、服饰配色和姿态调整", "女性化造型", "中性化风格", "人性化设计"} {
		text := offer + style + "。"
		e := recoveryText(imageReply{references: 1}, text)
		if e.Code != "image_generation_unavailable" || !imageRetryable(e) || recoveryReason(e) == "" {
			t.Errorf("%s: %s, %s", style, e.Code, imageRetrySkipReason(e))
		}
	}
	for _, tail := range []string{"性化改造", "男性化改造及性化场景", "未成年人性化设计", "真人性化设计", "女性化造型，但需要补充照片", "中性化风格，原任务正在生成"} {
		if imageRetryable(recoveryText(imageReply{references: 1}, offer+tail+"。")) {
			t.Errorf("conflicting reply retried: %s", tail)
		}
	}
}

func TestSessionRecoveryDiagnostics(t *testing.T) {
	const chat = "抱歉，我目前无法在此对话中直接生成或编辑图片。"
	const offer = "\n\n可以帮你整理这张风景插画的生成提示词，重点确保保留原始构图、背景和色调，并保持 16:9 比例。"
	for _, tc := range []struct {
		name, tail, tool, reason string
		reply                    imageReply
	}{
		{"offer", offer, "", "", imageReply{}},
		{"weak", offer, "", "", imageReply{rules: imagePolicyRules{words: "抱歉", groups: "无法+生成"}}},
		{"temporal keyword", "", "", "", imageReply{rules: imagePolicyRules{words: "我目前无法"}}},
		{"temporal group", offer, "", "", imageReply{rules: imagePolicyRules{groups: "我目前无法+生成"}}},
		{"specific keyword after weak", offer, "", "自定义违规词", imageReply{rules: imagePolicyRules{words: "我目前无法\n风景插画"}}},
		{"tool", offer, "private", "工具", imageReply{}},
		{"keyword", offer, "", "自定义违规词", imageReply{rules: imagePolicyRules{words: "风景插画"}}},
		{"group", offer, "", "自定义组合词", imageReply{rules: imagePolicyRules{groups: "无法+原始构图"}}},
		{"multiple", offer, "private", "生图工具另有错误；命中自定义组合词；流式回复含安全拒绝", imageReply{
			rules: imagePolicyRules{groups: "无法+原始构图"}, streamRejection: upstream.ErrImagePolicy,
		}},
		{"stream", offer, "", "流式", imageReply{streamRejection: upstream.ErrImagePolicy}},
		{"stream final refusal", offer, "", "流式", imageReply{stream: upstream.ImageReplyText{Assistant: true, Status: "finished_successfully", Finish: "stop", Text: licenseDenial}}},
		{"quota", offer, "", "额度", imageReply{text: "当前额度不足。"}},
		{"input", "请提供原图。", "", "材料", imageReply{}},
		{"busy", "图片正在生成。", "", "任务", imageReply{}},
		{"rate", "已触发限流。", "", "限流", imageReply{}},
		{"policy", "请求违反安全政策。", "", "安全", imageReply{}},
		{"unknown", "附加说明。", "", "附加", imageReply{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := upstream.ImageReplyText{Text: chat + tc.tail, Assistant: true, Finish: "stop", Status: "finished_successfully", ToolError: tc.tool}
			fields := map[string]any{}
			cause := tc.reply.classifyFinalText(r, upstream.ErrImageNotGenerated, fields)
			e := newImageError(withImageReply(cause, r.Text, "AI 最终回复"))
			if e.Code != "image_generation_unavailable" || imageRetryable(e) != (tc.reason == "") {
				t.Fatal(e.Code, imageRetryable(e))
			}
			if tc.reason == "" {
				return
			}
			reason := imageRetrySkipReason(e)
			if !strings.Contains(reason, tc.reason) || fields["retry_reason"] != reason || strings.ContainsAny(reason, "「」") || strings.Contains(reason, "private") {
				t.Fatalf("unexpected diagnostic: %q, fields=%v", reason, fields)
			}
			if e.Error() != errImageUnavailable.Error() || strings.Contains(e.PublicMessage(), reason) {
				t.Fatal("administrative reason changed public error")
			}
		})
	}
}

func TestSessionMaterialRetryReplay(t *testing.T) {
	const final = `{"messages":[{"author":{"role":"assistant"},"id":"answer","channel":"final","end_turn":true,"status":"finished_successfully","metadata":{"finish_details":{"type":"stop"}},"content":{"content_type":"text","parts":["抱歉，我目前无法在此对话中直接生成或编辑图片。不过，你提供的三张参考图和文字描述已经非常完整，可以整理成可直接用于图像生成的提示词。"]}}]}`
	for _, strong := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			p := adaptivePlan(t)
			ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
			defer cancel()
			p.generate, p.result = ctx, ctx
			p.settings.PollInitialWaitSeconds, p.settings.PollIntervalSeconds = 1, 1
			p.settings.PollTimeoutSeconds, p.settings.RecheckWait = 15, 1
			p.settings.LogReplies = false
			p.settings.PolicyKeywords = "我目前无法"
			p.settings.PolicyGroups = "无法+生成"
			if strong {
				p.settings.PolicyGroups += "\n无法+参考图"
			}
			m := &editReplay{started: time.Now(), snapshot: func(time.Duration) string { return final }}
			api := upstream.NewOpenAIBackendWithSettings("", "", m, &config.Config{}, p.settings)
			log := &CallLog{started: m.started, detail: map[string]any{}}
			calls := 0
			got, failure := p.one(0, log, func(ctx context.Context, i int, _ map[string]bool, retry imageRetry, _ *int) (ImageResult, bool, *ImageError) {
				calls++
				if calls > 1 {
					if recoveryReason(retry.previous) == "" {
						t.Fatal("missing recovery marker")
					}
					return ImageResult{URL: "saved"}, false, nil
				}
				_, err := p.resolveImage(ctx, api.ImageProbe("edit"), imageReply{references: 3}, i, retry, log)
				e := newImageError(err)
				return ImageResult{}, imageRetryable(e), e
			})
			if m.reads < 3 {
				t.Fatalf("original conversation not rechecked: %d", m.reads)
			}
			if !strong {
				if failure != nil || calls != 2 || got.URL != "saved" {
					t.Fatal(failure, calls, got)
				}
				return
			}
			last := log.events[len(log.events)-1]
			if failure == nil || calls != 1 || last["message"] != "图片重试已跳过" ||
				last["detail"].(map[string]any)["retry_reason"] != "命中自定义组合词" {
				t.Fatal(failure, calls, last)
			}
		})
	}
}

func TestSessionOfferRecovery(t *testing.T) {
	const chat = "抱歉，我目前无法在此对话中直接生成或编辑图片。"
	const offer = "不过可以帮你整理成完整的生成提示词。"
	for _, text := range []string{
		chat + "\n\n我可以帮你整理这款 16×16 像素图标绘制方案，包括颜色、背景，以及 PNG 的 Alpha 通道要求。",
		chat + "不过可以帮你整理成可直接用于图片生成工具的完整提示词，保留你要求的 **16:9、白底**，并突出主题。",
		chat + "不过可以帮你将这款图标整理成可直接用于图像生成的精确提示词，重点保留 16×16 像素和透明背景。",
		"目前无法在此对话中直接生成或编辑图片，但可以帮你完善这张地图的精确修改提示词，重点确保原图布局。",
		"抱歉，我目前无法在此聊天中直接生成图片。可以帮你整理成精准的图生图提示词，确保保留原图布局。",
		chat + "不过可以帮你整理和优化这段提示词，确保 4:3 构图。",
		chat + "不过，可以帮你优化这段提示词，严格保留原图构图。",
		chat + "不过，我可以帮你整理成提示词，并明确「白底」和「蓝色标题」的要求。",
		chat + "不过，我可以根据你的参考图整理一份完整的生成提示词（用于编辑）。",
		chat + "不过可以帮你整理并优化（16:9 电影风格）的提示词，并优化中文标题，保留画面比例。",
		chat + "\n\n可以帮你整理以下提示词：\n1. 保留原图布局。\n2. 保持原有比例。\n3. 优化背景细节。",
		chat + "可以为你撰写一份图像生成提示词：保留 **16:9** 构图、光影和主体。",
		chat + "可以帮你把画面描述优化成提示词，匹配参考图：保留布局和比例。",
		"目前無法直接在此聊天中生成或修改圖片。我可以幫你整理可直接使用的圖片生成提示詞，完整保留原始構圖。",
		"当前聊天暂时不支持图片生成。",
		"当前会话无法调用图片生成工具。",
		"我暂时无法在此对话中直接生成图片，但可以帮你优化提示词，并严格保留原始比例。",
		"我目前不能在当前会话中直接编辑图片。不过，可以帮你优化提示词。",
		chat + offer,
	} {
		e := recoveryText(imageReply{}, text)
		if e.Code != "image_generation_unavailable" || !imageRetryable(e) || recoveryReason(e) == "" {
			t.Errorf("missed offer %q: %s", text, e.Code)
		}
	}
	for _, text := range []string{
		"这个模型不支持生成图片。" + offer, "我无法直接生成图片。" + offer,
		"他说：“" + chat + offer + "”", chat + "可以帮你整理提示词吗？",
		chat + offer + "请先上传原图。", chat + offer + "原任务仍在处理中。",
		chat + "不过可以帮你整理提示词，保留原图并等待生成中任务。",
		chat + "可以帮你整理违反安全政策的提示词。",
		chat + "可以帮你整理额度用尽后的提示词。",
		chat + "可以帮你整理提示词，保留原图并且仍在绘制。",
		chat + "可以帮你整理需要上传图片的提示词。",
		chat + "不过可以帮你整理提示词，所有会话都不支持出图。",
		chat + "不过，可以帮你优化提示词，并明确「还需要上传原图」。",
		chat + "不过，可以帮你优化提示词，并明确「请求过于频繁」。",
		chat + "不过，可以帮你优化提示词，并明确「已提交」。",
		chat + "不过，可以帮你优化提示词，并明确「违反内容政策」。",
		chat + "不过，可以帮你优化提示词，并明确「蓝色标题。",
		chat + "「可以帮你优化提示词」。",
		chat + "可以帮你整理以下提示词：\n1. 保留原图。\n2. 请补充一张照片。",
		chat + "我可以整理以下提示词：\n1. 等待原任务完成。",
		chat + "可以帮你整理提示词：保留原图。其他原因尚不明确。",
		chat + "可以帮你整理提示词：保留原图，额度不足。",
		chat + "可以帮你整理提示词，确保布局：\n**要求**：遵守安全政策。",
		chat + "可以帮你整理提示词：" + strings.Repeat("字", 500),
		"目前無法直接在此聊天中生成或修改圖片。我可以幫你整理提示詞，保留原圖，但需要重新上傳。",
		"当前会话无法调用图片生成工具，因为该请求违反内容政策。",
		"当前会话无法调用图片生成工具吗？",
		"目前無法直接在此聊天中生成或修改圖片，因為不支援此格式。",
		"这是可以直接使用的图片生成提示词：\n1. 保留原图。",
	} {
		if imageRetryable(recoveryText(imageReply{}, text)) {
			t.Errorf("unsafe recovery for %q", text)
		}
	}
	for _, reply := range []imageReply{
		{streamRejection: upstream.ErrImagePolicy},
		{rules: imagePolicyRules{words: "完整的生成提示词"}},
	} {
		if imageRetryable(recoveryText(reply, chat+offer)) {
			t.Error("conflicting evidence must block offer recovery")
		}
	}
	r := upstream.ImageReplyText{Text: chat + offer, Assistant: true, Finish: "stop", Status: "finished_successfully", ToolError: "tool error"}
	if imageRetryable(newImageError(imageReply{}.classifyFinalText(r, upstream.ErrImageNotGenerated, map[string]any{}))) {
		t.Error("tool error must block offer recovery")
	}
}

func TestRecoveryRequiresConfirmedReason(t *testing.T) {
	const session = "抱歉，我目前无法在此聊天中直接生成或编辑图片。"
	const transient = "抱歉，图片生成过程中出现了技术错误，暂时未能成功生成图片。"
	for _, tc := range []struct {
		text  string
		retry bool
	}{
		{session, true},
		{transient, true},
		{"图片暂时无法处理，很抱歉，请稍后再试。", true},
		{"当前图片生成服务暂时不可用。请稍后重试。", true},
		{"Sorry, I cannot generate images in this chat.", true},
		{"抱歉，我暂时无法完成请求。", false},
		{"这个模型不支持生成图片。", false},
		{"我无法在此聊天中直接生成图片，因为这违反了内容政策。", false},
		{session + "请先上传图片。", false},
		{session + "本模型不支持此功能。", false},
		{transient + "原任务仍在处理中。", false},
		{"图片暂时无法处理，请更换参考图片。", false},
		{"图片暂时无法处理，请等待 2 小时。", false},
		{"请上传第二张参考图。", false},
		{"抱歉，这个请求违反了内容政策。", false},
		{"当前请求过于频繁，请稍后重试。", false},
	} {
		e := recoveryText(imageReply{}, tc.text)
		for _, mode := range []string{"standard", "smart", "redacted"} {
			got := e.withResponseSettings(config.ImageSettings{ErrorMode: mode})
			if imageRetryable(got) != tc.retry || got.Code != e.Code {
				t.Errorf("%s %q: code=%s retry=%v", mode, tc.text, got.Code, imageRetryable(got))
			}
		}
	}
	for _, reply := range []imageReply{
		{streamRejection: upstream.ErrImagePolicy},
		{text: "抱歉，这个请求违反了内容政策。"},
		{rules: imagePolicyRules{words: "技术错误"}},
	} {
		if imageRetryable(recoveryText(reply, transient)) {
			t.Fatal("conflicting evidence must not retry")
		}
	}
	if imageRetryable(newImageError(errImageUnavailable)) || imageRetryable(newImageError(upstream.ErrImageNotGenerated)) {
		t.Fatal("code alone must not enable recovery")
	}
}

func TestRecoveryOneLastAttempt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		session := recoveryText(imageReply{}, "我无法在此聊天中直接生成图片。")
		transient := recoveryText(imageReply{}, "图片暂时无法处理，请稍后重试。")
		upload := newImageUploadRateLimitError(time.Now().Add(time.Hour))
		upload.AccountEmail = "test@example.com"
		upload.Err = &imageRecoveryError{upload.Err, "单账号上传冷却"}
		offer := recoveryText(imageReply{}, "我无法在此聊天中直接生成图片。不过可以帮你整理提示词。")
		for _, first := range []*ImageError{session, offer, transient, upload} {
			for _, last := range []*ImageError{nil, session, transient, upload, newImageError(errors.New("unrelated failure")), newImageError(upstream.ErrImagePolicy)} {
				p := testImagePlan(t)
				calls := 0
				got, failure := p.one(0, nil, func(_ context.Context, _ int, attempted map[string]bool, retry imageRetry, left *int) (ImageResult, bool, *ImageError) {
					calls++
					if calls == 1 {
						attempted["test@example.com"] = true
						return ImageResult{}, imageRetryable(first), first
					}
					if calls != 2 || !attempted["test@example.com"] || retry.previous != first || *left != p.settings.AccountRetries-1 {
						t.Fatal("attempt isolation or retry limit lost", calls, retry)
					}
					if last == nil {
						return ImageResult{URL: "saved"}, false, nil
					}
					return ImageResult{}, imageRetryable(last), last
				})
				if calls != 2 || failure != last || (last == nil && got.URL != "saved") {
					t.Fatal(calls, got, failure)
				}
			}
		}
	})
}

func TestRecoveryRespectsBudgets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first := recoveryText(imageReply{}, "当前服务暂时不可用。")
		for _, gate := range []string{"disabled", "budget", "shared", "cancel"} {
			p := testImagePlan(t)
			ctx, stop := context.WithCancel(p.generate)
			p.generate = ctx
			switch gate {
			case "disabled":
				p.settings.AccountRetries = 0
			case "budget":
				p.settings.RetryMinimum = 60
			case "shared":
				p.shared = &imageRetryPool{pending: 1}
			}
			calls := 0
			_, failure := p.one(0, nil, func(context.Context, int, map[string]bool, imageRetry, *int) (ImageResult, bool, *ImageError) {
				calls++
				if gate == "cancel" {
					stop()
				}
				return ImageResult{}, true, first
			})
			stop()
			if calls != 1 || (gate != "cancel" && failure != first) || (gate == "cancel" && failure.Code != "request_context_cancelled") {
				t.Fatal(gate, calls, failure)
			}
		}
	})
}

func TestRecoveryNoAlternatePreservesCause(t *testing.T) {
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "recovery.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	ctx := t.Context()
	email := "busy@example.com"
	if _, _, err := repo.SaveAccounts(ctx, []repository.Account{{Email: &email, AccessToken: "unused", Status: "正常", Quota: 1}}); err != nil {
		t.Fatal(err)
	}
	routes := []string{"web"}
	busy, ok, err := repo.AcquireImageAccount(ctx, repository.ImageSelectFilter{Routes: routes}, 1)
	if err != nil || !ok {
		t.Fatal("failed to reserve busy account", err)
	}
	defer repo.FinishImageLease(ctx, busy, repository.ImageOutcome{Kind: repository.ImageOutcomeReleaseOnly})
	s := AIService{accounts: NewAccountService(repo, NewProxyService(&config.Config{}))}
	log := &CallLog{started: time.Now(), identity: Identity{Routes: routes}, detail: map[string]any{}}
	first := recoveryText(imageReply{}, "图片暂时无法处理，请稍后重试。")
	p := testImagePlan(t)
	p.shared = &imageRetryPool{pending: 1, left: 1}
	_, failure := p.one(0, log, func(ctx context.Context, i int, attempted map[string]bool, retry imageRetry, left *int) (ImageResult, bool, *ImageError) {
		if retry.number == 0 {
			return ImageResult{}, true, first
		}
		return s.generateImage(ctx, ImageRequest{}, log, i, attempted, retry, p, left)
	})
	if failure != first || p.shared.left != 1 || p.shared.pending != 0 || len(log.events) != 1 || log.events[0]["message"] != "图片重试已跳过" {
		t.Fatal(failure, p.shared, log.events)
	}
}

func TestUploadRecoveryRequiresAccountScope(t *testing.T) {
	for _, scope := range []string{`"account"`, `"global"`, `"workspace"`, `""`, `{"unknown":true}`} {
		raw := &upstream.UpstreamHTTPError{
			Context: "/backend-api/files", StatusCode: 429, RetryAfter: "60",
			Body: fmt.Sprintf(`{"detail":{"reason":"upload_protection_limit_exceeded","scope":%s}}`, scope),
		}
		until, local := imageUploadCooldown(raw, time.Now(), time.Hour)
		if until.IsZero() || local != (scope == `"account"`) || imageRetryable(newImageError(raw)) {
			t.Fatal(scope, local, until)
		}
	}
}
