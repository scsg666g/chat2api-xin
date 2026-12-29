package handler

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/basketikun/chatgpt2api/internal/upstream"
	"github.com/gin-gonic/gin"
)

func isV1(c *gin.Context) bool {
	path := c.Request.URL.Path
	return path == "/v1" || strings.HasPrefix(path, "/v1/")
}

// A6 reads error.code on OpenAI routes and error.type on Messages.
// Keep the old detail.error field for clients handling local input failures.
func writeV1Error(c *gin.Context, status int, code, message string, param any) {
	if c.Request != nil && c.Request.URL.Path == "/v1/messages" {
		body := gin.H{"type": "error", "error": gin.H{"type": code, "message": message}}
		if c.Writer.Written() {
			writeAnthropic(c, "error", body)
		} else {
			c.JSON(status, body)
		}
		return
	}
	body := gin.H{"error": gin.H{"code": code, "type": code, "message": message, "param": param}}
	if c.Writer.Written() {
		if c.Request.URL.Path == "/v1/responses" {
			body["type"] = "error"
			body["code"], body["message"], body["param"] = code, message, param
		}
		writeSSE(c, body)
		return
	}
	if status == 400 || status == 401 {
		body["detail"] = gin.H{"error": message}
	}
	c.JSON(status, body)
}

// Never send transport errors, upstream bodies or account details to callers.
func writeV1Failure(c *gin.Context, status int, err error) {
	var tooLarge *http.MaxBytesError
	var remote *upstream.UpstreamHTTPError
	var transport net.Error
	switch {
	case errors.As(err, &tooLarge) || status == 413:
		writeV1Error(c, 413, "context_too_large", "上传内容超过大小限制", nil)
	case status == 400:
		writeV1Error(c, 400, "invalid_request", err.Error(), nil)
	case status == 401:
		writeV1Error(c, 401, "invalid_api_key", "API 密钥无效或已失效", nil)
	case status == 404:
		writeV1Error(c, 404, "upstream_model_or_endpoint_not_found", "请求的模型或接口不存在", nil)
	case errors.Is(err, service.ErrNoTextAccount):
		writeV1Error(c, 503, "merchant_temporarily_unavailable", "当前没有可用的模型服务，请稍后重试", nil)
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &transport) && transport.Timeout():
		writeV1Error(c, 504, "upstream_timeout", "上游响应超时，请稍后重试", nil)
	case errors.Is(err, upstream.ErrTokenInvalidated):
		writeV1Error(c, 502, "merchant_key_invalid", "上游认证失败，请联系服务提供方", nil)
	case errors.As(err, &remote):
		switch remote.StatusCode {
		case 429:
			writeV1Error(c, 429, "rate_limited", "上游请求频率受限，请稍后重试", nil)
		case 408, 504:
			writeV1Error(c, 504, "upstream_timeout", "上游响应超时，请稍后重试", nil)
		case 401:
			writeV1Error(c, 502, "merchant_key_invalid", "上游认证失败，请联系服务提供方", nil)
		default:
			writeV1Error(c, 502, "upstream_unavailable", "上游服务暂时不可用，请稍后重试", nil)
		}
	default:
		writeV1Error(c, status, "upstream_unavailable", "服务暂时不可用，请稍后重试", nil)
	}
}

// Translate only at the HTTP boundary. Service codes still drive retries,
// diagnostics, quota accounting and image history.
func imageResponseCode(status int, code string, param any) (int, string) {
	switch code {
	case "content_policy_violation":
		return 400, code
	case "invalid_image_request":
		if param == "model" {
			return 404, "upstream_model_or_endpoint_not_found"
		}
		return 400, "upstream_rejected_request_parameter"
	case "invalid_image_prompt", "invalid_image_reference", "upstream_prepare_rejected":
		return 400, "upstream_rejected_request_parameter"
	case "image_capability_mismatch":
		return 422, "upstream_image_capability_mismatch"
	case "image_upload_too_large":
		return 413, "context_too_large"
	case "insufficient_quota":
		return 429, "upstream_quota_exhausted"
	case "upstream_auth_failed":
		return 502, "merchant_key_invalid"
	case "no_authorized_image_account":
		return 403, "model_not_allowed"
	}
	switch status {
	case 429:
		return status, "rate_limited"
	case 504:
		return status, "upstream_timeout"
	case 0:
		return 502, "upstream_unavailable"
	}
	if status >= 500 {
		return status, "upstream_unavailable"
	}
	return status, code
}

func writeImageError(c *gin.Context, err error) {
	var failure *service.ImageError
	if !errors.As(err, &failure) || failure == nil || failure.Status == 0 {
		writeV1Error(c, 502, "upstream_unavailable", "图片服务暂时不可用，请稍后重试", nil)
		return
	}
	status, code := imageResponseCode(failure.Status, failure.Code, failure.Param)
	if errors.Is(failure.Err, upstream.ErrImageMessageTooLong) {
		code = "context_too_large"
	}
	if failure.RetryAfter > 0 {
		c.Header("Retry-After", strconv.Itoa(failure.RetryAfter))
	}
	writeV1Error(c, status, code, failure.PublicMessage(), failure.Param)
}
