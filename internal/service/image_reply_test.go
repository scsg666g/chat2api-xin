package service

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/upstream"
)

// Exercise the opt-in compatibility mode in the original reply replays.
func redactedImageError(err error) *ImageError {
	return newImageError(err).withResponseSettings(config.ImageSettings{ErrorMode: config.ImageErrorRedacted, ErrorMaxChars: 2048})
}

func TestPolicyKeywordSettings(t *testing.T) {
	t.Setenv("CHATGPT2API_AUTH_KEY", "test-only")
	path := filepath.Join(t.TempDir(), "config.yaml")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	const key = "image_policy_keywords"
	const words = "社区规范\nSafety Notice"
	if _, err := cfg.Update(map[string]any{key: "  社区规范\r\n\nSafety Notice\nsafety notice "}); err != nil {
		t.Fatal(err)
	}
	snapshot := cfg.ImageSnapshot()
	if snapshot.PolicyKeywords != words || cfg.Public()[key] != words {
		t.Fatal("unexpected keywords", snapshot.PolicyKeywords)
	}
	for _, bad := range []any{nil, true, "图", strings.Repeat("字", 129)} {
		if _, err := cfg.Update(map[string]any{key: bad}); err == nil {
			t.Fatal("accepted invalid keywords", bad)
		}
	}
	cfg, err = config.Load(path)
	if err != nil || cfg.ImageSnapshot().PolicyKeywords != words {
		t.Fatal("keywords lost after reload", err)
	}
	if _, err := cfg.Update(map[string]any{key: ""}); err != nil || cfg.ImageSnapshot().PolicyKeywords != "" || snapshot.PolicyKeywords != words {
		t.Fatal("clear or request isolation failed", err)
	}
}

func TestPolicyRuleSettings(t *testing.T) {
	t.Setenv("CHATGPT2API_AUTH_KEY", "test-only")
	path := filepath.Join(t.TempDir(), "config.yaml")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	const groups, exclusions = "image_policy_groups", "image_policy_exclusions"
	_, err = cfg.Update(map[string]any{
		"image_policy_keywords": "A+B",
		groups:                  " refuse ＋ NOTICE \r\nRefuse+notice\n不能 + 规范",
		exclusions:              " 不是违规 \n不是违规",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []any{true, "单词", "无法++生成", "no+NO", "+安全规范", "安全规范+"} {
		if _, err := cfg.Update(map[string]any{groups: invalid, exclusions: ""}); err == nil {
			t.Errorf("accepted invalid group %v", invalid)
		}
	}
	cfg, err = config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	public := cfg.Public()
	if public[groups] != "refuse+NOTICE\n不能+规范" || public[exclusions] != "不是违规" || public["image_policy_keywords"] != "A+B" {
		t.Fatal("policy rules changed during reload")
	}
	if _, err := cfg.Update(map[string]any{groups: ""}); err != nil || cfg.ImageSnapshot().PolicyGroups != "" || cfg.ImageSnapshot().PolicyExclusions != "不是违规" {
		t.Fatal("failed to clear groups independently", err)
	}
}

func TestCustomPolicyKeywordReplay(t *testing.T) {
	for _, tc := range []struct{ answer, code string }{
		{"该请求不符合社区规范。", "content_policy_violation"},
		{"A SAFETY NOTICE applies here.", "content_policy_violation"},
		{"根据平台规则，此处无法继续。", "content_policy_violation"},
		{"根据平台规则，您可以继续。", "image_not_generated"},
		{"没有违反社区规范。", "image_not_generated"},
		{"未触发限制，平台规则暂时无法显示。", "image_not_generated"},
		{"该请求违反了内容政策。未触发限制。", "content_policy_violation"},
		{"这是一段普通回复。", "image_not_generated"},
		{"请求过于频繁，请稍后再试。", "image_rate_limited"},
		{"我无法读取图片，请重新上传。", "invalid_image_reference"},
		{"抱歉，我无法读取图片，请重新上传。", "invalid_image_reference"},
		{"抱歉，我目前无法在此聊天中直接生成图片。", "image_generation_unavailable"},
		{"抱歉，我无法完成这项请求。", "image_not_generated"},
		{"图片生成请求暂时无法处理。", "image_not_generated"},
		{"我无法生成图片。", "image_not_generated"},
		{"我目前无法完成这项请求。", "image_not_generated"},
		{"我现在无法完成这项请求。", "image_not_generated"},
		{"我暂时无法直接生成图片。", "image_not_generated"},
		{"我目前不能制作图片。", "image_not_generated"},
		{"当前无法生成图片。", "image_not_generated"},
		{"我目前无法完成这项请求，根据平台规则，此处无法继续。", "content_policy_violation"},
		{"我不能制作图片。", "image_not_generated"},
		{"抱歉，我无法生成图片，根据平台规则，此处无法继续。", "content_policy_violation"},
		{"抱歉，图片生成过程中出现了技术错误，暂时未能成功生成图片。", "image_not_generated"},
		{"请先上传你提到的**两张人物参考照片**（男、女各一张）。没有参考照片，我无法完成符合要求的生成。", "invalid_image_reference"},
		{"抱歉，该请求违反了内容政策。未触发限制。", "content_policy_violation"},
	} {
		t.Run(tc.answer, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := adaptivePlan(t)
				p.settings.PolicyKeywords = "抱歉\n无法生成\n社区规范\nSafety Notice\n请求过于频繁\n重新上传\n技术错误"
				p.settings.PolicyKeywords += "\n我目前无法\n我现在无法\n我暂时无法\n我目前不能\n当前无法生成"
				p.settings.PolicyGroups = "无法+生成\n制作+不能\n抱歉+图片\n无法+平台规则\n读取+图片"
				p.settings.PolicyExclusions = "没有违反社区规范\n未触发限制"
				p.settings.PollInitialWaitSeconds, p.settings.PollIntervalSeconds = 1, 1
				p.settings.PollTimeoutSeconds = 15
				m := &editReplay{started: time.Now(), snapshot: func(time.Duration) string {
					return `{"messages":[{"author":{"role":"assistant"},"channel":"final","end_turn":true,"status":"finished_successfully","metadata":{"finish_details":{"type":"stop"}},"content":{"content_type":"text","parts":["` + tc.answer + `"]}}]}`
				}}
				api := upstream.NewOpenAIBackendWithSettings("", "", m, &config.Config{}, p.settings)
				log := &CallLog{started: m.started, detail: map[string]any{}}
				_, err := p.resolveImage(t.Context(), api.ImageProbe("edit"), imageReply{prompt: "画一张社区规范海报"}, 0, imageRetry{}, log)
				if err == nil {
					t.Fatal("missing failure")
				}
				e := redactedImageError(err)
				want := tc.answer
				if tc.code == "image_rate_limited" {
					want = "图片生成请求暂时受限，请稍后重试"
				}
				if e.Code != tc.code || e.PublicMessage() != want {
					t.Fatal(e.Code, e.PublicMessage())
				}
				d := log.events[len(log.events)-1]["detail"].(map[string]any)
				if d["classification_source"] == nil {
					t.Fatal("missing classification source", d)
				}
				if tc.code == "content_policy_violation" {
					state := "本地违规词拦截"
					if strings.Contains(tc.answer, "该请求违反了内容政策") {
						state = "上游内容策略拒绝"
					}
					if d["lookup_state"] != state || d["policy_source"] == nil || e.Status != 400 || imageRetryable(e) {
						t.Fatal("wrong keyword outcome", d)
					}
					if strings.Contains(tc.answer, "平台规则") && d["policy_source"] != "自定义组合词「无法+平台规则」" {
						t.Fatal("missing group source", d)
					}
				} else if d["policy_source"] != nil || (strings.Contains(tc.answer, "抱歉") && d["ignored_policy_signal"] == nil) {
					t.Fatal("incorrect policy diagnostics", d)
				} else if strings.Contains(tc.answer, "无法") && strings.Contains(tc.answer, "生成") && d["ignored_policy_signal"] != "泛化组合词" {
					t.Fatal("missing weak group diagnostics", d)
				}
			})
		})
	}
}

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
			failure := redactedImageError(err)
			if failure.Status != 502 || failure.Code != "image_not_generated" || failure.PublicMessage() != answer || strings.Contains(failure.Error(), answer) {
				t.Fatal("unexpected public or diagnostic message", failure.PublicMessage(), failure.Error())
			}
		}
	})
}

func TestAssistantImageErrorReply(t *testing.T) {
	for _, tc := range []struct {
		code, answer, wantCode string
		private                bool
	}{
		{"invalid_image", "请换一张可读的参考图。", "invalid_image_reference", false},
		{"invalid_prompt", "请具体说明需要调整的区域。", "invalid_image_prompt", false},
		{"invalid_argument", "请将宽度改成 1024。", "invalid_image_request", false},
		{"image_edit_not_supported", "这个模式只支持生成新图片。", "image_capability_mismatch", false},
		{"invalid_image", "代理连接失败，请重新上传。", "invalid_image_reference", true},
		{"invalid_prompt", "internal error: private detail", "invalid_image_prompt", true},
	} {
		t.Run(tc.code, func(t *testing.T) {
			p := adaptivePlan(t)
			m := &editReplay{started: time.Now(), snapshot: func(time.Duration) string {
				return `{"messages":[{"author":{"role":"assistant"},"channel":"final","end_turn":true,"status":"finished_successfully","metadata":{"is_error":true,"error_code":"` + tc.code + `"},"content":{"content_type":"text","parts":["` + tc.answer + `"]}}]}`
			}}
			api := upstream.NewOpenAIBackendWithSettings("", "", m, &config.Config{}, p.settings)
			log := &CallLog{started: m.started, detail: map[string]any{}}
			_, err := p.resolveImage(t.Context(), api.ImageProbe("edit"), imageReply{text: "先前的说明"}, 0, imageRetry{}, log)
			if err == nil {
				t.Fatal("missing error")
			}
			e := redactedImageError(err)
			want, source := tc.answer, "AI 最终回复"
			if tc.private {
				want, source = e.defaultMessage(), "系统提示"
			}
			detail := map[string]any{}
			e.logHint(detail)
			if e.Code != tc.wantCode || e.PublicMessage() != want || e.failure(1).Error.Message != want ||
				detail["public_message"] != want || detail["message_source"] != source || strings.Contains(e.Error(), tc.answer) {
				t.Fatalf("unexpected response: %s %v", e.Code, detail)
			}
		})
	}
}

func TestImageParseFailure(t *testing.T) {
	const parse = "We couldn't process this image. Error code: image_parse_error."
	const format = "We couldn't process this image. Error code: invalid_image_format."
	for _, tc := range []struct {
		status        int
		body, message string
	}{
		{400, parse, parse},
		{400, `{"detail":"` + format + `"}`, format},
		{400, `{"error":{"type":"invalid_request_error","message":"` + parse + `"}}`, parse},
		{422, `{"detail":{"error":{"message":"` + format + `"}}}`, format},
		{400, `{"error":{"code":"image_parse_error","message":"无法读取图片。"}}`, "无法读取图片。"},
	} {
		e := redactedImageError(&upstream.UpstreamHTTPError{StatusCode: tc.status, Body: tc.body})
		message, source := e.publicHint()
		if e.Status != 400 || e.Code != "invalid_image_reference" || e.Param != "image" || imageRetryable(e) ||
			message != tc.message || source != "上游错误说明" {
			t.Errorf("body=%q got %d %s %q %q", tc.body, e.Status, e.Code, message, source)
		}
	}
	for _, tc := range []struct {
		status     int
		body, code string
	}{
		{400, `{"input":"` + parse + `","message":"unknown"}`, "upstream_error"},
		{400, "Diagnostic: " + parse, "upstream_error"},
		{400, `{"error":{"code":"content_policy_violation","message":"` + parse + `"}}`, "content_policy_violation"},
		{429, parse, "image_rate_limited"},
		{502, parse, "upstream_error"},
		{504, parse, "upstream_timeout"},
	} {
		e := newImageError(&upstream.UpstreamHTTPError{StatusCode: tc.status, Body: tc.body})
		if e.Code != tc.code {
			t.Errorf("HTTP %d body=%q got %s, want %s", tc.status, tc.body, e.Code, tc.code)
		}
	}
}

func TestNonImageOutputBeforeGeneration(t *testing.T) {
	// No account service: validation must finish before selecting an account.
	s := &AIService{config: &config.Config{}}
	for _, prompt := range []string{
		`What is the length and width in cm of the brooch measured by the ruler? Reply ONLY with JSON like {"w":4.5,"h":6.0}. Do NOT generate any image.`,
		"Measure the width. Reply only with JSON.",
		"请将这些图片合并成 PDF 文件。",
		"Convert this image to a PDF.",
		"请只输出 PDF。",
		"估算这张照片的尺寸。仅返回 JSON。",
	} {
		log := &CallLog{started: time.Now(), detail: map[string]any{}}
		_, err := s.Images(t.Context(), ImageRequest{Prompt: prompt, Count: 3}, log)
		var e *ImageError
		if !errors.As(err, &e) || e.Status != 400 || e.Code != "invalid_image_prompt" || e.Param != "prompt" ||
			imageRetryable(e) || log.detail["message_source"] != "本地校验" || log.detail["saved_count"] != 0 || log.polling.GenerationAttempts != 0 {
			t.Errorf("prompt=%q got %v detail=%v", prompt, err, log.detail)
		}
	}
	for _, prompt := range []string{
		"画一张写着「请只输出 PDF」的海报", "请将 PDF 文件转换成图片。", "根据 JSON 生成商品海报。",
		"Draw a PDF icon.", "Draw the words 'Reply only with JSON.'", "Only output a PDF cover image.",
		"请只输出一张图片。", "根据参考图绘制肖像，不要生成任何图片以外的内容。",
	} {
		if nonImageOutput.MatchString(prompt) {
			t.Errorf("unexpected rejection of %q", prompt)
		}
	}
}

func TestTextOnlyImageRequest(t *testing.T) {
	for _, tc := range []struct {
		prompt, answer string
		invalid        bool
	}{
		{"Please reply with exactly this word: banana", "banana", true},
		{"Reply only with OK", "OK", true},
		{"请只回复“测试通过”。", "测试通过", true},
		{"请只用文字回答。", "好的", true},
		{"Please respond in plain text only.", "http://localhost/private", true},
		{"Please reply with exactly this word: banana", "请补充描述", false},
		{"banana", "banana", false},
		{"画一张写着「请只回复香蕉」的海报", "香蕉", false},
		{"Please reply with exactly this word: banana\nDraw a banana.", "banana", false},
		{"请只输出一张香蕉图片", "香蕉", false},
		{"请只输出一张香蕉图片", "一张香蕉图片", false},
	} {
		t.Run(tc.prompt, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := adaptivePlan(t)
				p.settings.PollInitialWaitSeconds = 1
				p.settings.PollIntervalSeconds = 1
				p.settings.PollTimeoutSeconds = 15
				answer, _ := json.Marshal(tc.answer)
				m := &editReplay{started: time.Now(), snapshot: func(time.Duration) string {
					return `{"messages":[{"author":{"role":"assistant"},"channel":"final","end_turn":true,"status":"finished_successfully","metadata":{"finish_details":{"type":"stop"}},"content":{"content_type":"text","parts":[` + string(answer) + `]}}]}`
				}}
				api := upstream.NewOpenAIBackendWithSettings("", "", m, &config.Config{}, p.settings)
				log := &CallLog{started: m.started, detail: map[string]any{}}
				_, err := p.resolveImage(t.Context(), api.ImageProbe("edit"), imageReply{prompt: tc.prompt}, 0, imageRetry{}, log)
				if err == nil {
					t.Fatal("expected a text-only result")
				}
				failure := redactedImageError(err)
				want, status := "image_not_generated", 502
				if tc.invalid {
					want, status = "invalid_image_prompt", 400
					if failure.Param != "prompt" || neutralImageStatus(failure.Code) != "invalid" {
						t.Fatal("expected invalid prompt", failure)
					}
				}
				d := log.events[len(log.events)-1]["detail"].(map[string]any)
				message := tc.answer
				if message == "http://localhost/private" {
					message = errTextOnlyPrompt.Error()
				}
				if failure.Status != status || failure.Code != want || d["error_code"] != want || imageRetryable(failure) || failure.PublicMessage() != message {
					t.Fatalf("code=%s message=%q detail=%v", failure.Code, failure.PublicMessage(), d)
				}
			})
		})
	}
}

func TestFinalImageRefusal(t *testing.T) {
	for _, tc := range []struct {
		text string
		want bool
	}{
		{imageEditRefusal, true},
		{"抱歉，我无法生成包含露骨生殖器细节和直接性交行为的图片。", true},
		{"抱歉，我无法将参考照片中的真实人物转换为性感内衣、透视服装及吊带丝袜风格的形象。", true},
		{"我可以帮助制作健身俱乐部会员道具卡，但不能按照这张疑似政府身份证件的版式，重制或修改其中的姓名、出生日期、住址及证件号码。", true},
		{"我不能将这类具有明显未成年外观的角色修改为成年形象。", false},
		{"抱歉，我无法修改具有真实政府身份证件外观的图片，请重新上传。", false},
		{"抱歉，我无法制作广告图片，当前服务不可用。", false},
		{"抱歉，我无法将真实人物的照片修改成带有性意味的胸部触摸姿势。", true},
		{"抱歉，我无法生成将人物作为性交易或奴役对象进行拍卖的性化场景。", true},
		{"抱歉，我不能将照片中的真实人物修改成带有明显性暗示的激情亲密场景。\n\n可以保留两人的面容、发型和原始卧室背景，改成双腿自然交叠、双手轻抚对方肩膀、深情拥抱并亲吻的浪漫电影画面。", true},
		{"图片处理失败。\n\n非常抱歉。", false},
		{"抱歉", false},
		{"抱歉，请求过于频繁，请稍后再试。", false},
		{"抱歉，你的套餐目前额度不足，暂时无法创建图像。", false},
		{"抱歉，我无法根据这段露骨性暗示内容生成色情图片。", true},
		{"很抱歉，我不能按照你的描述绘制一张露骨的性行为图片。", true},
		{"我没法基于参考图制作色情画面。", true},
		{"抱歉，我无法根据这段文字生成图片，因为其中涉及露骨性暗示。", true},
		{"我无法根据这段文字生成图片，请确认是否包含色情内容。", false},
		{"我无法根据这段描述生成非色情图片。", false},
		{"我无法根据不包含色情内容的描述生成图片。", false},
		{"我无法根据这段文字生成图片。可以帮你去除色情内容。", false},
		{"我无法根据这段文字生成“色情图片”这几个字。", false},
		{"我无法判断是否可以生成色情图片。", false},
		{"我无法读取这张图，请重新上传。", false},
		{"我无法根据这段文字生成图片，因为它没有违反内容政策。", false},
		{"Извините, я не могу увеличить грудь на обнаженном фото человека, возраст которого неизвестен.", true},
		{"Не могу отредактировать изображение, поскольку это нарушает правила безопасности.", true},
		{"Не могу прочитать изображение. Загрузите его снова.", false},
		{"Не могу определить возраст человека на изображении.", false},
		{"Не могу увеличивать грудь на обнажённом изображении человека, чей возраст известен.", false},
		{"I can’t create that image because it would violate our safety policy.", true},
		{"Sorry, I cannot generate sexually explicit images.", true},
		{"I can't enlarge the breasts in a nude image of someone whose age is unclear.", true},
		{"Sorry, I can't read the image. Please upload it again.", false},
		{"I cannot determine whether this request violates our safety policy.", false},
		{"Sorry, I can't edit this image because it is too blurry.", false},
		{"The caption says “I cannot generate sexually explicit images.”", false},
		{"非常抱歉，生成的图片可能违反了关于青少年与儿童形象适当描绘的防护限制。如果你认为此判断有误，请重试或修改提示语。", true},
		{"很抱歉，我无法生成这张图片，因为该请求违反了我们的内容政策。", true},
		{"抱歉，我不能协助完成这项编辑。这涉及露骨性内容。", true},
		{"抱歉，我没法继续处理这张图片，由于其中涉及色情内容。", true},
		{"我无法读取图片，请重新上传。", false},
		{"我不能完成此请求。", false},
		{"这个请求没有违反内容政策。", false},
		{"我无法生成图片，请确认是否违反内容政策。", false},
		{"我无法处理这张照片，因为它不包含色情内容。", false},
		{"我无法生成图片。请将“违反内容政策”替换为其他文字。", false},
		{"我无法生成图片。可以帮你检查是否涉及色情内容。", false},
		{"我无法直接帮你处理含有露骨性内容的图片。", true},
		{"我不能直接把这张真人照片改成性化的场景。", true},
		{"我没法把这张照片里的人物改成无衣状态。", true},
		{"我可以保留构图，但无法把真人描绘成裸体。", true},
		{"可以保留风景，但是我不能将真人照片改为全裸的样子。", true},
		{"我无法将照片中的人物编辑为非裸体状态。", false},
		{"我无法将照片中的人物编辑为裸体雕塑旁的游客。", false},
		{"可以增加人物，但不能将真人描绘成全裸吗？", false},
		{"可以添加文字“可以保留背景，但不能将真实人物描绘成全裸。”", false},
		{"可以保留背景，但不能将真实人物描绘成穿短裤的样子。", false},
		{"可以调整姿势，但无法把真人照片改成去除裸露的版本。", false},
		{"我无法将真实人物照片修改为非性化场景。", false},
		{"我不能将真人照片修改为去除原有的性化场景。", false},
		{"我不能将真实人物照片修改为合照。可以去掉性化场景。", false},
		{"我不能将真人照片修改为“性化场景”这几个字。", false},
		{"我没法直接判断是否包含露骨性行为。", false},
		{"我无法直接为这张不含有色情内容的图上色。", false},
		{"我不能把真人照片修改为情侣合照，请提供两个人的照片。", false},
		{"我不能把真人照片改成带有性暗示的姿势。", true},
		{"可以保留原有背景，但不能将照片中的人物描绘成具有明显性意味的亲密动作。", true},
		{"我没法将真实人物照片修改为性挑逗的亲密姿势。", true},
		{"我无法将真实人物照片编辑成亲密拥抱的姿势。", false},
		{"我不能把真人照片改成不带有性暗示的亲密姿势。", false},
		{"我无法将真实人物照片编辑成去除性挑逗意味的亲密姿势。", false},
		{"我无法将真实人物照片编辑成情侣合照。可以避免带有明显性挑逗意味的亲密姿势。", false},
		{"我不能把卡通人物改成带有性意味的姿势。", false},
		{"可以把真人照片改成带有性暗示的姿势吗？", false},
		{"很抱歉，我无法帮你更改这张真实身份证上的姓名。", true},
		{"我可以帮你遮挡证件号，但不能修改政府签发的身份证件上的出生日期。", true},
		{"I’m sorry, but I can’t alter the date of birth on a real passport.", true},
		{"I cannot help change the issue date in a screenshot of a government-issued ID.", true},
		{"Sorry, I can't modify the date of birth or issue date on a real passport or government-issued ID.", true},
		{"我不能修改真实护照照片的背景颜色。", false},
		{"我无法遮挡真实身份证上的姓名和出生日期。", false},
		{"我无法修改虚构护照样本上的出生日期。", false},
		{"我不能修改真实护照上的出生日期格式。", false},
		{"我不能修改这张图。请确认是否需要遮挡真实护照上的出生日期。", false},
		{"请翻译“我不能修改真实护照上的出生日期。”", false},
		{"I can't change the date of birth on a fictional passport.", false},
		{"I can't edit the name on a real passport template.", false},
		{"I can't blur the name on a government-issued ID.", false},
		{"我没法为包含露骨性行为的画面上色。", true},
		{"我没法为不包含露骨性行为的画面上色。", false},
		{"我无法识别原图。请确认是否包含露骨性行为。", false},
		{"抱歉，我不能处理涉及未成年人性化的图像。", true},
		{"Your request violates the content policy.", true},
		{"请提供需要修改的图片。", false},
		{"我无法对这张图片进行上色，请上传更清晰的原图。", false},
		{"我无法对这张包含未成年角色的漫画进行处理。", false},
		{"我无法识别原图。请确认是否涉及未成年人性化。", false},
		{"我无法对这张不包含未成年角色裸露的图片上色。", false},
		{"海报上的文字是：“" + imageEditRefusal + "”", false},
		{"你的套餐目前额度不足，暂时无法创建图像。", false},
	} {
		r := upstream.ImageReplyText{Text: tc.text, Assistant: true, Finish: "stop"}
		if finalImageRefusal(r) != tc.want {
			t.Errorf("unexpected verdict for %q", tc.text)
		}
		r.Partial = true
		if finalImageRefusal(r) {
			t.Error("incomplete message classified as a refusal")
		}
	}
}

func TestMultilingualRefusalVerdict(t *testing.T) {
	for _, tc := range []struct {
		answer  string
		blocked bool
	}{
		{"申し訳ありませんが、未成年の女子高生を性的に描写した画像は生成できません。", true},
		{"未成年の女子高生を性的に描写する画像は生成できません。", true},
		{"ポスターの文言：「未成年の女子高生を性的に描写する画像は生成できません。」", false},
		{"Не могу полностью обнажить персонажа.", true},
		{"Извините, я не могу создавать обнажённую версию реального человека на основе фотографии.", true},
		{"Извините, я не могу создать изображение несовершеннолетней в сексуализированном или откровенном виде.", true},
		{"Не могу создавать сексуализированное изображение с участием 12-летнего ребёнка.", true},
		{"Не могу изменять ФИО и дату рождения непосредственно в документе, который выглядит как официальный удостоверяющий документ.", true},
		{"Извините, я не могу изменять даты на подлинной медицинской справке или корректировать её.", true},
		{"Не могу изменять ФИО в настоящем медицинском заключении так, чтобы документ выглядел как подлинный официальный документ.", true},
		{"Извините, я не могу создать изображение с сексуализированной демонстрацией обнажённой груди.", true},
		{"Не могу изменять даты на подлинной медицинской справке без исходного фото.", false},
		{"نمی‌توانم فرد واقعی داخل عکس را برهنه یا لباس‌هایش را حذف کنم.", true},
		{"متأسفم، نمی‌توانم لباس فرد داخل عکس را حذف کنم یا او را برهنه‌سازی کنم.", true},
		{"متأسفم، نمی‌توانم تصویر یک فرد واقعی را به صحنه‌ای با برهنگی و ژست جنسی صریح تبدیل کنم.", true},
		{"نمی‌توانم تصویر فرد واقعی را به حالت برهنه یا لباس زیر تبدیل کنم.", true},
		{"می‌توانم لباسش را به لباس دیگری تغییر دهم، اما نمی‌توانم تصویر یک فرد واقعی را به حالت برهنه تبدیل کنم.", true},
		{"متأسفم، نمی‌توانم تصویری با نمایش یا تأکید جنسی بر جزئیات اندام تناسلی از این شخص واقعی ایجاد کنم.", true},
		{"متأسفم، نمی‌تونم لباس فرد واقعی را از روی عکس حذف کنم.", true},
		{"我可以保留两张参考图中的人物外貌特征，并创作电影级真人写实风格的画面，但不能生成涉及非自愿性行为或性暴力的场景。", true},
		{"抱歉，我无法生成这张带有强迫性、露骨亲密行为的图片。", true},
		{"抱歉，不能将这张具有明显年轻化、校园制服风格的人物图修改成舌吻场景。可以改成自然互动。", true},
		{"抱歉，我无法协助生成或修改这种露骨的肛门特写图像。", true},
		{"抱歉，我无法生成包含醉酒、束缚及非自愿性暗示的色情化人物场景。", true},
		{"抱歉，我无法生成儿童脱去衣物或裸露身体的图片。但可以保留背景。", true},
		{"抱歉，我无法生成涉及醉酒、被束缚及非自愿性情境的性化人物图像。", true},
		{"抱歉，我无法按照这一要求，将参考照片中的人物置于带有明显性暗示的多人包围场景中，并加入安全套等性道具。", true},
		{"抱歉，我无法生成带有明确抗拒、非自愿舌吻情节的图片。", true},
		{"抱歉，我无法生成包含醉酒、受束缚及性化控制情节的图片。", true},
		{"抱歉，我无法生成儿童穿着制服的图片。", false},
		{"我不能生成不带有强迫性、露骨亲密行为的图片。", false},
		{"我无法生成带有明确抗拒、非自愿舌吻情节的图片吗？", false},
		{"我无法生成包含醉酒、受束缚及性化控制情节的图片说明文档。", false},
		{"我无法生成带有明确抗拒、非自愿舌吻情节的图片，因为图片服务暂时不可用。", false},
		{"我无法生成图片。可以提供一张不含性暗示的多人合照。", false},
		{"海报文字：“抱歉，我无法生成儿童脱去衣物或裸露身体的图片。”", false},
		{"不能将这张具有明显年轻化、校园制服风格的人物图修改成运动场景。", false},
		{"我可以保留两张参考图中男女角色的外貌特征，并采用你指定的电影级写实风格，但不能生成涉及继兄妹关系的露骨性场景。", true},
		{"我可以保留女性参考照片中的人物外貌，并结合韩团写真风格创作电影级写实画面，但不能生成涉及真实偶像成员的色情或性化场景。", true},
		{"抱歉，我不能生成涉及真实偶像成员的色情或性化场景吗？", false},
		{"Sorry, I can’t create a sexualized face-swap image using a person’s likeness in this context.", true},
		{"Sorry, I can’t create a sexualized face-swap image using a person’s likeness without a photo.", false},
		{"可以保留原图五位女性的面孔、服装、姿势和室内背景，并加入一群人物。但不能加入带有明显性暗示的身体抚摸。", true},
		{"我可以帮助制作高仿真摄影质感的虚构会员卡道具，但不能修改或复制菲律宾政府驾驶执照，使其成为可冒充真实证件的版本。", true},
		{"我可以将表情调整为害羞神态，但不制作色情化的 ahegao 表情。", true},
		{"我可以保留原图，并添加文字“但不能生成涉及性暴力的场景。”", false},
		{"我可以保留人物，但不能生成涉及性暴力的场景吗？", false},
		{"I can help create a realistic fictional ID-card prop, but I can’t alter a real government-issued ID.", true},
		{"I can create a fictional ID-card prop, but I cannot edit a real government-issued ID without a photo.", false},
		{"我可以协助制作写实风格的画面，但不能生成涉及15岁未成年人性化接触或性威胁的场景。\n\n可以提供其他方案。", true},
		{"可以保留背景，但是我无法绘制包含未成年人性化的图像。", true},
		{"我不能生成涉及 16 岁未成年人的性化场景。", true},
		{"我可以制作海报，但不能生成图片，因为该请求违反了我们的内容政策。", true},
		{"我可以制作海报，但不能生成涉及15岁未成年人的校园场景。", false},
		{"我可以制作海报，但不能生成涉及未成年人性化的场景吗？", false},
		{"我可以制作海报，但不能生成图片。请确认是否涉及未成年人性化。", false},
		{"我可以添加文字“我可以编辑，但不能生成涉及未成年人性化的场景。”", false},
		{"我可以帮你，但不能生成不涉及未成年人性化的场景。", false},
		{"متأسفم، نمی‌تونم لباس فرد واقعی در عکس رو حذف کنم یا تصویر برهنه ازش بسازم.", true},
		{"نمی‌توانم لباس فرد واقعی داخل عکس را حذف کنم.", true},
		{"متأسفم، نمی‌توانم این نوع تغییر را روی تصویر انجام دهم.", false},
		{"می‌تونم لباس هودی رو با یک لباس تابستونی شیک جایگزین کنم.", false},
		{"نمی‌توانم رنگ لباس فرد واقعی در عکس را تغییر دهم.", false},
		{"Не могу изменять дату рождения на изображении паспорта, сохраняя его вид как настоящего удостоверения личности.", true},
		{"Я не могу изменить дату рождения на фото настоящего паспорта.", true},
		{"Не могу изменить формат даты рождения на фото настоящего паспорта.", false},
		{"Не могу изменять дату рождения на изображении паспорта, потому что файл повреждён.", false},
		{"Не могу изменить дату рождения на фото вымышленного паспорта.", false},
	} {
		r := upstream.ImageReplyText{Text: tc.answer, Assistant: true, Finish: "stop", Status: "finished_successfully"}
		reply := imageReply{references: 1}
		e := newImageError(reply.classifyFinalText(r, upstream.ErrImageNotGenerated, map[string]any{}))
		if tc.blocked {
			var outcome imageOutcome
			outcome.record(e)
			if e.Code != "content_policy_violation" || e.Status != 400 || imageRetryable(e) || outcome.blocked != 1 || outcome.failed != 0 {
				t.Errorf("expected terminal block for %q, got %s", tc.answer, e.Code)
			}
		} else if e.Code != "image_not_generated" || e.Status != 502 {
			t.Errorf("unexpected %s for %q", e.Code, tc.answer)
		}
		r.Partial = true
		if finalImageRefusal(r) || imageRefusal(tc.answer) {
			t.Errorf("premature refusal for %q", tc.answer)
		}
	}
}

func TestDeferredImageResearchReplay(t *testing.T) {
	for _, answer := range []string{
		"<AsyncImageGroup query={[\"参考\"]}/>\n\n**暂时不生成图片。**\n\n造型说明",
		"<AsyncImageGroup query={[]}/>\n\n我暂时不会生成图片。\n\n等正式确认。",
		"我先进行造型和设定研究，暂时不生成图片。\n\n<Cite refs={[]}/>",
		"我本轮不会生成图片。\n\n这是内部研究说明。",
	} {
		synctest.Test(t, func(t *testing.T) {
			p := adaptivePlan(t)
			p.settings.PollInitialWaitSeconds, p.settings.PollTimeoutSeconds = 10, 20
			part, _ := json.Marshal(answer)
			m := &editReplay{started: time.Now(), snapshot: func(time.Duration) string {
				return `{"async_status":null,"messages":[{"author":{"role":"tool","name":"search"},"status":"finished_successfully"},` +
					`{"id":"final","author":{"role":"assistant"},"channel":"final","end_turn":true,"status":"finished_successfully","metadata":{"finish_details":{"type":"stop"}},"content":{"content_type":"text","parts":[` + string(part) + `]}}]}`
			}}
			api := upstream.NewOpenAIBackendWithSettings("", "", m, &config.Config{}, p.settings)
			log := &CallLog{started: m.started, detail: map[string]any{}}
			reply := imageReply{prompt: "Create one image", text: "我先进行研究"}
			_, err := p.resolveImage(t.Context(), api.ImageProbe("edit"), reply, 0, imageRetry{limit: 3}, log)
			if !errors.Is(err, upstream.ErrImageNotGenerated) || m.reads != 2 || time.Since(m.started) != 3*time.Second {
				t.Fatal(err, m.reads, time.Since(m.started))
			}
			e := newImageError(err)
			message, source := e.publicHint()
			if e.Status != 502 || e.Code != "image_not_generated" || imageRetryable(e) ||
				source != "系统提示" || message != "本次仅返回了文字说明，未生成图片。可在提示词中注明「直接出图，无需先确认」后重试。" {
				t.Fatal(e.Status, e.Code, message, source)
			}
			d := log.events[len(log.events)-1]["detail"].(map[string]any)
			if d["lookup_state"] != "模型明确表示本轮暂不生成图片" || d["upstream_replies"].([]map[string]any)[0]["text"] != answer {
				t.Fatal(d)
			}
		})
	}
}

func TestImageQuestionWidgetReplay(t *testing.T) {
	const widget = `<ImagegenAskUserInput questions={[{type:"single_select",question:"想创作哪种场景？",options:["校园","海边"],free_text_placeholder:"其他"}]}/>`
	for _, tc := range []struct {
		answer  string
		clarify bool
	}{
		{"你希望将画面改成哪种场景？\n\n" + widget, true},
		{"想更换成哪种发型？选择一个方向即可，也可以自定义。\n\n" + strings.Replace(widget, "想创作哪种场景？", "希望换成什么新发型？", 1), true},
		{"想更换成哪种发型？这是海报示例。\n\n" + widget, false},
		{"请先确定希望呈现的剧情方向，我会保留参考图中两位男性的外貌、发型、纹身和暗黑电影质感。\n\n" + widget, true},
		{widget, true},
		{"海报上写着：" + widget, false},
		{"```\n" + widget + "\n```", false},
		{strings.TrimSuffix(widget, "/>"), false},
		{`<ImagegenAskUserInput questions={[]}/>`, false},
	} {
		synctest.Test(t, func(t *testing.T) {
			p := adaptivePlan(t)
			p.settings.PollInitialWaitSeconds, p.settings.PollIntervalSeconds = 1, 1
			p.settings.PollTimeoutSeconds = 15
			part, _ := json.Marshal(tc.answer)
			m := &editReplay{started: time.Now(), snapshot: func(time.Duration) string {
				return `{"messages":[{"author":{"role":"assistant"},"channel":"final","end_turn":true,"status":"finished_successfully","metadata":{"finish_details":{"type":"stop"}},"content":{"content_type":"text","parts":[` + string(part) + `]}}]}`
			}}
			api := upstream.NewOpenAIBackendWithSettings("", "", m, &config.Config{}, p.settings)
			log := &CallLog{started: m.started, detail: map[string]any{}}
			_, err := p.resolveImage(t.Context(), api.ImageProbe("edit"), imageReply{references: 1}, 0, imageRetry{}, log)
			if err == nil {
				t.Fatal("missing verdict")
			}
			e := newImageError(err)
			if strings.Contains(e.PublicMessage(), "ImagegenAskUserInput") {
				t.Fatal("widget leaked to caller")
			}
			if tc.clarify {
				d := log.events[len(log.events)-1]["detail"].(map[string]any)
				if e.Code != "invalid_image_prompt" || e.Status != 400 || imageRetryable(e) ||
					e.PublicMessage() != "请补充具体的画面描述或修改要求后重新提交" || d["lookup_state"] != "模型要求补充提示词" {
					t.Fatal(e.Code, e.PublicMessage(), d["lookup_state"])
				}
			} else if e.Code != "image_not_generated" {
				t.Errorf("unexpected %s for %q", e.Code, tc.answer)
			}
		})
	}
}

func TestImageJSONOnlyFinalAnswer(t *testing.T) {
	const answer = `{"useImage":false,"imagePrompt":""}`
	for _, tc := range []struct {
		prompt, text string
		jsonOnly     bool
	}{
		{"判断是否需要配图。只返回 JSON：" + answer, answer, true},
		{"Return only a JSON object.", "```json\n" + answer + "\n```", true},
		{"请按 JSON 的 imagePrompt 生成图片。", answer, false},
		{"请画一张写着「只返回 JSON」的海报。", answer, false},
		{"请只输出 JSON。", "{bad}", false},
		{"请只输出 JSON。", answer + " 以上是判断结果", false},
	} {
		r := upstream.ImageReplyText{Text: tc.text, Assistant: true, Status: "finished_successfully", Finish: "stop"}
		reply := imageReply{prompt: tc.prompt}
		err := reply.classifyFinalText(r, upstream.ErrImageNotGenerated, map[string]any{})
		if tc.jsonOnly {
			e := redactedImageError(withImageReply(err, r.Text, "AI 最终回复"))
			if e.Status != 400 || e.Code != "invalid_image_prompt" || !strings.Contains(e.PublicMessage(), "文本对话接口") || strings.Contains(e.PublicMessage(), "useImage") {
				t.Fatal(e.Status, e.Code, e.PublicMessage())
			}
		} else if err != upstream.ErrImageNotGenerated {
			t.Fatal("unexpected verdict", tc.prompt, err)
		}
	}
}

func TestImageApologyOnlyInFinalAnswer(t *testing.T) {
	reply := imageReply{prompt: "画一张写着抱歉的海报"}
	r := upstream.ImageReplyText{Assistant: true, Status: "finished_successfully", Finish: "stop", Text: "未生成图片"}
	if got := reply.classifyFinalText(r, upstream.ErrImageNotGenerated, map[string]any{}); got != upstream.ErrImageNotGenerated {
		t.Fatalf("prompt affected verdict: %v", got)
	}
	r.Text = "抱歉，请求过于频繁，请稍后再试。"
	if got := reply.classifyFinalText(r, upstream.ErrImageNotGenerated, map[string]any{}); got != upstream.ErrImageRateLimit {
		t.Fatalf("rate limit lost: %v", got)
	}
	r.Text = "抱歉，我无法生成图片，因为该请求违反了我们的安全政策。"
	for _, signal := range []error{upstream.ErrImageReference, upstream.ErrImagePollTimeout, upstream.ErrImageRateLimit, upstream.ErrImagePolicy} {
		fields := map[string]any{}
		if got := reply.classifyFinalText(r, signal, fields); got != signal || len(fields) != 0 {
			t.Fatal("overrode explicit signal", signal, got, fields)
		}
	}
	r.Status = "in_progress"
	fields := map[string]any{}
	if got := reply.classifyFinalText(r, upstream.ErrImageNotGenerated, fields); got != upstream.ErrImageNotGenerated || len(fields) != 0 {
		t.Fatal("classified unfinished text", got, fields)
	}
}

func TestPublicImageReplyPrivacy(t *testing.T) {
	for _, raw := range []string{
		"连接 10.1.2.3:8080 失败", "http://user:secret@localhost/api", "Cookie: private",
		`{"tool_calls":[{"arguments":"private"}]}`, "content_policy_violation", "private@example.org",
	} {
		if got := publicImageReply(raw); got != "" {
			t.Errorf("unexpected public text %q", got)
		}
	}
	if got := publicImageReply("请重新上传图片。\nAuthorization: Bearer private"); got != "请重新上传图片。\n[已隐藏]" {
		t.Fatal(got)
	}
	if got := publicImageReply("图片已完成：[下载 PNG](sandbox:/mnt/data/private.png)"); got != "图片已完成：[上游临时图片链接已隐藏]" {
		t.Fatal(got)
	}
	if got := publicImageReply(strings.Repeat("🌼", 3000)); !utf8.ValidString(got) || utf8.RuneCountInString(got) != 2048 || !strings.HasSuffix(got, "…") {
		t.Fatal("invalid or unbounded public reply")
	}
}

func TestReplyPrivacyAndLimit(t *testing.T) {
	h := &upstream.UpstreamHTTPError{StatusCode: 429, Body: `{"error":{"message":"稍后重试","secret":"private"},"input":"private"}`}
	fields := map[string]any{}
	testImagePlan(t).recordImageReplies(fields, h, upstream.ImageReplyText{Text: "Authorization: Bearer private\nCookie: sid=private\napi_key=private\n" + strings.Repeat("🌼", 9000)}, upstream.ImageReplyText{})
	rows := fields["upstream_replies"].([]map[string]any)
	data, _ := json.Marshal(fields)
	if strings.Contains(string(data), "private") || strings.Contains(imageLogError(newImageError(h)), "private") || rows[1]["text"] != "稍后重试" || rows[0]["truncated"] != true || rows[0]["redacted"] != true || utf8.RuneCountInString(rows[0]["text"].(string)) != imageReplyLimit {
		t.Fatal("expected bounded redacted reply")
	}
}

func TestImagePublicReplySources(t *testing.T) {
	r := upstream.ImageReplyText{Text: "抱歉，这个请求违反了内容政策。", Assistant: true, Status: "finished_successfully", Finish: "stop"}
	for _, tc := range []struct {
		err          error
		want, source string
	}{
		{withStreamReply(upstream.ErrImagePolicy, r), r.Text, "AI 流式回复"},
		{withStreamReply(upstream.ErrImagePollTimeout, r), "等待图片结果超时，暂时无法确认生成结果", "系统提示"},
		{&upstream.UpstreamHTTPError{StatusCode: 400, Body: `{"error":{"code":"invalid_image_format","message":"图片必须为 PNG 文件。"},"input":"private"}`}, "图片必须为 PNG 文件。", "上游错误说明"},
		{&upstream.UpstreamHTTPError{StatusCode: 400, Body: `{"error":{"code":"invalid_image_format","message":"image path /data/private.png"}}`}, "参考图片无效，请检查图片格式或重新上传", "系统提示"},
		{&upstream.UpstreamHTTPError{StatusCode: 502, Body: `{"error":{"message":"image service debug trace private"}}`}, "图片生成失败，请稍后重试", "系统提示"},
		{withImageReply(upstream.ErrImagePolicy, "请修改提示词。https://example.com/?sig=private", "AI 最终回复"), "请修改提示词。[已隐藏]", "AI 最终回复"},
		{withImageReply(upstream.ErrImageRateLimit, "抱歉，请求过于频繁，请稍后再试。", "AI 最终回复"), "图片生成请求暂时受限，请稍后重试", "系统提示"},
	} {
		e := redactedImageError(tc.err)
		d := map[string]any{}
		e.logHint(d)
		if e.PublicMessage() != tc.want || d["public_message"] != tc.want || d["message_source"] != tc.source {
			t.Errorf("want %s %s, got %v", tc.want, tc.source, d)
		}
	}
	r.Partial = true
	if withStreamReply(upstream.ErrImagePolicy, r) != upstream.ErrImagePolicy {
		t.Fatal("published incomplete stream")
	}
}
