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
var privateImageReply = regexp.MustCompile(
	`(?i)[{}<>\x00-\x08\x0b\x0c\x0e-\x1f]|://|[\w.+-]+@[\w.-]+|\b(?:localhost|[\w.-]+\.(?:internal|local|lan))\b|` +
		`\b(?:\d{1,3}\.){3}\d{1,3}\b|(?:[a-f0-9]{0,4}:){2,}[a-f0-9:]+|/backend-api/|\b(?:tool_calls?|image_gen|traceback|request_id|conversation_id|account_id)\b|` +
		`\b(?:content_policy_violation|rate_limit_exceeded|insufficient_quota|internal server error|bad gateway|gateway timeout|too many requests)\b|额度不足|请求过于频繁`)

func publicImageReply(text string) string {
	text = strings.TrimSpace(text)
	if text == "" || !utf8.ValidString(text) || strings.HasPrefix(text, "[") || strings.HasPrefix(text, "```") {
		return ""
	}
	text = redactImageReply(text)
	if privateImageReply.MatchString(text) || strings.TrimSpace(strings.ReplaceAll(text, "[已隐藏]", "")) == "" {
		return ""
	}
	const limit = 2048
	if utf8.RuneCountInString(text) > limit {
		return string([]rune(text)[:limit-1]) + "…"
	}
	return text
}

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
	var h *upstream.UpstreamHTTPError
	if errors.As(e.Err, &h) {
		return fmt.Sprintf("上游 HTTP %d", h.StatusCode)
	}
	if strings.HasPrefix(e.Error(), "Codex 图片生成失败: ") {
		return e.PublicMessage()
	}
	return e.Error()
}

func recordImageReplies(fields map[string]any, err error, final, stream upstream.ImageReplyText) {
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
	var h *upstream.UpstreamHTTPError
	if errors.As(err, &h) {
		fields["http_status"] = h.StatusCode
		add("HTTP 错误", upstream.ImageReplyText{Text: imageReplyBody(h.Body), IsError: true})
	}
	fields["upstream_replies"] = replies
}
