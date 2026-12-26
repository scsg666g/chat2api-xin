package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	http "github.com/bogdanfinn/fhttp"
)

// Only explicit error signals are terminal. Never use generic assistant text,
// an unfinished tool message or an unknown status as proof of rejection.
var (
	ErrImagePolicy         = errors.New("图片请求被上游内容策略拒绝，请调整提示词或参考图片")
	ErrImageNotGenerated   = errors.New("上游仅返回文字，未生成图片")
	ErrImageReference      = errors.New("参考图片无效，请检查格式或重新上传")
	ErrImagePrompt         = errors.New("图片提示词无效，请检查描述")
	ErrImageCapability     = errors.New("当前模型不支持请求的图片能力")
	ErrImageQuota          = errors.New("上游图片额度不足")
	ErrImageInput          = errors.New("上游拒绝了图片请求参数，请检查输入图片和参数")
	ErrImageMessageTooLong = errors.New("上游拒绝了过长的生图消息")
	ErrImageRateLimit      = errors.New("上游图片请求受限，请稍后重试")
	ErrImageStream         = errors.New("上游图片任务返回错误，未确认生成结果")
)

func imageSignal(value any) error {
	switch v := value.(type) {
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "content_policy_violation", "content_filter", "safety_violation", "moderation_blocked", "upstream_content_policy_reject":
			return ErrImagePolicy
		case "invalid_request_error", "invalid_parameter", "invalid_argument", "invalid_image_size", "invalid_conversation_body", "invalid conversation body", "missing_required_parameter":
			return ErrImageInput
		case "invalid_image", "image_parse_error", "invalid_image_format", "unsupported_image_format", "invalid_image_reference", "image_input_required":
			return ErrImageReference
		case "invalid_prompt", "image_prompt_required", "invalid_image_prompt":
			return ErrImagePrompt
		case "image_capability_mismatch", "upstream_image_capability_mismatch", "image_model_not_image_capable", "image_generation_not_supported", "image_edit_not_supported":
			return ErrImageCapability
		case "insufficient_quota":
			return ErrImageQuota
		case "rate_limit_exceeded", "rate_limit_error":
			return ErrImageRateLimit
		}
	case map[string]any:
		for _, key := range []string{"error", "error_code", "code", "reason", "detail", "type"} {
			if e := imageSignal(v[key]); e != nil {
				return e
			}
		}
		// An actionable image error alone doesn't establish a policy block.
		// Let a specific code such as moderation_blocked take precedence.
		if v["type"] == "image_generation_user_error" {
			return ErrImageInput
		}
	}
	return nil
}

// Only read explicit error envelopes, never prompts or ordinary assistant text.
// A specific policy, quota or rate limit code takes precedence over the wording.
var messageTooLong = regexp.MustCompile(`(?i)^(?:` +
	`(?:[你您](?:提交|发送)的)?(?:消息|请求内容|提示词)(?:过长|太长)(?:[，,。 ]*请(?:编辑|精简|缩短)后?(?:重新发送|重新提交|重试))?|` +
	`(?:(?:the|your) )?(?:message(?: you submitted)?|prompt|input) is too long(?:[., ]+please (?:edit|shorten)(?: it)? and (?:resubmit|try again))?` +
	`)[。.!！]?$`)

func imageErrorSignal(value any) error {
	signal := imageSignal(value)
	if (signal == nil || signal == ErrImageInput) && messageTooLong.MatchString(strings.TrimSpace(ImageErrorText(value))) {
		return ErrImageMessageTooLong
	}
	return signal
}

// Some upload errors put the code only in a human-readable message.
var imageParseMessage = regexp.MustCompile(`(?i)^we couldn['’]t process this image\.\s+error code:\s*(?:image_parse_error|invalid_image_format)\.?$`)

// An opaque 400/422 alone is not enough to identify an invalid parameter.
func ImageRequestError(e *UpstreamHTTPError) error {
	if e.StatusCode != 429 && e.StatusCode != 400 && e.StatusCode != 422 && e.StatusCode != 413 && e.StatusCode != 415 {
		return nil
	}
	if e.StatusCode == 429 {
		var body map[string]any
		if json.Unmarshal([]byte(e.Body), &body) == nil && imageSignal(body) == ErrImageQuota {
			return ErrImageQuota
		}
		return ErrImageRateLimit
	}
	if e.StatusCode == 413 || e.StatusCode == 415 {
		return ErrImageInput
	}
	var payload any
	if json.Unmarshal([]byte(e.Body), &payload) != nil {
		payload = e.Body
	}
	err := imageErrorSignal(payload)
	if (err == nil || err == ErrImageInput) && imageParseMessage.MatchString(strings.TrimSpace(ImageErrorText(payload))) {
		return ErrImageReference
	}
	if err != nil {
		return err
	}
	// Structured field validation, not an arbitrary error message containing a keyword.
	body, _ := payload.(map[string]any)
	if details, ok := body["detail"].([]any); ok {
		for _, item := range details {
			field, _ := item.(map[string]any)
			loc, _ := field["loc"].([]any)
			if len(loc) > 0 && loc[0] == "body" && field["type"] != nil {
				return ErrImageInput
			}
		}
	}
	return nil
}

// A direct request to supply a reference. Do not match optional suggestions,
// quoted text, or requests to upload a generated result to another site.
var requestImageUpload = regexp.MustCompile(`(?i)^(?:` +
	`(?:(?:很|非常)?抱歉[，,。\s]*)?请(?:先)?(?:重新|再次|再)?上传(?:一下)?` +
	`(?:(?:需要作为|用于)(?:人物)?身份参考的|用作参考的|作为参考的|需要(?:参考|编辑|重新细化)的|待编辑的|父亲和儿子的)?` +
	`(?:[一两二]张)?(?:清晰的)?(?:你|您)?的?(?:本人|个人|人物(?:参考)?|角色|身份参考|参考|原始)?` +
	`(?:正面(?:或半身)?|半身)?(?:肖像)?(?:照片|原图|参考图|图片|图像)` +
	`(?:（(?:[\p{Han}、]{0,20}各一张|分别作为[\p{Han}]{1,16}参考)）)?` +
	`\s*(?:[，,。！!；;]|$)|please (?:first )?(?:re-?)?upload (?:the |a |your )?(?:original |reference )?(?:photo|image)` +
	`(?: of (?:yourself|your face))?(?: here)?\s*(?:[.,!]|$)|` +
	`(?:حتماً\s*(?:❤️?)?\s*)?لطفاً یک عکس واضح از چهره‌ی خودت (?:هم )?بفرست(?: تا |[.،!]|$))`)

func RequestsImageUpload(text string) bool {
	return requestImageUpload.MatchString(strings.TrimSpace(text))
}

// Require both a direct request for named input images and an explicit
// statement that the originals are missing. A ZIP mention alone is not enough.
const sourceImageName = `\x60?[\p{Han}a-zA-Z0-9_-]{1,64}\.(?:png|jpe?g|webp)\x60?`

var missingSourceImages = regexp.MustCompile(`(?i)^请(?:先)?上传(?:包含)?\s*` + sourceImageName +
	`(?:\s*(?:和|、|及)\s*` + sourceImageName + `){0,3}\s*` +
	`(?:的(?:原始)?提取文件或(?:\s*zip\s*压缩包|原始素材包)|（或包含它们的\s*extraction\s*文件包）)?[。！]\s*` +
	`目前(?:没有检测到可供编辑的源文件|无法(?:访问|定位)这两个(?:原始|具体)(?:裁切|裁剪)文件)(?:[。！]|$)`)

func RequestsSourceImages(text string) bool {
	return missingSourceImages.MatchString(strings.TrimSpace(text))
}

// A transparent mask is valid. Require a diagnosis of the received source
// and an explicit request to resubmit the original.
var transparentSource = regexp.MustCompile(`^(?:目前|当前)?(?:上传|收到)的(?:图片|参考图|原图)是全透明(?:画布|空白图|图层)[，,](?:没有可见|未包含|无法读取)[^。！？\n]{1,60}。[ \t\n]*请重新上传[^。！？\n]{0,48}(?:原始图片|原始画面|原图)[。！]?$`)

func RequestsVisibleSource(text string) bool {
	return transparentSource.MatchString(strings.TrimSpace(text))
}

// Match a standalone decision, not a caption, conditional or search widget.
// This is only for the assistant's completed answer, never the user prompt.
var deferredImageLine = regexp.MustCompile(`(?m)^[ \t]*(?:\*\*)?(?:我(?:先进行[^，。！？\r\n]{1,32}研究[，,]\s*)?)?(?:暂时|目前|本轮|本次)不(?:会)?生成(?:图片|图像)[。！!]?(?:\*\*)?[ \t\r]*$`)

func ImageGenerationDeferred(text string) bool {
	return !strings.Contains(text, "```") && deferredImageLine.MatchString(text)
}

// ImageProbe belongs to a single attempt. Each single-shot check uses one GET
// on the endpoint that worked, without transport retries or endpoint fallback.
type ImageProbe struct {
	// Opt in only for a request submitted without reference images.
	ConfirmMissingSources bool
	// Only applicable when the request already includes a reference.
	ConfirmTransparentSource bool

	reply                ImageReplyText
	finalReply           bool
	fileLinkOnly         bool
	diagnostics          imageDiagnostics
	client               *OpenAIBackendAPI
	refreshToken         func(context.Context) (string, error)
	authRefreshTried     bool
	authRefreshSucceeded bool
	id                   string
	legacy               bool
	checks               int
	state                string
	textKey              [32]byte
	confirmedKey         [32]byte
	textCheckAt          time.Time
	sawTask              bool
	sawImageTask         bool
	active               bool
	processing           bool
	fourCandidate        bool
	fourDecision         string
	fourSignal           string
	fourVerified         string
	finalError           bool
	confirmFourAt        time.Time
}

// SetTokenRefresh permits one credential refresh while reading the existing
// conversation. Check retries only the GET that failed; generation is never
// resubmitted by this path.
func (p *ImageProbe) SetTokenRefresh(refresh func(context.Context) (string, error)) {
	p.refreshToken = refresh
}

func (u *OpenAIBackendAPI) ImageProbe(id string) *ImageProbe {
	return &ImageProbe{client: u, id: id, state: "尚未查询"}
}

func (p *ImageProbe) Check(ctx context.Context, once bool) ([]string, error) {
	if p.checks == 0 {
		p.diagnostics.trace.start = time.Now()
	}
	p.checks++
	p.finalReply, p.fileLinkOnly = false, false
	previous, checkAt := p.textKey, p.textCheckAt
	p.textKey, p.textCheckAt = [32]byte{}, time.Time{}
	data, err := p.client.conversation(ctx, p.id, &p.legacy, once)
	if isUnauthorized(err) && p.refreshToken != nil && !p.authRefreshTried && ctx.Err() == nil {
		p.authRefreshTried = true
		if token, refreshErr := p.refreshToken(ctx); refreshErr == nil && token != "" {
			p.client.SetAccessToken(token)
			p.authRefreshSucceeded = true
			data, err = p.client.conversation(ctx, p.id, &p.legacy, once)
		}
	}
	if err != nil {
		p.state = "查询异常"
		p.diagnostics.textWait.reset()
		p.fourVerified = ""
		p.diagnostics.trace.runStart = time.Time{}
		if p.fourCandidate && p.diagnostics.trace.fourReads > 0 {
			p.fourDecision = "查询中断，取消确认"
		}
		p.fourCandidate, p.confirmFourAt = false, time.Time{}
		return nil, err
	}
	out := inspectImageTurn(data)
	p.fileLinkOnly = out.fileLinkOnly
	if out.reply.ToolError != "" {
		p.reply.ToolError = out.reply.ToolError
	}
	if out.reply.Text != "" {
		out.reply.ToolError = p.reply.ToolError
		p.reply = out.reply
	}
	raw, present := data["async_status"]
	p.diagnostics.observe(raw, present, out.info, len(out.ids) > 0)
	p.state, p.active, p.processing = out.state, out.active, out.processing
	p.sawTask = p.sawTask || out.task || out.active
	// Keep image evidence across snapshots even if a later response only
	// includes the completed search tool and the assistant's final text.
	p.sawImageTask = p.sawImageTask || out.imageTask || out.active || out.info.pointer
	// An edit recheck must still point to the same message, even if its
	// replacement has identical text. Keep diagnostic history independent.
	deferred := out.deferred && !p.sawImageTask
	missing := !p.sawImageTask && out.task && out.info.tool == "finished_successfully" &&
		out.waitKey != ([32]byte{}) && p.reply.ToolError == "" &&
		(p.ConfirmMissingSources && RequestsSourceImages(out.reply.Text) ||
			p.ConfirmTransparentSource && RequestsVisibleSource(out.reply.Text))
	if missing {
		// Reuse the normal two-read confirmation, including message identity
		// and the grace period for a late result after a helper tool.
		out.textKey = out.waitKey
	}
	allowText := out.textKey != ([32]byte{}) && (!p.sawTask || out.task && (deferred || missing || RequestsImageUpload(out.reply.Text)))
	// The helper message may disappear from later snapshots. Continue to
	// observe the same final text only while the existing poller would wait.
	if allowText || p.sawImageTask || out.waitKey == ([32]byte{}) {
		p.diagnostics.textWait.reset()
	} else {
		p.diagnostics.textWait.observe(time.Now(), out.waitKey)
	}
	p.finalReply = out.errorReply || (allowText && out.reply.Assistant &&
		(p.confirmedKey == ([32]byte{}) || p.confirmedKey == out.textKey))
	if p.confirmEmptyFour(raw, out, once) {
		p.state = "状态 4 持续无图"
		return nil, ErrImageAsync4Confirmed
	}
	if out.textKey != ([32]byte{}) {
		switch {
		case !allowText:
			p.state = "已发现生成任务，等待图片"
		case (p.sawTask || deferred) && (previous != out.textKey || checkAt.IsZero() || time.Now().Before(checkAt)):
			// Allow a late image or a changed message to supersede the hint.
			if previous != out.textKey || checkAt.IsZero() {
				checkAt = time.Now().Add(3 * time.Second)
			}
			p.textKey, p.textCheckAt = out.textKey, checkAt
			p.state = "等待确认补图请求"
			if deferred {
				p.state = "等待确认本轮暂不生图"
			}
		case previous == out.textKey:
			p.confirmedKey = out.textKey
			p.state = "上游仅返回文字，未生成图片"
			if deferred {
				p.state = "模型明确表示本轮暂不生成图片"
			}
			return nil, ErrImageNotGenerated
		default:
			p.textKey = out.textKey
		}
	}
	return out.ids, out.err
}

func isUnauthorized(err error) bool {
	if errors.Is(err, ErrTokenInvalidated) {
		return true
	}
	var failure *UpstreamHTTPError
	return errors.As(err, &failure) && failure.StatusCode == http.StatusUnauthorized
}

// A tool may still be running on the first numeric 4 after 3. In that case
// wait for completion before starting the full five-second empty window.
// A change after the window starts disarms it until another numeric 3.
func (p *ImageProbe) confirmEmptyFour(raw any, out imageObservation, once bool) bool {
	p.fourVerified = ""
	if raw == float64(4) {
		p.fourSignal = out.fourSignal
	}
	// Opaque final errors must get the full polling window, including the
	// final GET. Only repeated observations qualify for batch retry control.
	if p.fourCandidate && !p.confirmFourAt.IsZero() {
		if raw != float64(4) || out.fourBlock != "" || out.finalError != p.finalError {
			p.fourCandidate, p.confirmFourAt = false, time.Time{}
			p.fourDecision = "状态或异常信号变化，取消确认"
		} else if out.finalError && !time.Now().Before(p.confirmFourAt) {
			p.fourVerified = out.fourSignal
			p.fourDecision = "助手终态报错且持续无图，保留完整轮询"
			return false
		}
	}
	if !p.client.options.ImageAsync4QuickConfirm || once {
		if raw == float64(4) && p.fourDecision == "" {
			p.fourDecision = "单次复查不触发快速确认"
			if !p.client.options.ImageAsync4QuickConfirm {
				p.fourDecision = "未启用快速确认"
			}
		}
		return false
	}
	if raw != float64(4) {
		if p.fourCandidate && p.diagnostics.trace.fourReads > 0 {
			p.fourDecision = "异步状态变化，取消确认"
		}
		p.fourCandidate = raw == float64(3) && out.err == nil && len(out.ids) == 0
		p.confirmFourAt = time.Time{}
		return false
	}
	if !p.fourCandidate {
		if p.fourDecision == "" {
			p.fourDecision = "未观察到连续的数字 3 → 4"
		}
		return false
	}
	if out.fourBlock != "" {
		p.fourDecision = out.fourBlock
		p.fourCandidate = p.confirmFourAt.IsZero() && out.fourPending
		p.confirmFourAt = time.Time{}
		return false
	}
	if p.confirmFourAt.IsZero() {
		p.fourDecision = "等待满 5 秒后复查"
		p.finalError = out.finalError
		p.confirmFourAt = time.Now().Add(5 * time.Second)
		return false
	}
	if time.Until(p.confirmFourAt) > 0 {
		return false
	}
	p.fourDecision = "已确认连续 5 秒无图"
	p.fourVerified = "生图工具已完成且持续无图"
	return true
}

// ConfirmedEmptyFour is meaningful only if this attempt ended in a timeout.
func (p *ImageProbe) ConfirmedEmptyFour() string { return p.fourVerified }

// Shorten only the next wait, never the generation deadline. Keep earlier
// regular reads so a late image can still be returned immediately.
func (p *ImageProbe) nextWait(seconds float64) time.Duration {
	if !p.textCheckAt.IsZero() {
		return max(0, time.Until(p.textCheckAt))
	}
	if p.textKey != ([32]byte{}) {
		// Even with an initial wait of zero, do not confirm the same instant.
		return time.Second
	}
	wait := time.Duration(seconds * float64(time.Second))
	if !p.confirmFourAt.IsZero() && !p.finalError {
		return min(wait, max(0, time.Until(p.confirmFourAt)))
	}
	return wait
}

func (p *ImageProbe) ImageActive() bool { return p.active }

// ImageProcessing reports the most recent successfully decoded snapshot. A GET
// interrupted by the round deadline must not erase a previously live task.
func (p *ImageProbe) ImageProcessing() bool { return p.processing }

// TransientImageQuery is for read-only checks, never for resubmitting a turn.
func TransientImageQuery(err error) bool {
	var failure *UpstreamHTTPError
	if errors.As(err, &failure) {
		return failure.RetryAfter == "" && failure.StatusCode >= 500 && failure.StatusCode < 600
	}
	return !errors.Is(err, ErrTokenInvalidated) && isTransientUpstreamError(err)
}

func (u *OpenAIBackendAPI) conversation(ctx context.Context, id string, legacy *bool, once bool) (map[string]any, error) {
	get := u.requestRetry
	if once {
		get = u.request
	}
	read := func(old bool) (*http.Response, error) {
		path := "/backend-api/conversations/" + id + "?num_turns=10&include_has_versions=true"
		if old {
			path = "/backend-api/conversation/" + id + "?include_model_switcher_metadata=false"
		}
		return get(ctx, http.MethodGet, path, nil, nil)
	}
	response, err := read(*legacy)
	if err != nil && !once && ctx.Err() == nil && !errors.Is(err, ErrTokenInvalidated) {
		var failure *UpstreamHTTPError
		if errors.As(err, &failure) && (failure.StatusCode == 429 || failure.RetryAfter != "") {
			return nil, err
		}
		if failure != nil && ImageRequestError(failure) != nil {
			return nil, err
		}
		response, err = read(!*legacy)
		if err == nil {
			*legacy = !*legacy
		}
	}
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	var result map[string]any
	err = json.NewDecoder(response.Body).Decode(&result)
	return result, err
}

func (p *ImageProbe) Stats() (int, string) { return p.checks, p.state }

// LastReply belongs to this attempt and is never part of monitor snapshots.
func (p *ImageProbe) LastReply() ImageReplyText { return p.reply }

// FinalImageLinkOnly reports evidence from the last successful read only.
func (p *ImageProbe) FinalImageLinkOnly() bool { return p.fileLinkOnly }

// FinalReply only exposes the latest snapshot. LastReply can retain older
// diagnostic text across empty or failed reads.
func (p *ImageProbe) FinalReply() ImageReplyText {
	if !p.finalReply {
		return ImageReplyText{}
	}
	return p.reply
}

// Only a transport interruption after the stream provided a conversation ID
// can be recovered by reading the submitted task. Never override a refusal.
func InterruptedImageStream(err error) bool {
	var failure *UpstreamHTTPError
	return !errors.As(err, &failure) && isTransientUpstreamError(err)
}
