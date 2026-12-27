package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/basketikun/chatgpt2api/internal/upstream"
)

const imageReplyLimit = 8192

var imageReplySecrets = []*regexp.Regexp{
	regexp.MustCompile(`(?im)\b(?:set-cookie|cookie|authorization|proxy-authorization)\s*:\s*[^\r\n]+`),
	regexp.MustCompile(`(?i)\bbearer\s+[\w./+=~-]+|\bbasic\s+[\w/+=]{16,}|\bsk-[a-z0-9_-]{8,}|\beyJ[\w-]+\.[\w-]+\.[\w-]+`),
	regexp.MustCompile(`(?i)\b(?:authorization|cookie|(?:access|refresh|id|session)[_-]?token|token|password|secret|api[_-]?key|signature|sig|x-amz-signature|x-goog-signature)["']?\s*[:=]\s*(?:"[^"\r\n]*"|'[^'\r\n]*'|[^\s&,;]+)`),
	regexp.MustCompile(`(?i)data:[^,\s]+;base64,[a-z0-9+/=_-]+|(?:sediment|file-service)://\S+|[a-z0-9+/_=-]{256,}`),
}

func redactImageReply(text string) string {
	text = redactProxyCredentials(text)
	for _, pattern := range imageReplySecrets {
		text = pattern.ReplaceAllString(text, "[已隐藏]")
	}
	return text
}

// Keep structured payloads, internal endpoints and operational diagnostics
// out of client errors even if they appear inside an assistant message.
var imageReplyURL = regexp.MustCompile(`(?i)https?://[^\s，。！？、；<>“”]+`)
var sandboxImageFileLink = regexp.MustCompile(`(?i)\[[^\]\r\n]{1,128}\]\(sandbox:/mnt/data/[^/\\()\r\n]{1,190}\.(?:png|webp|jpe?g)\)`)
var imageReplyBadge = regexp.MustCompile(`(?i)</?badge\s*>`)
var privateImageReply = regexp.MustCompile(
	`(?i)[{}<>\x00-\x08\x0b\x0c\x0e-\x1f]|://|[\w.+-]+@[\w.-]+|\b(?:localhost|[\w.-]+\.(?:internal|local|lan))\b|` +
		`\b(?:\d{1,3}\.){3}\d{1,3}\b|(?:[a-f0-9]{0,4}:){2,}[a-f0-9:]+|/backend-api/|\b(?:tool_calls?|image_gen|traceback|request_id|conversation_id|account_id)\b|` +
		`\b(?:content_policy_violation|rate_limit_exceeded|insufficient_quota|internal server error|bad gateway|gateway timeout)\b|(?:[a-z]:[\\/]|/(?:home|var|etc|tmp|root|data|usr|opt|mnt)/)|\b(?:account|organization|workspace|project|user|org)[-_](?:id|[a-z0-9]{8,})\b|(?:账号|账户|组织|用户)(?:编号|ID)`)

func publicImageReply(text string) string {
	text = strings.TrimSpace(text)
	if text == "" || !utf8.ValidString(text) || strings.HasPrefix(text, "[") || strings.HasPrefix(text, "```") {
		return ""
	}
	text = sandboxImageFileLink.ReplaceAllString(text, "[上游临时图片链接已隐藏]")
	text = imageReplyBadge.ReplaceAllString(text, "")
	text = imageReplyURL.ReplaceAllString(redactImageReply(text), "[已隐藏]")
	if privateImageReply.MatchString(text) || imageOperationalReply.MatchString(text) || strings.TrimSpace(strings.ReplaceAll(text, "[已隐藏]", "")) == "" {
		return ""
	}
	const limit = 2048
	if utf8.RuneCountInString(text) > limit {
		return string([]rune(text)[:limit-1]) + "…"
	}
	return text
}

// A visible assistant message can also contain service diagnostics.
var imageOperationalReply = regexp.MustCompile(`(?i)\b(?:proxy error|upstream error|failed to connect|stack trace|database error|internal error|access token|refresh token|api key)\b|(?:代理|数据库)(?:服务器)?(?:连接|错误|异常)|(?:账号|账户)(?:已被|已)?(?:封禁|禁用|过期|异常)|(?:内部错误|内部服务异常)`)

func imageReplyBody(body string) string {
	var data any
	if json.Unmarshal([]byte(body), &data) == nil {
		return upstream.ImageErrorText(data)
	}
	raw := strings.TrimSpace(body)
	if strings.HasPrefix(raw, "<") || strings.HasPrefix(raw, "{") || strings.HasPrefix(raw, "[") || !utf8.ValidString(body) {
		return ""
	}
	return body
}

// Only the admin detail event carries the bounded body. Keep ordinary log
// fields, retry summaries and client errors free of raw upstream payloads.
func imageLogError(e *ImageError) string {
	if isConnectionReset(e.Err) {
		return connectionResetLabel
	}
	var h *upstream.UpstreamHTTPError
	if errors.As(e.Err, &h) {
		if e.Code == "image_upload_rate_limited" {
			return "参考图上传限流（上游 HTTP 429）"
		}
		return fmt.Sprintf("上游 HTTP %d", h.StatusCode)
	}
	return e.Error()
}

func (p imagePlan) recordImageReplies(fields map[string]any, err error, final, stream upstream.ImageReplyText) {
	var h *upstream.UpstreamHTTPError
	if errors.As(err, &h) {
		fields["http_status"] = h.StatusCode
	}
	if !p.settings.LogReplies {
		fields["reply_logging_disabled"] = true
		return
	}
	replies := make([]map[string]any, 0, 3)
	add := func(source string, r upstream.ImageReplyText) {
		if strings.TrimSpace(r.Text) == "" {
			return
		}
		text := redactImageReply(r.Text)
		item := map[string]any{"source": source, "chars": utf8.RuneCountInString(r.Text)}
		if text != r.Text {
			item["redacted"] = true
		}
		count := 0
		for offset := range text {
			if count == imageReplyLimit {
				text = text[:offset]
				item["truncated"] = true
				break
			}
			count++
		}
		item["text"] = text
		if r.Assistant {
			item["role"], item["content_type"] = "assistant", "text"
		}
		if r.Status != "" {
			item["status"] = r.Status
		}
		if r.Finish != "" {
			item["finish"] = r.Finish
		}
		if r.Partial {
			item["partial"] = true
		}
		if r.IsError {
			item["is_error"] = true
		}
		replies = append(replies, item)
	}
	add("会话回复", final)
	if stream.Text != final.Text {
		add("流式回复", stream)
	}
	if final.ToolError != final.Text && final.ToolError != stream.Text {
		add("工具错误", upstream.ImageReplyText{Text: final.ToolError, IsError: true})
	}
	if h != nil {
		add("HTTP 错误", upstream.ImageReplyText{Text: imageReplyBody(h.Body), IsError: true})
	}
	fields["upstream_replies"] = replies
}

// Only attach text from the same failed attempt. Keep the underlying error
// available for retry, quota, status mapping and diagnostics.
func withImageReply(err error, text, source string) error {
	if err == nil {
		return nil
	}
	var existing *imageReplyError
	if errors.As(err, &existing) {
		return err
	}
	if message := publicImageReply(text); message != "" {
		return &imageReplyError{error: err, message: message, source: source}
	}
	return err
}

// A later error classification must not discard a verified assistant
// message or promote diagnostic text from LastReply to a public answer.
func reclassifyImageReply(previous, cause error) error {
	var reply *imageReplyError
	if errors.As(previous, &reply) && reply.source == "AI 最终回复" && !errors.Is(previous, errImagePromptEcho) {
		return &imageReplyError{error: cause, message: reply.message, source: reply.source}
	}
	return cause
}

// Diagnostic payloads are not assistant messages. Accept a human-readable
// explanation only for an identified image business error.
var imageBusinessText = regexp.MustCompile(`(?i)(?:图片|图像|参考图|原图|提示词|安全策略|内容政策|内容安全|审核|图生图|生图|额度|请求过于频繁|\b(?:image|images|prompt|mask|content policy|safety policy|rate limit|quota|moderation|resolution|aspect ratio)\b)`)
var imageDiagnosticText = regexp.MustCompile(`(?i)(?:\b(?:debug|trace|exception|stack|internal|failed to connect|database|proxy|authorization|password|secret|token|cookie|upstream|backend|organization|account|workspace|billing|balance|api key)\b|内部|余额|账号|账户|密钥|令牌|代理|数据库|[\\/]|[a-f0-9]{24,})`)

func withBusinessReply(err error, text string) error {
	switch {
	case errors.Is(err, upstream.ErrImagePolicy), errors.Is(err, upstream.ErrImagePrompt),
		errors.Is(err, upstream.ErrImageReference), errors.Is(err, upstream.ErrImageCapability),
		errors.Is(err, upstream.ErrImageInput), errors.Is(err, upstream.ErrImageRateLimit), errors.Is(err, upstream.ErrImageQuota):
		if imageBusinessText.MatchString(text) && !imageDiagnosticText.MatchString(imageReplyURL.ReplaceAllString(text, "")) {
			return withImageReply(err, text, "上游错误说明")
		}
	}
	return err
}

func withStreamReply(err error, r upstream.ImageReplyText) error {
	if r.Partial || err == nil {
		return err
	}
	if !r.Assistant {
		if r.IsError {
			return withBusinessReply(err, r.Text)
		}
		return err
	}
	if r.Status != "finished_successfully" || (r.Finish != "stop" && r.Finish != "content_filter" && !(r.IsError && r.Finish == "")) {
		return err
	}
	// A completion from a different stage must never replace a later
	// transport error or a different final verdict.
	text := strings.TrimSpace(r.Text)
	switch {
	case errors.Is(err, upstream.ErrImagePolicy) && (finalImageRefusal(r) || r.Finish == "content_filter" || imageRefusal(text)):
	case errors.Is(err, errImageQuotaText) && imageQuotaDenied(text):
	case errors.Is(err, upstream.ErrImageRateLimit) && imageLimitReply.MatchString(text):
	case errors.Is(err, upstream.ErrImageReference) && badReferenceReply.MatchString(text):
	case errors.Is(err, upstream.ErrImagePrompt) && clarifyImagePrompt.MatchString(text):
	default:
		return err
	}
	return withImageReply(err, text, "AI 流式回复")
}
