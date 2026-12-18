package service

import (
	"errors"
	"time"
)

const imageSaveFailureMessage = "保存图片结果失败，请稍后重试"

// Preserve the upstream cause for retry decisions and diagnostic summaries.
type imageReplyError struct {
	error
	message string
}

func (e *imageReplyError) Unwrap() error { return e.error }

func imageInputError(status int, param, hint string) *ImageError {
	return &ImageError{
		Status: status, Type: "invalid_request_error", Code: "invalid_image_request", Param: param,
		Err: errors.New(hint), inputHint: hint,
	}
}

// PublicMessage is shared by image API responses and new studio tasks.
// Keep Error() for diagnostics. Unknown failures can contain private request data.
func (e *ImageError) PublicMessage() string {
	const fallback = "图片生成失败，请稍后重试"
	if e == nil {
		return fallback
	}
	if e.inputHint != "" {
		return e.inputHint
	}
	var reply *imageReplyError
	if (e.Code == "content_policy_violation" || e.Code == "image_not_generated" || errors.Is(e.Err, errTextOnlyPrompt)) && errors.As(e.Err, &reply) {
		return reply.message
	}
	if errors.Is(e.Err, errTextOnlyPrompt) {
		return errTextOnlyPrompt.Error()
	}
	switch e.Code {
	case "content_policy_violation":
		return "图片请求未通过内容安全审核，请调整提示词或参考图片后重试"
	case "invalid_image_request":
		return "图片请求参数无效，请检查参考图片及请求参数"
	case "image_not_generated":
		return "未生成图片，请重新描述图片生成需求"
	case "upstream_prepare_rejected":
		return "图片请求未通过校验，请尝试减少参考图片数量或稍后重试"
	case "image_rate_limited":
		return "当前图片生成请求受限，请稍后重试"
	case "image_upload_rate_limited":
		return "参考图片上传已达上限" + imageRetryHint(e.RetryAt)
	case "insufficient_quota":
		return "当前图片生成额度不足" + imageRetryHint(e.RetryAt)
	case "upstream_image_poll_rate_limited":
		return "图片结果查询受限，请稍后再试"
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

func imageRetryHint(at time.Time) string {
	if at.IsZero() {
		return "，请稍后重试"
	}
	return "，预计 " + at.In(imageQuotaClockZone).Format("2006-01-02 15:04:05") + "（北京时间）后可重试"
}
