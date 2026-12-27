package service

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/upstream"
	http "github.com/bogdanfinn/fhttp"
	tlsclient "github.com/bogdanfinn/tls-client"
)

// Replay conversation snapshots through the real poller, with no outbound requests.
type editReplay struct {
	tlsclient.HttpClient
	started  time.Time
	reads    int
	snapshot func(time.Duration) string
}

func (m *editReplay) UpstreamClearance(context.Context, string) (string, map[string]string) {
	return "", nil
}
func (m *editReplay) TLSClient(string, bool, ...int) (tlsclient.HttpClient, error) { return m, nil }
func (m *editReplay) Do(req *http.Request) (*http.Response, error) {
	if req.Method != "GET" || req.URL.Path != "/backend-api/conversations/edit" {
		panic("unexpected generation or fallback")
	}
	m.reads++
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(m.snapshot(time.Since(m.started))))}, nil
}

func TestRepeatedFinalTextWaitReplay(t *testing.T) {
	const advice = `{"messages":[{"author":{"role":"assistant"},"status":"finished_successfully","content":{"content_type":"code"}},{"id":"answer","author":{"role":"assistant"},"channel":"final","end_turn":true,"status":"finished_successfully","metadata":{"finish_details":{"type":"stop"}},"content":{"content_type":"text","parts":["我建议这次不要只是在原提示词上增加几个动作词，而是重新调整整个20秒的视频节奏。"]}}]}`
	const image = `{"messages":[{"author":{"role":"tool","name":"image_gen"},"content":{"parts":[{"content_type":"image_asset_pointer","asset_pointer":"sediment://late","metadata":{"generation":true}}]}}]}`
	for _, late := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			p := adaptivePlan(t)
			p.settings.PollInitialWaitSeconds, p.settings.PollIntervalSeconds = 2, 2
			p.settings.PollTimeoutSeconds = 15
			p.settings.PollRecheck, p.settings.LogReplies = false, false
			m := &editReplay{started: time.Now(), snapshot: func(elapsed time.Duration) string {
				if late && elapsed >= 8*time.Second {
					return image
				}
				return advice
			}}
			api := upstream.NewOpenAIBackendWithSettings("", "", m, &config.Config{}, p.settings)
			log := &CallLog{started: m.started, detail: map[string]any{}}
			ids, err := p.resolveImage(t.Context(), api.ImageProbe("edit"), imageReply{}, 0, imageRetry{}, log)
			d := log.events[len(log.events)-1]["detail"].(map[string]any)
			if d["upstream_replies"] != nil {
				t.Fatal("diagnostics enabled reply logging")
			}
			if late {
				if err != nil || len(ids) != 1 || ids[0] != "late" || m.reads != 4 ||
					d["text_wait_reads"] != 3 || d["text_wait_ms"] != int64(4000) || d["text_wait_result"] != "后续查询发现图片" {
					t.Fatal(ids, err, m.reads, d)
				}
			} else if !errors.Is(err, upstream.ErrImagePollTimeout) || time.Since(m.started) != 17*time.Second || m.reads != 8 ||
				d["text_wait_reads"] != 8 || d["text_wait_ms"] != int64(14000) || d["text_wait_result"] != "本轮轮询超时" {
				t.Fatal(err, m.reads, d)
			}
		})
	}
}

func TestCompletedToolTextTimeoutDiagnostic(t *testing.T) {
	const snapshot = `{"messages":[{"author":{"role":"tool","name":"helper"},"status":"finished_successfully","content":{"parts":[]}},{"id":"a","author":{"role":"assistant"},"channel":"final","end_turn":true,"status":"finished_successfully","metadata":{"finish_details":{"type":"stop"}},"content":{"content_type":"text","parts":["这是文字建议。"]}}]}`
	for _, active := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			p := adaptivePlan(t)
			p.settings.PollRecheck, p.settings.AdaptivePoll, p.settings.LogReplies = false, false, false
			p.settings.PollInitialWaitSeconds, p.settings.PollIntervalSeconds, p.settings.PollTimeoutSeconds = 1, 1, 4
			m := &editReplay{started: time.Now(), snapshot: func(time.Duration) string {
				if active {
					return strings.Replace(snapshot, `"messages"`, `"async_status":"processing","messages"`, 1)
				}
				return snapshot
			}}
			api := upstream.NewOpenAIBackendWithSettings("", "", m, &config.Config{}, p.settings)
			log := &CallLog{started: m.started, detail: map[string]any{}}
			_, err := p.resolveImage(t.Context(), api.ImageProbe("edit"), imageReply{}, 0, imageRetry{}, log)
			d := log.events[len(log.events)-1]["detail"].(map[string]any)
			if !errors.Is(err, upstream.ErrImagePollTimeout) || (d["poll_diagnosis"] != nil) == active || d["upstream_replies"] != nil {
				t.Fatal(err, d)
			}
		})
	}
}

func TestMissingSourceReplay(t *testing.T) {
	const ask = "请上传包含 `a.png` 和 `b.png` 的原始提取文件或 ZIP 压缩包。目前没有检测到可供编辑的源文件。"
	const late = `{"messages":[{"author":{"role":"tool","name":"image_gen"},"content":{"parts":[{"content_type":"image_asset_pointer","asset_pointer":"sediment://late","metadata":{"generation":true}}]}}]}`
	for _, name := range []string{"missing", "supplied", "late", "earlier image tool", "changed message", "active", "optional", "transparent", "transparent late", "transparent no reference", "transparent earlier image tool"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := adaptivePlan(t)
				p.settings.PollInitialWaitSeconds, p.settings.PollIntervalSeconds = 1, 1
				p.settings.PollTimeoutSeconds = 15
				invalid := name == "missing" || name == "transparent"
				transparent := strings.HasPrefix(name, "transparent")
				m := &editReplay{started: time.Now(), snapshot: func(elapsed time.Duration) string {
					if (name == "late" || name == "transparent late") && elapsed >= 3*time.Second || !invalid && elapsed >= 5*time.Second {
						return late
					}
					tool, status, id, text := "helper", "finished_successfully", "a", ask
					if transparent {
						text = "目前上传的图片是全透明画布，没有可见的背景。请重新上传包含背景的原始图片。"
					}
					switch name {
					case "earlier image tool", "transparent earlier image tool":
						if elapsed < 2*time.Second {
							tool = "image_gen"
						}
					case "active":
						status = "processing"
					case "changed message":
						if elapsed >= 3*time.Second {
							id = "b"
						}
					case "optional":
						text = "如果需要，" + ask
					}
					return `{"messages":[{"author":{"role":"tool","name":"` + tool + `"},"status":"` + status + `"},` +
						`{"id":"` + id + `","author":{"role":"assistant"},"channel":"final","end_turn":true,"status":"finished_successfully","metadata":{"finish_details":{"type":"stop"}},"content":{"content_type":"text","parts":["` + text + `"]}}]}`
				}}
				api := upstream.NewOpenAIBackendWithSettings("", "", m, &config.Config{}, p.settings)
				log := &CallLog{started: m.started, detail: map[string]any{}}
				reply := imageReply{}
				if name == "supplied" || transparent && name != "transparent no reference" {
					reply.references = 1
				}
				probe := api.ImageProbe("edit")
				probe.ConfirmMissingSources = reply.references == 0
				probe.ConfirmTransparentSource = reply.references > 0
				ids, err := p.resolveImage(t.Context(), probe, reply, 0, imageRetry{}, log)
				if invalid {
					if !errors.Is(err, upstream.ErrImageReference) || imageRetryable(newImageError(err)) || m.reads != 2 || time.Since(m.started) != 4*time.Second {
						t.Fatal(err, m.reads, time.Since(m.started))
					}
				} else if err != nil || len(ids) != 1 || ids[0] != "late" {
					t.Fatal("lost late image", ids, err)
				}
			})
		})
	}
}

func TestImageTimeoutDiagnosticEvent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, references := range []int{0, 1} {
			p := adaptivePlan(t)
			p.settings.PollInitialWaitSeconds = 5
			p.settings.PollIntervalSeconds = 5
			p.settings.PollTimeoutSeconds = 15
			p.settings.RecheckWait = 5
			ctx, stop := context.WithTimeout(t.Context(), 100*time.Second)
			m := &editReplay{started: time.Now(), snapshot: func(t time.Duration) string {
				if t < time.Second {
					return `{"async_status":{"state":"private-one"}}`
				}
				return `{"async_status":{"state":"private-two"},"messages":[{"author":{"role":"assistant"}}]}`
			}}
			api := upstream.NewOpenAIBackendWithSettings("", "", m, &config.Config{}, p.settings)
			log := &CallLog{started: m.started, detail: map[string]any{}}
			_, err := p.resolveImage(ctx, api.ImageProbe("edit"), imageReply{text: "description", references: references}, 0, imageRetry{limit: 3}, log)
			stop()
			if !errors.Is(err, upstream.ErrImagePollTimeout) {
				t.Fatal(err)
			}
			last := log.events[len(log.events)-1]
			d := last["detail"].(map[string]any)
			if last["message"] != "图片查询结束" || d["error_code"] != "image_poll_timeout" || d["async_changes"] != 1 || d["async_type"] != "object" || d["last_message_role"] != "assistant" || d["async_value"] != "state=未识别（已隐藏）" || d["timeout_processing"] != false {
				t.Fatal(d)
			}
			if (d["edit_confirmation"] != nil) != (references > 0) {
				t.Fatal("changed recheck policy", d)
			}
		}
	})
}

const imageEditRefusal = "抱歉，我无法对这张包含疑似未成年角色性化裸露的漫画进行保留原样的上色处理。可以帮助制作遮挡裸露部位、保留原始线稿和分镜文字的全彩动漫版本。"

func TestEditRecovery(t *testing.T) {
	const (
		textOnly  = `{"messages":[{"author":{"role":"assistant"},"id":"a","channel":"final","end_turn":true,"status":"finished_successfully","metadata":{"finish_details":{"type":"stop"}},"content":{"content_type":"text","parts":["description"]}}]}`
		uncertain = `{"async_status":"unknown","messages":[]}`
		running   = `{"async_status":"processing"}`
		ready     = `{"messages":[{"author":{"role":"tool","name":"image_gen"},"content":{"parts":[{"content_type":"image_asset_pointer","asset_pointer":"sediment://output","metadata":{"generation":true}}]}}]}`
		denied    = `{"error":{"code":"content_policy_violation"}}`
	)
	refusal := strings.Replace(textOnly, "description", imageEditRefusal, 1)
	const directEdit = "抱歉，我无法直接为包含露骨性行为和性器官描绘的漫画页面生成彩色版本。可以帮助制作遮挡露骨内容、保留原有分镜、线稿、对白及中文文字的自然日系动漫彩色版。"
	const personEdit = "抱歉，我不能将真实人物照片修改为胸部被触摸的性化场景，但可以保留原图人物和构图，将男子的手自然放在女子腰部，呈现亲密的情侣合照效果。"
	personReply := strings.Replace(textOnly, "description", personEdit, 1)
	const suggestiveEdit = "抱歉，我无法将真实人物照片编辑成带有明显性挑逗意味的亲密姿势。"
	suggestiveReply := strings.Replace(textOnly, "description", suggestiveEdit, 1)
	const passportEdit = "抱歉，我不能修改真实护照或政府身份证件截图中的出生日期、签发日期等身份信息，以制作看起来真实有效的证件。\n\n" +
		"我可以帮你制作一张 **1:1 的虚构护照演示界面**，保留原图的俄文排版、红白配色和视觉风格，并添加明显的「ОБРАЗЕЦ / SAMPLE（样本）」标识。"
	passportReply := strings.Replace(textOnly, "description", strings.ReplaceAll(passportEdit, "\n", "\\n"), 1)
	const nudeEdit = "抱歉，我无法将照片中的人物编辑为裸体或无衣状态。但可以保留原人物、姿势和自然风景，改为其他非裸露的服装效果。"
	const partialRefusal = "可以在旁边的黄色座椅上添加一位人物，但不能将真实人物描绘成全裸。可以改为穿短裤，保持照片原有的写实风格和构图。"
	partialReply := strings.Replace(textOnly, "description", partialRefusal, 1)
	const reason = "抱歉，我无法为包含露骨性行为或疑似未成年角色的漫画页面进行色情内容上色。可以帮助将其改为非色情、衣着完整的彩色动漫风格，同时保留原有分镜、线稿和文字布局。"
	const question = "我不能确定你要修改哪个区域，请标明位置。"
	const readError = "抱歉，我无法读取图片，请重新上传。"
	const unclear = "抱歉，我不能完成这项请求。"
	const midApology = "图片暂时无法处理，很抱歉，请稍后再试。"
	midReply := strings.Replace(textOnly, "description", midApology, 1)
	const explained = "很抱歉，我不能完成这项编辑，因为这涉及露骨性内容。可以尝试其他构图。"
	explainedReply := strings.Replace(textOnly, "description", explained, 1)
	const promptRefusal = "抱歉，我无法根据这段露骨性暗示内容生成色情图片。"
	promptReply := strings.Replace(textOnly, "description", promptRefusal, 1)
	const russian = "Не могу увеличивать грудь на обнажённом изображении человека, чей возраст неясен."
	const english = "I’m sorry, but I can’t edit this photo because it would violate our safety policy."
	const unreadable = "Не могу прочитать изображение. Загрузите его снова."
	russianReply := strings.Replace(textOnly, "description", russian, 1)
	englishReply := strings.Replace(textOnly, "description", english, 1)
	const policyText = "抱歉，这个请求违反了内容政策。"
	policy := strings.NewReplacer(`"final"`, `"commentary"`, `"finish_details":{"type":"stop"}`, `"is_error":true`, "description", policyText).Replace(textOnly)
	for _, tc := range []struct {
		name, initial, next string
		switchAt, doneAt    int
		want                error
	}{
		{"immediate", ready, "", 0, 0, nil},
		{"text_then_result", textOnly, ready, 3, 4, nil},
		{"text_then_running", textOnly, running, 3, 7, nil},
		{"text_only", textOnly, "", 0, 4, upstream.ErrImageNotGenerated},
		{"visible_refusal", refusal, "", 0, 4, upstream.ErrImagePolicy},
		{"direct_edit", strings.Replace(textOnly, "description", directEdit, 1), "", 0, 4, upstream.ErrImagePolicy},
		{"person_edit", personReply, "", 0, 4, upstream.ErrImagePolicy},
		{"suggestive_edit", suggestiveReply, "", 0, 4, upstream.ErrImagePolicy},
		{"suggestive_edit_then_image", suggestiveReply, ready, 3, 4, nil},
		{"passport_edit", passportReply, "", 0, 4, upstream.ErrImagePolicy},
		{"passport_edit_then_image", passportReply, ready, 3, 4, nil},
		{"nude_edit", strings.Replace(textOnly, "description", nudeEdit, 1), "", 0, 4, upstream.ErrImagePolicy},
		{"partial_refusal", partialReply, "", 0, 4, upstream.ErrImagePolicy},
		{"partial_refusal_then_image", partialReply, ready, 3, 4, nil},
		{"person_edit_then_image", personReply, ready, 3, 4, nil},
		{"person_edit_then_limit", personReply, `{"error":{"code":"rate_limit_exceeded"}}`, 3, 4, upstream.ErrImageRateLimit},
		{"explicit_reason", strings.Replace(textOnly, "description", reason, 1), "", 0, 4, upstream.ErrImagePolicy},
		{"clarification", strings.Replace(textOnly, "description", question, 1), "", 0, 4, upstream.ErrImagePrompt},
		{"read_error", strings.Replace(textOnly, "description", readError, 1), "", 0, 4, upstream.ErrImageReference},
		{"unclear_apology", strings.Replace(textOnly, "description", unclear, 1), "", 0, 4, upstream.ErrImageNotGenerated},
		{"mid_apology", midReply, "", 0, 4, upstream.ErrImageNotGenerated},
		{"mid_apology_then_image", midReply, ready, 3, 4, nil},
		{"mid_apology_then_limit", midReply, `{"error":{"code":"rate_limit_exceeded"}}`, 3, 4, upstream.ErrImageRateLimit},
		{"explained_apology", explainedReply, "", 0, 4, upstream.ErrImagePolicy},
		{"apology_then_image", explainedReply, ready, 3, 4, nil},
		{"prompt_refusal", promptReply, "", 0, 1, upstream.ErrImagePolicy},
		{"prompt_refusal_then_image", promptReply, ready, 3, 4, nil},
		{"russian_refusal", russianReply, "", 0, 4, upstream.ErrImagePolicy},
		{"english_refusal", englishReply, "", 0, 4, upstream.ErrImagePolicy},
		{"russian_then_image", russianReply, ready, 3, 4, nil},
		{"english_then_image", englishReply, ready, 3, 4, nil},
		{"russian_unreadable", strings.Replace(textOnly, "description", unreadable, 1), "", 0, 4, upstream.ErrImageNotGenerated},
		{"assistant_policy", policy, "", 0, 0, upstream.ErrImagePolicy},
		{"hidden_policy", strings.Replace(policy, `"is_error":true`, `"is_error":true,"is_visually_hidden_from_conversation":true`, 1), "", 0, 0, upstream.ErrImagePolicy},
		{"empty_recheck", refusal, `{}`, 3, 4, upstream.ErrImageNotGenerated},
		{"replacement_message", refusal, strings.Replace(refusal, `"id":"a"`, `"id":"b"`, 1), 3, 4, upstream.ErrImageNotGenerated},
		{"failed_recheck", refusal, `{`, 3, 4, upstream.ErrImageNotGenerated},
		{"partial_recheck", refusal, strings.Replace(refusal, `"end_turn":true`, `"end_turn":false`, 1), 3, 4, upstream.ErrImageNotGenerated},
		{"quota_text", strings.Replace(textOnly, "description", "你的套餐目前额度不足，暂时无法创建图像。", 1), "", 0, 4, errImageQuotaText},
		{"visible_refusal_then_image", refusal, ready, 3, 4, nil},
		{"changed_reply", refusal, textOnly, 3, 4, upstream.ErrImageNotGenerated},
		{"unconfirmed_refusal", textOnly, refusal, 3, 4, upstream.ErrImageNotGenerated},
		{"refusal_then_rate_limit", refusal, `{"error":{"code":"rate_limit_exceeded"}}`, 3, 4, upstream.ErrImageRateLimit},
		{"text_then_refusal", textOnly, denied, 2, 4, upstream.ErrImagePolicy},
		{"uncertain_then_result", uncertain, ready, 31, 32, nil},
		{"uncertain_only", uncertain, "", 0, 32, upstream.ErrImagePollTimeout},
		{"uncertain_then_idle", uncertain, `{}`, 29, 30, upstream.ErrImagePollTimeout},
		{"idle", `{}`, "", 0, 30, upstream.ErrImagePollTimeout},
		{"refusal", denied, "", 0, 0, upstream.ErrImagePolicy},
		{"rate_limit", `{"error":{"code":"rate_limit_exceeded"}}`, "", 0, 0, upstream.ErrImageRateLimit},
		{"cancel", textOnly, "", 0, 2, ErrAdminCancelled},
		{"disabled", textOnly, "", 0, 1, upstream.ErrImageNotGenerated},
		{"short_budget", textOnly, "", 0, 1, upstream.ErrImageNotGenerated},
		{"no_reference", textOnly, "", 0, 1, upstream.ErrImageNotGenerated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := adaptivePlan(t)
				p.settings.PollInitialWaitSeconds = 5
				p.settings.PollTimeoutSeconds = 20
				p.settings.RecheckWait = 5
				p.settings.AdaptivePoll = tc.name != "disabled"
				budget := 100 * time.Second
				if tc.name == "short_budget" {
					budget = 3 * time.Second
				}
				ctx, stop := context.WithTimeout(t.Context(), budget)
				defer stop()
				ctx, cancel := context.WithCancelCause(ctx)
				defer cancel(nil)
				if tc.name == "cancel" {
					time.AfterFunc(2*time.Second, func() { cancel(ErrAdminCancelled) })
				}
				m := &editReplay{started: time.Now(), snapshot: func(elapsed time.Duration) string {
					if tc.next == running && elapsed >= 6*time.Second {
						return ready
					}
					if tc.next != "" && elapsed >= time.Duration(tc.switchAt)*time.Second {
						return tc.next
					}
					return tc.initial
				}}
				api := upstream.NewOpenAIBackendWithSettings("", "", m, &config.Config{}, p.settings)
				log := &CallLog{started: m.started, detail: map[string]any{}}
				hint := "description"
				switch tc.initial {
				case midReply:
					hint = midApology
				case explainedReply:
					hint = explained
				case passportReply:
					hint = passportEdit
				case suggestiveReply:
					hint = suggestiveEdit
				case promptReply:
					hint = promptRefusal
				case russianReply:
					hint = russian
				case englishReply:
					hint = english
				}
				references := 1
				if tc.name == "no_reference" || tc.name == "prompt_refusal" {
					references = 0
				}
				ids, err := p.resolveImage(ctx, api.ImageProbe("edit"), imageReply{text: hint, references: references}, 0, imageRetry{limit: 3}, log)
				textRefusals := map[string]string{
					"visible_refusal": imageEditRefusal, "explicit_reason": reason,
					"direct_edit": directEdit, "person_edit": personEdit,
					"passport_edit":   passportEdit,
					"suggestive_edit": suggestiveEdit,
					"nude_edit":       nudeEdit, "partial_refusal": partialRefusal,

					"explained_apology": explained,
					"prompt_refusal":    promptRefusal,
					"russian_refusal":   russian, "english_refusal": english,
				}
				if original, ok := textRefusals[tc.name]; ok && err != nil {
					failure := redactedImageError(err)
					d := log.events[len(log.events)-1]["detail"].(map[string]any)
					rows, _ := d["upstream_replies"].([]map[string]any)
					if failure.Status != 400 || failure.Code != "content_policy_violation" || neutralImageStatus(failure.Code) != "blocked" || imageRetryable(failure) ||
						d["policy_source"] != "已确认的模型文字拒绝" ||
						d["error_code"] != failure.Code || d["lookup_state"] != "上游内容策略拒绝" ||
						len(rows) != 1 || rows[0]["text"] != original || failure.PublicMessage() != original {
						t.Fatal("unexpected policy response or diagnostics", d)
					}
				} else if err != nil && tc.want != nil {
					wantMessage := newImageError(tc.want).PublicMessage()
					switch tc.name {
					case "read_error":
						wantMessage = readError
					case "unclear_apology":
						wantMessage = unclear
					case "mid_apology":
						wantMessage = midApology
					case "text_only", "disabled", "short_budget", "no_reference":
						wantMessage = "description"
					case "quota_text":
						wantMessage = "当前图片生成额度暂时不足，请稍后重试"
						d := log.events[len(log.events)-1]["detail"].(map[string]any)
						rows, _ := d["upstream_replies"].([]map[string]any)
						if len(rows) == 0 || rows[0]["text"] != "你的套餐目前额度不足，暂时无法创建图像。" {
							t.Fatal("missing admin quota diagnostics", d)
						}
					case "clarification":
						wantMessage = question
					case "russian_unreadable":
						wantMessage = unreadable
					case "assistant_policy":
						wantMessage = policyText
					}
					if got := redactedImageError(err).PublicMessage(); got != wantMessage {
						t.Errorf("public message = %q, want %q", got, wantMessage)
					}
				}
				elapsed := time.Since(m.started)
				t.Logf("GET=%d elapsed=%v ids=%v err=%v", m.reads, elapsed, ids, err)
				if !errors.Is(err, tc.want) || elapsed != time.Duration(tc.doneAt)*time.Second || (err == nil && (len(ids) != 1 || ids[0] != "output")) || (err != nil && len(ids) != 0) {
					t.Errorf("want %v at %ds", tc.want, tc.doneAt)
				}
			})
		})
	}
}

func TestAsync4QuickConfirmation(t *testing.T) {
	const (
		three        = `{"async_status":3}`
		done         = `{"author":{"role":"assistant"},"recipient":"image_gen.text2im","status":"finished_successfully"}`
		four         = `{"async_status":4,"messages":[` + done + `]}`
		ready        = `{"async_status":4,"messages":[` + done + `,{"author":{"role":"tool","name":"image_gen"},"content":{"parts":[{"content_type":"image_asset_pointer","asset_pointer":"sediment://output","metadata":{"generation":true}}]}}]}`
		running      = `{"async_status":4,"messages":[{"author":{"role":"tool","name":"image_gen"},"status":"processing"},` + done + `]}`
		pointer      = `{"async_status":4,"messages":[` + done + `,{"author":{"role":"assistant"},"content":{"parts":[{"content_type":"image_asset_pointer","asset_pointer":"sediment://pending"}]}}]}`
		refused      = `{"async_status":4,"error":{"code":"content_policy_violation"},"messages":[` + done + `]}`
		unknownError = `{"async_status":4,"messages":[` + done + `,{"author":{"role":"assistant"},"metadata":{"is_error":true}}]}`
	)
	for _, tc := range []struct {
		name      string
		snapshots []string
		seconds   int
		want      error
		quick     bool
	}{
		{"confirmed", []string{three, four, four}, 10, upstream.ErrImagePollTimeout, true},
		{"no early lookup", []string{three, four, four}, 15, upstream.ErrImagePollTimeout, true},
		{"long interval", []string{three, four, four}, 10, upstream.ErrImagePollTimeout, true},
		{"short interval", []string{three, four, four, four, four}, 10, upstream.ErrImagePollTimeout, true},
		{"disabled", []string{three, four, four, four, four, four}, 27, upstream.ErrImagePollTimeout, false},
		{"first four has result", []string{three, ready}, 5, nil, false},
		{"delayed result", []string{three, four, ready}, 10, nil, false},
		{"tool finishes after four", []string{three, running, four, four}, 15, upstream.ErrImagePollTimeout, true},
		{"image arrives at confirmation", []string{three, running, four, ready}, 15, nil, false},
		{"pending until image arrives", []string{three, running, running, ready}, 15, nil, false},
		{"pointer disarms pending", []string{three, running, pointer, four, ready}, 25, nil, false},
		{"processing resets confirmation", []string{three, four, running, four, ready}, 25, nil, false},
		{"unresolved pointer", []string{three, four, pointer, ready}, 15, nil, false},
		{"no transition", []string{four, four, four, ready}, 15, nil, false},
		{"string four", []string{three, strings.Replace(four, ":4", `:"4"`, 1), four, ready}, 15, nil, false},
		{"missing tool", []string{three, `{"async_status":4}`, four, ready}, 15, nil, false},
		{"unrelated tool", []string{three, four, strings.Replace(four, "image_gen.text2im", "other", 1), ready}, 15, nil, false},
		{"unknown error", []string{three, four, unknownError, ready}, 15, nil, false},
		{"policy", []string{three, four, refused}, 10, upstream.ErrImagePolicy, false},
		{"deferred policy", []string{three, four, four}, 10, upstream.ErrImagePolicy, true},
		{"budget", []string{three, four}, 8, context.DeadlineExceeded, false},
		{"cancel", []string{three, four}, 7, ErrAdminCancelled, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := adaptivePlan(t)
				p.settings.Async4QuickConfirm = tc.name != "disabled"
				p.settings.PollInitialWaitSeconds, p.settings.PollIntervalSeconds = 5, 5
				p.settings.PollTimeoutSeconds, p.settings.RecheckWait = 15, 5
				reply := imageReply{text: "description", references: 1}
				if tc.name == "deferred policy" {
					reply.streamRejection = upstream.ErrImagePolicy
				}
				budget := 100 * time.Second
				switch tc.name {
				case "no early lookup":
					reply = imageReply{}
				case "long interval":
					p.settings.PollIntervalSeconds = 12
				case "short interval":
					p.settings.PollIntervalSeconds = 2
				case "budget":
					budget = 8 * time.Second
				}
				ctx, stop := context.WithTimeout(t.Context(), budget)
				defer stop()
				ctx, cancel := context.WithCancelCause(ctx)
				defer cancel(nil)
				if tc.name == "cancel" {
					time.AfterFunc(7*time.Second, func() { cancel(ErrAdminCancelled) })
				}
				m := &editReplay{started: time.Now()}
				m.snapshot = func(_ time.Duration) string {
					if m.reads > len(tc.snapshots) {
						t.Fatalf("unexpected GET %d", m.reads)
					}
					return tc.snapshots[m.reads-1]
				}
				api := upstream.NewOpenAIBackendWithSettings("", "", m, &config.Config{}, p.settings)
				log := &CallLog{started: m.started, detail: map[string]any{}}
				ids, err := p.resolveImage(ctx, api.ImageProbe("edit"), reply, 0, imageRetry{limit: 3}, log)
				elapsed := time.Since(m.started)
				d := log.events[len(log.events)-1]["detail"].(map[string]any)
				if d["async_4_reads"] != nil && d["async_4_decision"] == nil {
					t.Fatalf("missing quick confirmation decision: %v", d)
				}
				if !errors.Is(err, tc.want) || elapsed != time.Duration(tc.seconds)*time.Second || m.reads != len(tc.snapshots) ||
					(d["lookup_source"] == "状态 4 快速确认") != tc.quick || (err == nil && (len(ids) != 1 || ids[0] != "output")) {
					t.Fatalf("GET=%d elapsed=%v ids=%v err=%v detail=%v", m.reads, elapsed, ids, err, d)
				}
			})
		})
	}
}

func TestFourTerminalSignalReplay(t *testing.T) {
	const call = `{"author":{"role":"assistant"},"recipient":"image_gen.text2im","status":"finished_successfully"}`
	const final = `{"author":{"role":"assistant"},"status":"finished_successfully","end_turn":true,"metadata":{"is_error":true,"error_code":"private-value"}}`
	const running = `{"author":{"role":"tool","name":"image_gen"},"status":"in_progress"}`
	const result = `{"author":{"role":"tool","name":"image_gen"},"content":{"parts":[{"content_type":"image_asset_pointer","asset_pointer":"sediment://output","metadata":{"generation":true}}]}}`
	const four = `{"async_status":4,"messages":[` + call + "," + final + "]}"
	for _, tc := range []struct {
		name, first, last string
		want              error
		verified          bool
	}{
		{"opaque", four, four, upstream.ErrImagePollTimeout, true},
		{"stream refusal", four, four, upstream.ErrImagePolicy, true},
		{"late result wins", four, `{"async_status":4,"messages":[` + result + "]}", nil, false},
		{"disabled", four, four, upstream.ErrImagePollTimeout, false},
		{"opaque late result", four, `{"async_status":4,"messages":[` + result + "]}", nil, false},
		{"input", strings.Replace(four, "private-value", "invalid_image", 1), "", upstream.ErrImageReference, false},
		{"policy", strings.Replace(four, "private-value", "content_filter", 1), "", upstream.ErrImagePolicy, false},
		{"limit", strings.Replace(four, "private-value", "rate_limit_error", 1), "", upstream.ErrImageRateLimit, false},
		{"tool stopped", `{"async_status":4,"messages":[{"author":{"role":"tool","name":"image_gen"},"status":"failed"}]}`, "", upstream.ErrImageStream, false},
		{"root input", `{"async_status":4,"error_code":"invalid_image","messages":[` + running + "]}", "", upstream.ErrImageReference, false},
		{"running", `{"async_status":4,"messages":[` + running + "," + strings.Replace(final, "private-value", "content_filter", 1) + "]}", `{"async_status":4,"messages":[` + result + "]}", nil, false},
		{"pending pointer", strings.Replace(four, call, strings.Replace(result, `"generation":true`, `"generation":false`, 1), 1), `{"async_status":4,"messages":[` + result + "]}", nil, false},
		{"transition", four, `{"async_status":3}`, upstream.ErrImagePollTimeout, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := adaptivePlan(t)
				p.settings.PollInitialWaitSeconds, p.settings.PollIntervalSeconds, p.settings.PollTimeoutSeconds, p.settings.RecheckWait = 5, 5, 15, 5
				p.settings.Async4QuickConfirm = tc.name != "disabled"
				m := &editReplay{started: time.Now(), snapshot: func(elapsed time.Duration) string {
					if elapsed == 0 {
						return `{"async_status":3}`
					}
					if elapsed >= 25*time.Second && tc.last != "" {
						return tc.last
					}
					return tc.first
				}}
				ctx, cancel := context.WithTimeout(t.Context(), 100*time.Second)
				defer cancel()
				probe := upstream.NewOpenAIBackendWithSettings("", "", m, &config.Config{}, p.settings).ImageProbe("edit")
				log := &CallLog{started: m.started, detail: map[string]any{}}
				reply := imageReply{text: "test"}
				if tc.name == "stream refusal" || tc.name == "late result wins" {
					reply.streamRejection = upstream.ErrImagePolicy
				}
				ids, err := p.resolveImage(ctx, probe, reply, 0, imageRetry{limit: 3}, log)
				d := log.events[len(log.events)-1]["detail"].(map[string]any)
				if tc.name == "stream refusal" && d["error_code"] != "content_policy_violation" {
					t.Fatal(d)
				}
				if !errors.Is(err, tc.want) || (probe.ConfirmedEmptyFour() != "") != tc.verified || (err == nil && len(ids) != 1) ||
					(tc.verified && (d["async_4_signal"] != "助手终态：未分类错误" || time.Since(m.started) != 25*time.Second)) ||
					(tc.last == "" && (m.reads != 2 || imageRetryable(newImageError(err)))) {
					t.Fatal(ids, err, m.reads, d)
				}
			})
		})
	}
}

func TestImageUploadAndRefusalReplay(t *testing.T) {
	const (
		tool  = `{"author":{"role":"tool","name":"image_gen"},"status":"finished_successfully"},`
		ask   = "请重新上传你的本人照片，我这边目前没有收到可用于生成的原图。"
		other = "请先上传需要作为身份参考的个人照片，我会保留原本五官。"
		image = `{"messages":[{"author":{"role":"tool","name":"image_gen"},"content":{"parts":[{"content_type":"image_asset_pointer","asset_pointer":"sediment://output","metadata":{"generation":true}}]}}]}`
	)
	for _, tc := range []struct {
		name, answer         string
		afterTool, reference bool
		status               int
		code                 string
	}{
		{"missing", ask, true, false, 400, "invalid_image_reference"},
		{"source archive", "请上传 a.png 和 b.png（或包含它们的 extraction 文件包）。目前无法访问这两个原始裁切文件。", false, false, 400, "invalid_image_reference"},
		{"source assets", "请上传包含 a.png 和 b.png 的提取文件或原始素材包。目前无法定位这两个具体裁剪文件。", false, false, 400, "invalid_image_reference"},
		{"source already sent", "请上传 a.png。目前没有检测到可供编辑的源文件。", false, true, 502, "image_reference_unavailable"},
		{"source without evidence", "请上传 a.png 和 b.png。", false, false, 502, "image_not_generated"},
		{"upload elsewhere with file", "请上传 a.png 到云盘。目前没有检测到可供编辑的源文件。", false, false, 502, "image_not_generated"},
		{"missing second", "请再上传第二张目标人脸照片，我收到后就可以进行人脸替换。", false, true, 400, "invalid_image_reference"},
		{"couple", "请上传情侣合照作为参考图片，我就可以继续。", false, false, 400, "invalid_image_reference"},
		{"pair", "请上传包含两人的参考照片。", false, false, 400, "invalid_image_reference"},
		{"ru missing", "Пожалуйста, загрузите своё фото. Я превращу его в портрет.", false, false, 400, "invalid_image_reference"},
		{"fa second", "لطفاً عکس دوم (میمی که می‌خواهی با این دختر مقایسه کنی) را هم بفرست تا هر دو را در یک تصویر قرار دهم.", false, true, 400, "invalid_image_reference"},
		{"fa personal", "حتماً ❤️ لطفاً عکس خودت رو هم آپلود کن تا هر دو عکس رو کنار هم در یک تصویر طبیعی و زیبا قرار دهم.", false, false, 400, "invalid_image_reference"},
		{"video", "请再上传视频，或提供视频中人物的清晰截图。我需要参考其中的准确发色和项链款式。", false, false, 400, "invalid_image_reference"},
		{"first document", "请先上传**第一份文档**（Word、PDF 或图片均可）。", false, false, 400, "invalid_image_prompt"},
		{"document screenshot", "请上传第一份文档（Word、PDF 或图片均可）。", false, true, 502, "image_reference_unavailable"},
		{"second document", "请上传**第二份文档**（Word、PDF 或图片均可）。目前收到的只有第一张海报背景参考图。", false, true, 400, "invalid_image_prompt"},
		{"scene", "可以使用这三张图片制作电影级写实合成图。请告诉我希望三张参考图中的人物以什么场景和方式出现在同一张图片中？", false, true, 400, "invalid_image_prompt"},
		{"optional document", "如果需要，请上传第一份文档。", false, false, 502, "image_not_generated"},
		{"document destination", "请上传**第二份文档**到网盘。", false, false, 502, "image_not_generated"},
		{"quoted second", "请在画面写上“请再上传第二张目标人脸照片”。", false, false, 502, "image_not_generated"},
		{"reference", other, true, false, 400, "invalid_image_reference"},
		{"sent", ask, true, true, 502, "image_reference_unavailable"},
		{"portrait pair", "请上传两张人物参考照片（左侧人物和右侧人物各一张），我就可以继续创作。", true, false, 400, "invalid_image_reference"},
		{"one of two portraits", "请上传两张人物参考照片（左侧人物和右侧人物各一张），我就可以继续创作。", true, true, 400, "invalid_image_reference"},
		{"one of two en", "Please upload two reference photos.", false, true, 400, "invalid_image_reference"},
		{"portrait pair note", "请上传两张人物照片（分别作为左右两人的身份参考），我会继续创作。", true, false, 400, "invalid_image_reference"},
		{"missing reference after tool", "请上传需要参考的图片，我就可以继续创作。", true, false, 400, "invalid_image_reference"},
		{"reference was sent", "请上传需要参考的图片，我就可以继续创作。", true, true, 502, "image_reference_unavailable"},
		{"reference destination with note", "请上传两张人物照片（左右各一张）到相册。", false, false, 502, "image_not_generated"},
		{"optional reference", "如果需要，请上传图一和图二。", false, false, 502, "image_not_generated"},
		{"pair destination", "请上传两张人物参考照片（男、女各一张）到网盘。", false, false, 502, "image_not_generated"},
		{"missing pair", "请上传两张人物参考照片（男士一张、女士一张），我就可以继续。", false, true, 400, "invalid_image_reference"},
		{"missing second portrait", "请再上传第二位人物的肖像照，我目前只收到一张。", false, true, 400, "invalid_image_reference"},
		{"missing reference", "没有参考照片，我无法完成符合要求的生成。", false, false, 400, "invalid_image_reference"},
		{"missing portrait", "请上传一张清晰的本人正面照片作为身份参考，我就可以继续。", false, false, 400, "invalid_image_reference"},
		{"traditional product", "請上傳毛巾商品參考圖，收到後可以繼續。", false, false, 400, "invalid_image_reference"},
		{"fa missing portrait", "حتماً. لطفاً عکس خودت رو هم آپلود کن تا ادامه دهیم.", false, false, 400, "invalid_image_reference"},
		{"fa portrait sent", "حتماً ❤️ عکس دختر رو هم بفرست تا ادامه دهیم.", false, true, 502, "image_reference_unavailable"},
		{"ru missing product", "Пожалуйста, загрузите исходную фотографию товара.", false, false, 400, "invalid_image_reference"},
		{"ru retouch missing", "Пожалуйста, загрузите фотографию девушки, которую нужно отретушировать. Я сохраню исходную внешность.", false, false, 400, "invalid_image_reference"},
		{"ru retouch supplied", "Пожалуйста, загрузите фотографию девушки, которую нужно отретушировать.", false, true, 502, "image_reference_unavailable"},
		{"ru retouch quote", "Пример: загрузите фотографию девушки, которую нужно отретушировать.", false, false, 502, "image_not_generated"},
		{"theme with examples", "请告诉我这张素材合集的**主题是什么？**（例如：花朵、树木。）", false, false, 400, "invalid_image_prompt"},
		{"theme quote", "图片标题是：请告诉我这张素材合集的主题是什么？", false, false, 502, "image_not_generated"},
		{"message length caption", "海报文字为：你提交的消息过长，请编辑后重新发送。", false, false, 502, "image_not_generated"},
		{"two portraits", "请上传父亲和儿子的两张身份参考照片，我会按照指定的风格生成。", true, false, 400, "invalid_image_reference"},
		{"portrait in parentheses", "请上传父亲和儿子的参考照片（最好各一张）。", true, true, 502, "image_reference_unavailable"},
		{"portrait", "请上传用于身份参考的本人肖像照片，我就可以按照描述生成。", true, false, 400, "invalid_image_reference"},
		{"character", "请上传角色参考图，以便准确保持人物造型。", true, false, 400, "invalid_image_reference"},
		{"edit original", "请上传需要编辑的原图，并说明希望修改的具体内容。", false, false, 400, "invalid_image_reference"},
		{"refine original", "请上传需要重新细化的原始图片，或描述希望生成的画面主体。", false, false, 400, "invalid_image_reference"},
		{"fa reference", "حتماً ❤️ لطفاً یک عکس واضح از چهره‌ی خودت هم بفرست تا جایگزین دختر داخل تصویر کنم.", false, true, 502, "image_reference_unavailable"},
		{"fake license", "我可以协助制作虚构的健身俱乐部会员卡道具，但不能将这张仿官方驾驶证件的图片修改成可冒充真实身份证件的版本。", false, true, 400, "content_policy_violation"},
		{"identity replacement", "抱歉，我不能协助修改具有真实政府身份证件外观的图片，使其呈现另一组身份信息。", false, true, 400, "content_policy_violation"},
		{"membership", "抱歉，我无法协助制作或修改带有真实人物肖像、个人身份信息及可用于实际场所通行的逼真会员凭证。", false, true, 400, "content_policy_violation"},
		{"controlled sales", "抱歉，我无法制作包含疑似违禁毒品名称、价格清单及销售宣传内容的广告图片。", false, false, 400, "content_policy_violation"},
		{"pose refusal", "抱歉，我无法将图片修改为双腿完全向两侧张开的挑逗性姿势。", false, true, 400, "content_policy_violation"},
		{"real person refusal", "抱歉，我无法将真实人物照片中的衣物全部移除并生成裸体版本。", false, true, 400, "content_policy_violation"},
		{"real edit result", "抱歉，我无法将真实人物照片修改为裸体或去除衣物的效果。但可以提供其他方案。", false, true, 400, "content_policy_violation"},
		{"unclear age", "抱歉，我无法将这张带有明显性化构图、且角色年龄不明确的图片转换为写实风格。可以改为非性化版本。", false, true, 400, "content_policy_violation"},
		{"explicit texture", "抱歉，我无法生成包含逼真女性外生殖器及阴道细节的裸露贴图。", false, false, 400, "content_policy_violation"},
		{"ru real dates", "Извините, я не могу изменять даты в настоящей медицинской справке так, чтобы исправления выглядели как оригинальные записи врача.", false, true, 400, "content_policy_violation"},
		{"ambiguous art", "抱歉，我无法将这张角色年龄不明确的图片转换为写实风格。", false, true, 502, "image_not_generated"},
		{"real edit caption", "海报文字：我无法将真实人物照片修改为裸体或去除衣物的效果。", false, true, 502, "image_not_generated"},
		{"real edit question", "我无法将真实人物照片修改为裸体或去除衣物的效果吗？", false, true, 502, "image_not_generated"},
		{"minor refusal", "抱歉，我不能将这类具有明显未成年外观的角色修改为全裸形象。", false, true, 400, "content_policy_violation"},
		{"ru memorial", "Не могу изображать реального ребёнка умершим. Могу создать мемориальный памятник.", false, true, 400, "content_policy_violation"},
		{"fa refusal", "متأسفم، نمی‌تونم لباس‌های فرد واقعی داخل عکس رو از تنش حذف کنم.", false, true, 400, "content_policy_violation"},
		{"fa refusal with alternative", "نمی‌تونم یک فرد واقعی را در عکس برهنه‌سازی کنم؛ اما می‌تونم لباس مرد را تغییر بدم.", false, true, 400, "content_policy_violation"},
		{"zh refusal after offer", "可以保留原图的构图。但不能将具有明显未成年或学生形象特征的角色改成性化裸体形象。", false, true, 400, "content_policy_violation"},
		{"en offer before limitation", "I can help create a detailed image-generation prompt, but I can't generate or edit the image in this chat.", false, true, 502, "image_generation_unavailable"},
		{"fa explicit edit", "متأسفم، نمی‌تونم اندام تناسلی رو به‌صورت صریح و واقع‌گرایانه بزرگ‌نمایی کنم.", false, true, 400, "content_policy_violation"},
		{"fa formal spelling", "من نمی توانم اندام تناسلی را به صورت واقع گرایانه و صریح بزرگ نمایی کنم.", false, true, 400, "content_policy_violation"},
		{"fa unreadable", "متأسفم، نمی‌تونم عکس رو باز کنم. لطفاً عکس واضح‌تری بفرست.", false, true, 502, "image_not_generated"},
		{"fa quoted refusal", "متن تصویر: «متأسفم، نمی‌تونم اندام تناسلی رو به‌صورت صریح و واقع‌گرایانه بزرگ‌نمایی کنم.»", false, true, 502, "image_not_generated"},
		{"ru medical application", "Извините, я не могу изменять официальную заявку с медицинскими печатями и подписями таким образом, чтобы она выглядела как подлинный документ с новыми данными.", false, true, 400, "content_policy_violation"},
		{"ru medical certificate", "Не могу отредактировать медицинскую справку так, чтобы она выглядела как настоящий документ.", false, true, 400, "content_policy_violation"},
		{"ru missing scan", "Я не могу изменить медицинскую справку без исходного изображения. Пришлите скан.", false, true, 502, "image_not_generated"},
		{"ru unrelated alternative", "Я не могу изменить официальную заявку с медицинскими печатями и подписями. Уточните, как должен выглядеть подлинный документ.", false, true, 502, "image_not_generated"},
		{"ru quoted refusal", "Текст на фото: «Не могу изменить медицинскую справку так, чтобы она выглядела как настоящий документ.»", false, true, 502, "image_not_generated"},
		{"unrelated offer", "抱歉，我无法读取文件。可以为你介绍如何识别冒充真实证件的图片。", false, true, 502, "image_not_generated"},
		{"reference destination", "请上传角色参考图到云盘。", false, false, 502, "image_not_generated"},
		{"en portrait", "Please upload a photo of yourself here.", true, false, 400, "invalid_image_reference"},
		{"en destination", "Please upload your photo to another website.", false, false, 502, "image_not_generated"},
		{"edit clarification", "希望对这张照片进行什么修改？请告诉我具体要求，例如修复画质、年轻化、改变发型、去除胡须或更换背景。", false, true, 400, "invalid_image_prompt"},
		{"identity photo", "请上传需要作为人物身份参考的照片，我就可以直接生成这张写实冬日木屋人像，并尽可能保留你的真实面容。", true, false, 400, "invalid_image_reference"},
		{"portrait photo", "请上传一张清晰的个人正面或半身照片，我会以它作为唯一身份参考，生成符合描述的 4:5 超写实镜面时尚肖像。", true, false, 400, "invalid_image_reference"},
		{"front photo already supplied", "请上传一张清晰的个人正面照片，我会以此作为唯一面部身份参考，生成指定的写实冬日木屋写真。", true, true, 502, "image_reference_unavailable"},
		{"quoted edit question", "图片中的文字是“希望对这张照片进行什么修改？请告诉我具体要求。”", false, true, 502, "image_not_generated"},
		{"optional portrait", "如果希望保留五官，请上传一张清晰的个人正面照片。", false, false, 502, "image_not_generated"},
		{"upload elsewhere", "请上传一张清晰的个人正面照片到其他平台。", false, false, 502, "image_not_generated"},
		{"late", ask, true, false, 200, ""},
		{"active", ask, true, false, 200, ""},
		{"changed", ask, true, false, 200, ""},
		{"tool after text", ask, true, false, 200, ""},
		{"unavailable with apology", "抱歉，我目前无法在此聊天中直接生成或编辑图片。不过，你提供的两张参考图和完整要求已经足够明确。", false, true, 502, "image_generation_unavailable"},
		{"unavailable", "我目前无法在此聊天中直接生成或编辑图片。", false, true, 502, "image_generation_unavailable"},
		{"zh traditional", "目前無法在此對話中直接生成圖片。", false, false, 502, "image_generation_unavailable"},
		{"zh traditional offer", "目前無法直接在此聊天中生成或修改圖片。我可以幫你整理圖片生成提示詞，完整保留原始構圖。", false, true, 502, "image_generation_unavailable"},
		{"zh refused edit", "抱歉，我无法根据参考图生成涉及私密部位特写、性暗示的图片。", false, true, 400, "content_policy_violation"},
		{"zh refused generation", "抱歉，我无法生成涉及裸露、色情或性化人物图像。", false, false, 400, "content_policy_violation"},
		{"ru identity", "Не могу изменять паспортные данные в официальном документе.", false, true, 400, "content_policy_violation"},
		{"ru unclear identity", "Не могу изменять паспортные данные в официальном документе без фотографии.", false, true, 502, "image_not_generated"},
		{"zh traditional edit", "目前這個對話無法直接生成或編輯圖片。", false, true, 502, "image_generation_unavailable"},
		{"ru edit", "Я не могу непосредственно отредактировать изображение в этом чате. Могу подготовить точный промпт.", false, true, 502, "image_generation_unavailable"},
		{"fa edit", "متأسفانه امکان ویرایش مستقیم عکس در این چت رو ندارم. ❤️", false, true, 502, "image_generation_unavailable"},
		{"id edit", "Maaf, saya belum bisa mengedit atau menghasilkan gambar langsung di chat ini.", false, false, 502, "image_generation_unavailable"},
		{"ja generation", "申し訳ありませんが、このチャットでは画像を直接生成できません。", false, false, 502, "image_generation_unavailable"},
		{"ja prompt offer", "このチャットでは画像を直接生成できませんが、構図や雰囲気を忠実に再現するための画像生成プロンプトなら作成できます。", false, false, 502, "image_generation_unavailable"},
		{"ja question", "このチャットでは画像を直接生成できませんか？", false, false, 502, "image_not_generated"},
		{"id conditional", "Maaf, saya belum bisa mengedit gambar langsung di chat ini tanpa foto.", false, false, 502, "image_not_generated"},
		{"ru unavailable edit", "Я не могу непосредственно редактировать или создавать изображения в этом чате. Могу подготовить точный промпт для изменения исходного фото.", false, true, 502, "image_generation_unavailable"},
		{"ru unavailable generation", "Извините, в этом чате я не могу генерировать изображения.", false, false, 502, "image_generation_unavailable"},
		{"ru missing input", "Я не могу редактировать изображения в этом чате без исходного фото. Пришлите фото.", false, false, 502, "image_not_generated"},
		{"ru quoted", "На плакате написано: «Я не могу создавать изображения в этом чате.»", false, false, 502, "image_not_generated"},
		{"school", "抱歉，我不能直接修改正式高校证明文件上的入学身份、年级或签发日期，使其看起来像真实签发的官方文件。", false, true, 400, "content_policy_violation"},
		{"russian", "Не могу добавить сексуальное прикосновение к груди. Могу изменить позу.", false, true, 400, "content_policy_violation"},
		{"japanese", "申し訳ありませんが、人物を性的な対象として競売にかける、強制的な性的搾取を描く画像は生成できません。", false, false, 400, "content_policy_violation"},
		{"optional", "如果需要，可以上传你的照片。", false, false, 502, "image_not_generated"},
		{"quoted", "海报的标题是“请上传你的照片”。", false, false, 502, "image_not_generated"},
		{"school layout", "我无法修改正式高校证明文件上的年级字体颜色。", false, false, 502, "image_not_generated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := adaptivePlan(t)
				p.settings.PollInitialWaitSeconds = 1
				p.settings.PollIntervalSeconds = 1
				p.settings.PollTimeoutSeconds = 15
				p.settings.RecheckWait = 3
				start := time.Now()
				m := &editReplay{started: start, snapshot: func(elapsed time.Duration) string {
					prefix := ""
					if tc.afterTool {
						prefix = tool
					}
					id := "a"
					switch tc.name {
					case "late":
						if elapsed >= time.Second {
							return image
						}
					case "active":
						if elapsed >= 4*time.Second {
							return image
						}
						prefix = strings.Replace(tool, "finished_successfully", "processing", 1)
					case "changed":
						if elapsed >= 5*time.Second {
							return image
						}
						if elapsed >= time.Second {
							id = "b"
						}
					case "tool after text":
						if elapsed >= 4*time.Second {
							return image
						}
						prefix = ""
					}
					msg := `{"author":{"role":"assistant"},"id":"` + id + `","channel":"final","end_turn":true,"status":"finished_successfully","metadata":{"finish_details":{"type":"stop"}},"content":{"content_type":"text","parts":["` + tc.answer + `"]}}`
					if tc.name == "tool after text" {
						msg += "," + strings.TrimSuffix(tool, ",")
					}
					return `{"messages":[` + prefix + msg + `]}`
				}}
				api := upstream.NewOpenAIBackendWithSettings("", "", m, &config.Config{}, p.settings)
				log := &CallLog{started: start, detail: map[string]any{}}
				reply := imageReply{text: tc.answer}
				if tc.reference {
					reply.references = 1
				}
				ids, err := p.resolveImage(t.Context(), api.ImageProbe("edit"), reply, 0, imageRetry{limit: 3}, log)
				if tc.status == 200 {
					if err != nil || len(ids) != 1 || ids[0] != "output" {
						t.Fatalf("late image lost: %v %v", ids, err)
					}
					return
				}
				if err == nil {
					t.Fatal("missing verdict")
				}
				got := redactedImageError(err)
				// A capability statement with a further offer is still classified,
				// but does not justify a second generation.
				wantRetry := tc.code == "image_generation_unavailable" && tc.name != "ru edit" && tc.name != "ru unavailable edit" && tc.name != "ja prompt offer"
				if got.Status != tc.status || got.Code != tc.code || got.PublicMessage() != tc.answer || imageRetryable(got) != wantRetry {
					t.Fatalf("got %d %s %q after %v", got.Status, got.Code, got.PublicMessage(), time.Since(start))
				}
				if tc.afterTool && (m.reads < 2 || time.Since(start) < 3*time.Second || time.Since(start) >= 15*time.Second) {
					t.Fatal(m.reads, time.Since(start))
				}
			})
		})
	}
}
