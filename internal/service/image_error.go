package service

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/upstream"
)

const imageSaveFailureMessage = "保存图片结果失败，请稍后重试"

const connectionResetLabel = "连接被对端重置"

// Inspect the transport cause, never the text of an upstream response.
func isConnectionReset(err error) bool {
	// Winsock returns WSAECONNRESET (10054) instead of the POSIX errno.
	return errors.Is(err, syscall.ECONNRESET) || runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(10054))
}

func recordConnectionReset(fields map[string]any, err error) {
	if isConnectionReset(err) {
		fields["network_error"] = connectionResetLabel
	}
}

var errImagePromptEcho = fmt.Errorf("仅复述提示词：%w", upstream.ErrImageNotGenerated)
var errImageDeclined = fmt.Errorf("%s：%w", unspecifiedRefusal, upstream.ErrImageNotGenerated)

var fileLimitMessage = regexp.MustCompile(`(?i)^(?:value error,\s*)?too many files,\s*a maximum of ([1-9][0-9]{0,5}) is allowed[.!]?$`)

// Only a submission error can establish a file limit. Do not infer one
// from a prompt, an assistant reply, the output count or an opaque 422.
func classifyImageFileLimit(err error, references int, fields map[string]any) error {
	var h *upstream.UpstreamHTTPError
	if !errors.As(err, &h) || h.StatusCode != http.StatusUnprocessableEntity {
		return err
	}
	match := fileLimitMessage.FindStringSubmatch(strings.TrimSpace(imageReplyBody(h.Body)))
	if match == nil {
		return err
	}
	limit, _ := strconv.Atoi(match[1]) // at most six decimal digits
	fields["reference_count"], fields["file_limit"] = references, limit
	if references <= limit {
		// The upstream may have counted additional files. Repeating the
		// submission won't help, but the caller's input is not at fault.
		return &ImageError{Status: 502, Type: "server_error", Code: "image_file_limit_mismatch",
			Err: errors.New("上游报告文件数量超限，参考图数量未超限")}
	}
	hint := fmt.Sprintf("输入文件数量超过限制，最多允许%d个文件，请减少文件数量后重试。", limit)
	return &ImageError{Status: 400, Type: "invalid_request_error", Code: "invalid_image_request",
		Param: "image", Err: errors.New(hint), inputHint: hint}
}

// Preserve the upstream cause for retry decisions and diagnostic summaries.
type imageReplyError struct {
	error
	message string
	source  string
}

func (e *imageReplyError) Unwrap() error { return e.error }

// ImageInputError accepts only local validation messages, never raw upstream errors.
func ImageInputError(param, hint string) *ImageError {
	var field any
	if param != "" {
		field = param
	}
	code := "invalid_image_request"
	switch param {
	case "image", "mask":
		code = "invalid_image_reference"
	case "prompt":
		code = "invalid_image_prompt"
	}
	return &ImageError{
		Status: 400, Type: "invalid_request_error", Code: code, Param: field,
		Err: errors.New(hint), inputHint: hint,
	}
}

// PublicMessage is shared by image API responses and new studio tasks.
// Keep Error() for diagnostics. Unknown failures can contain private request data.
func (e *ImageError) PublicMessage() string {
	message, _ := e.publicHint()
	return message
}

func (e ImageError) withResponseSettings(s config.ImageSettings) *ImageError {
	e.responseMode, e.responseLimit = s.ErrorMode, s.ErrorMaxChars
	e.policyHint, e.modelReply = s.PolicyHint, s.ModelExplanation
	return &e
}

func (e *ImageError) publicHint() (string, string) {
	message, source := e.responseHint()
	if e != nil && e.batchSummary != "" {
		message = e.batchSummary + message
	}
	limit := config.DefaultImageErrorMaxChars
	if e != nil && e.responseLimit >= 64 && e.responseLimit <= 2048 {
		limit = e.responseLimit
	}
	if utf8.RuneCountInString(message) > limit {
		message = string([]rune(message)[:limit-1]) + "…"
	}
	return message, source
}

func (e *ImageError) responseHint() (string, string) {
	// Never expose account-specific recovery windows, even in redacted mode.
	if e == nil || e.Status == http.StatusTooManyRequests {
		return e.defaultMessage(), "系统提示"
	}
	if e.inputHint != "" {
		return e.inputHint, "本地校验"
	}
	if errors.Is(e.Err, errReplyRuleBlocked) {
		return "模型回复命中本地拦截规则，未生成图片", "本地回复规则"
	}
	if e.responseMode == config.ImageErrorStandard {
		return e.defaultMessage(), "系统提示"
	}
	var reply *imageReplyError
	hasReply := errors.As(e.Err, &reply)
	if errors.Is(e.Err, errImagePromptEcho) && (e.responseMode != config.ImageErrorRedacted || !hasReply) {
		return "模型仅复述了原提示词，未返回图片。", "智能分类 · 提示词复述"
	}
	if !hasReply {
		return e.defaultMessage(), "系统提示"
	}
	// These messages were already replaced by fixed templates at the
	// decision point (e.g. a follow-up widget), not supplied by the model.
	if reply.source == "系统提示" {
		return reply.message, reply.source
	}
	switch e.Code {
	case "image_not_generated", "invalid_image_reference", "invalid_image_prompt",
		"invalid_image_request", "content_policy_violation", "image_capability_mismatch",
		"image_generation_unavailable", "image_reference_unavailable":
	case "upstream_error":
		if !errors.Is(e.Err, errImageTechnical) {
			return e.defaultMessage(), "系统提示"
		}
	default:
		return e.defaultMessage(), "系统提示"
	}
	if e.responseMode == config.ImageErrorRedacted {
		return reply.message, reply.source
	}
	if reply.source == "AI 最终回复" || reply.source == "AI 流式回复" {
		if e.Code == "content_policy_violation" {
			if reply.source == "AI 最终回复" && e.policyHint == config.ImagePolicyAdvice && shareableSessionText(reply.message) {
				return reply.message, reply.source
			}
			if message, label := policyExplanation(reply.message, e.policyHint); message != "" {
				return message, reply.source + " · " + label
			}
			if reply.source == "AI 最终回复" && e.policyHint == config.ImagePolicyReason {
				if first, _ := replySentence(reply.message); shareableSessionText(first) {
					return first, reply.source + " · 拒绝说明"
				}
			}
		} else if e.modelReply && !errors.Is(e.Err, errTextOnlyPrompt) {
			if reply.source == "AI 最终回复" && shareableSessionText(reply.message) {
				return reply.message, reply.source
			}
			if message := modelFailureExplanation(e, reply.message); message != "" {
				return message, reply.source + " · 失败说明"
			}
		}
	}
	return e.classifiedHint(reply.message)
}

// Only classify the opening of a confirmed text response. An incidental
// keyword in a prompt, caption or later paragraph is not a reliable reason.
var (
	translationHeading = regexp.MustCompile(`(?i)^[#* \t]*(?:提示词[ \t]*[（(](?:中文|英文)?翻译[）)]|(?:以下是|这是)?(?:提示词的?)?(?:中文翻译|英文翻译|翻译结果|翻译后的提示词)|translated prompt\b|prompt translation\b)`)
	promptHeading      = regexp.MustCompile(`(?i)^[#* \t]*(?:(?:以下是|这是)?(?:优化后|改写后|润色后)的提示词|(?:正向|优化)?提示词[：:]|(?:optimized |revised |positive )?prompt[：:]|正向提示词[（(])`)
	storyboardHeading  = regexp.MustCompile(`(?i)^[#* \t]*(?:分镜(?:脚本|设计|表)?|镜头[一1]|storyboard|shot 1|раскадровка|кадр 1)(?:[：: \t*\r\n]|$)`)
	analysisHeading    = regexp.MustCompile(`(?i)^[#* \t]*(?:(?:图片|图像|画面)分析|image analysis\b)(?:[：: \t*\r\n]|$)`)
	editAreaHint       = regexp.MustCompile(`(?i)修改(?:的)?区域|标明位置|修改哪个区域|(?:area|region) to (?:edit|modify)`)
)

// All outputs are local constants. Classification must not change the error
// code, retry decision, quota accounting, or policy verdict.
func (e *ImageError) classifiedHint(text string) (string, string) {
	switch e.Code {
	case "image_not_generated":
		switch {
		case errors.Is(e.Err, errImageDeclined):
			return "模型拒绝执行本次请求，未说明具体原因。", "智能分类 · 模型拒绝执行"
		case technicalImageFailure.MatchString(withoutApology(text)):
			return "图片生成服务暂时出现异常，请稍后重试。", "智能分类 · 生图服务异常"
		case sceneFollowup.MatchString(withoutApology(text)):
			return "本次模型仅追问了场景，未生成图片。请明确人物互动和场景并要求直接出图。", "智能分类 · 场景追问"
		case translationHeading.MatchString(text):
			return "本次仅返回了文字内容，未生成图片。请明确要求直接生成图片，避免仅翻译或整理提示词。", "智能分类 · 提示词翻译"
		case promptHeading.MatchString(text), draftReplyHeading.MatchString(text):
			return "本次仅返回了提示词，未生成图片。请直接描述需要生成的画面。", "智能分类 · 提示词整理"
		case storyboardHeading.MatchString(text):
			return "模型只返回了分镜文字，没有生成图片。可指定其中一个镜头并要求直接出图。", "智能分类 · 分镜脚本"
		case analysisHeading.MatchString(text):
			return "本次仅返回了图片分析结果，未生成新图片。请明确说明需要生成或修改的内容。", "智能分类 · 图片分析"
		default:
			return "模型只返回了文字，未生成图片。", "智能分类 · 仅返回文字"
		}
	case "invalid_image_reference":
		switch requestedMaterial(text) {
		case sourceImages:
			return "未收到需要编辑的源图片。请将原图作为参考图片上传后重试。", "智能分类 · 缺少源图片"
		case secondPhoto:
			return "请同时上传两张参考图片，并说明各自的用途。", "智能分类 · 缺少第二张参考图"
		case videoFrame:
			return "请从视频中截取清晰的人物画面，作为参考图片上传。", "智能分类 · 缺少视频截图"
		case photo:
			return "请提供需要编辑或用于参考的图片。", "智能分类 · 缺少参考图"
		}
		return "无法使用参考图片，请检查图片格式或重新上传。", "智能分类 · 参考图无效"
	case "image_generation_unavailable":
		return "当前会话暂时无法生成或编辑图片，请稍后重试。", "智能分类 · 生图能力不可用"
	case "image_reference_unavailable":
		if requestedMaterial(text).isDocument() {
			return "已收到参考图片，但未能确认所需文档内容。请将关键文字粘贴到提示词中。", "智能分类 · 文档内容未识别"
		}
		return "已收到参考图片，但本次未能使用。请稍后重试或重新上传清晰的原图。", "智能分类 · 参考图未识别"
	case "invalid_image_prompt":
		switch material := requestedMaterial(text); {
		case errors.Is(e.Err, errTextOnlyPrompt):
			return e.defaultMessage(), "智能分类 · 仅要求文字"
		case material == secondDocument:
			return "请在提示词中补充第二份文档的文字，或上传对应页面的清晰截图。", "智能分类 · 缺少第二份文档"
		case material == document:
			return "请将文档中的关键文字粘贴到提示词中，或上传对应页面的清晰截图。", "智能分类 · 缺少文档"
		case clarifyImageScene.MatchString(text):
			return "请说明参考图中的人物应如何同框，包括场景、位置或互动方式。", "智能分类 · 合成场景"
		case editAreaHint.MatchString(text):
			return "请明确描述需要修改的图片区域。", "智能分类 · 修改区域"
		case clarifyImageEdit.MatchString(text):
			return "请说明希望对图片进行哪些修改。", "智能分类 · 修改要求"
		case clarifyImageTheme.MatchString(text):
			return "请补充需要生成的图片主题后重新提交。", "智能分类 · 图片主题"
		default:
			return "请补充具体的画面描述或修改要求后重新提交。", "智能分类 · 提示词"
		}
	case "content_policy_violation":
		return e.defaultMessage(), "智能分类 · 安全审核"
	}
	return e.defaultMessage(), "系统提示"
}

func (e *ImageError) defaultMessage() string {
	const fallback = "图片生成失败，请稍后重试"
	if e == nil {
		return fallback
	}
	if errors.Is(e.Err, errTextOnlyPrompt) {
		return errTextOnlyPrompt.Error()
	}
	switch e.Code {
	case "content_policy_violation":
		return "图片请求未通过内容安全审核，请调整提示词或参考图片后重试"
	case "invalid_image_reference":
		return "参考图片无效，请检查图片格式或重新上传"
	case "invalid_image_prompt":
		return "请提供有效的图片生成提示词"
	case "image_capability_mismatch":
		return "当前模型不支持请求的图片能力"
	case "invalid_image_request":
		if errors.Is(e.Err, upstream.ErrImageMessageTooLong) {
			return "提交的消息过长，请精简提示词或减少参考图片后重试"
		}
		return "图片请求参数无效，请检查参考图片及请求参数"
	case "image_generation_unavailable":
		return "当前会话暂时无法生成或编辑图片"
	case "image_reference_unavailable":
		return "已收到参考图，但模型未能使用，请稍后重试"
	case "image_not_generated":
		return "本次未生成图片，请调整提示词后重试"
	case "upstream_prepare_rejected":
		return "图片请求未通过校验，请尝试减少参考图片数量或稍后重试"
	case "image_rate_limited":
		return "图片生成请求暂时受限，请稍后重试"
	case "image_upload_rate_limited":
		return "参考图片上传暂时受限，请稍后重试"
	case "no_authorized_image_account":
		return "no available image account for authorized plans/routes"
	case "rate_limit_exceeded":
		return "The upstream image service is rate limited. Please retry later."
	case "insufficient_quota":
		if e.RetryAfter > 0 {
			return "no available image quota"
		}
		return "当前图片生成额度暂时不足，请稍后重试"
	case "upstream_image_poll_rate_limited":
		return "图片结果查询暂时受限，请稍后重试"
	case "upstream_auth_failed":
		return "图片服务上游认证失败，请稍后重试或联系服务提供方"
	case "image_file_limit_mismatch":
		return "图片服务报告文件数量超限，但已提交的参考图数量未超限，请联系服务提供方"
	case "image_stream_error":
		return "图片生成连接中断，暂时无法确认生成结果"
	case "image_poll_timeout":
		return "等待图片结果超时，暂时无法确认生成结果"
	case "upstream_timeout", "request_budget_exceeded", "request_deadline_exceeded":
		return "图片请求处理超时，请稍后重试"
	case "insufficient_retry_budget":
		return "剩余时间不足以重新生成图片"
	case "admin_cancelled", "request_context_cancelled":
		return "请求已取消"
	case "image_upload_too_large":
		return "上传内容超过大小限制，请缩小图片后重试"
	case "image_temp_storage_full", "image_temp_storage_error":
		return "暂时无法处理上传的图片，请稍后重试"
	case "image_download_failed":
		return "获取图片结果失败，请稍后重试"
	case "image_save_failed":
		return imageSaveFailureMessage
	default:
		return fallback
	}
}

// ImageFailure contains only client-visible fields. Index is zero-based in
// the original request, even when successful results have been compacted.
type ImageFailure struct {
	Index  int            `json:"index"`
	Status int            `json:"http_status"`
	Error  ImageErrorBody `json:"error"`
}

type ImageErrorBody struct {
	Message string `json:"message"`
	Code    string `json:"code"`
	Type    string `json:"type"`
	Param   any    `json:"param"`
}

func (e *ImageError) failure(index int) ImageFailure {
	return ImageFailure{Index: index, Status: e.Status, Error: ImageErrorBody{Message: e.PublicMessage(), Code: e.Code, Type: e.Type, Param: e.Param}}
}

func (e *ImageError) logHint(detail map[string]any) {
	detail["public_message"], detail["message_source"] = e.publicHint()
}
