package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/basketikun/chatgpt2api/internal/upstream"
	"github.com/gin-gonic/gin"
)

func TestWriteImageErrorPolicy(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/edits", nil)
	failure := &service.ImageError{
		Err: upstream.ErrImagePolicy, Status: http.StatusBadRequest,
		Type: "invalid_request_error", Code: "content_policy_violation",
		AccountEmail: "private@example.invalid", ConversationID: "private-id",
	}
	writeImageError(c, fmt.Errorf("private detail: %w", failure))
	var body struct {
		Error map[string]any `json:"error"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	param, present := body.Error["param"]
	if recorder.Code != 400 || body.Error["code"] != failure.Code || body.Error["type"] != failure.Code ||
		!present || param != nil || body.Error["message"] != "图片请求未通过内容安全审核，请调整提示词或参考图片后重试" ||
		strings.Contains(recorder.Body.String(), "private") {
		t.Fatalf("unexpected response: %d %s", recorder.Code, recorder.Body)
	}
	if failure.Error() != upstream.ErrImagePolicy.Error() {
		t.Fatal("public response changed the diagnostic message")
	}
}

func TestWriteImageErrorPrivateDetails(t *testing.T) {
	gin.SetMode(gin.TestMode)
	raw := errors.New("private storage path /data/private.png for private@example.invalid")
	for _, err := range []error{
		raw,
		&service.ImageError{Err: raw, Code: "image_save_failed"},
		&service.ImageError{Err: raw, Code: "unexpected_failure"},
		&service.ImageError{Err: raw, Code: "invalid_image_request", Param: "image"},
	} {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		writeImageError(c, err)
		if recorder.Code != http.StatusBadGateway || strings.Contains(recorder.Body.String(), "private") {
			t.Fatalf("unexpected response: %d %s", recorder.Code, recorder.Body)
		}
	}
}

func TestWriteImageErrorPrepareRejected(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	writeImageError(context, &service.ImageError{
		Err:    errors.New(`/backend-api/f/conversation/prepare failed: HTTP 422: {"detail":"Invalid conversation body"}`),
		Status: http.StatusBadRequest,
		Type:   "invalid_request_error",
		Code:   "upstream_prepare_rejected",
	})
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d", recorder.Code)
	}
	var body struct {
		Error struct {
			Message string `json:"message"`
			Code    string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error.Code != "upstream_rejected_request_parameter" {
		t.Fatalf("code = %q", body.Error.Code)
	}
	if strings.Contains(body.Error.Message, "backend-api") || strings.Contains(body.Error.Message, "Invalid conversation body") {
		t.Fatalf("message leaks upstream detail: %q", body.Error.Message)
	}
	if !strings.Contains(body.Error.Message, "参考图片") || strings.Contains(body.Error.Message, "上游") {
		t.Fatalf("message should explain the reference image limit: %q", body.Error.Message)
	}
}

func TestWriteImageErrorKeepsCooldownPrivate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	retryAt := time.Date(2026, 12, 10, 7, 22, 5, 0, time.UTC)
	for _, tc := range []struct{ code, kind, want, message string }{
		{"image_upload_rate_limited", "rate_limit_error", "rate_limited", "参考图片上传暂时受限，请稍后重试"},
		{"insufficient_quota", "insufficient_quota", "upstream_quota_exhausted", "当前图片生成额度暂时不足，请稍后重试"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			e := &service.ImageError{
				Err: errors.New("号池预计 2026-12-10 15:22:05（北京时间）后可重试"), Status: http.StatusTooManyRequests,
				Type: tc.kind, Code: tc.code, RetryAt: retryAt,
			}
			writeImageError(c, fmt.Errorf("internal: %w", e))
			if recorder.Code != http.StatusTooManyRequests || recorder.Header().Values("Retry-After") != nil {
				t.Fatalf("status = %d, Retry-After = %q", recorder.Code, recorder.Header().Get("Retry-After"))
			}
			var body struct{ Error service.ImageErrorBody }
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || body.Error.Message != tc.message ||
				body.Error.Code != tc.want || body.Error.Type != tc.want || strings.Contains(recorder.Body.String(), "2026-12-10") {
				t.Fatalf("unexpected response: %s", recorder.Body)
			}
			if !e.RetryAt.Equal(retryAt) {
				t.Fatal("internal cooldown changed")
			}
		})
	}
}

func TestPartialImageResponse(t *testing.T) {
	response := gin.H{"data": []string{"ok"}}
	addPartialImages(response, 2, 1, []service.ImageFailure{
		{Index: 0, Status: 400, Error: service.ImageErrorBody{Code: "invalid_image_prompt", Type: "invalid_request_error", Param: "prompt", Message: "请标明位置。"}},
	})
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.JSON(200, response)
	var body struct {
		Partial   bool `json:"partial"`
		Completed int  `json:"completed_count"`
		Errors    []struct {
			Index  int
			Status int `json:"http_status"`
			Error  struct{ Message, Code string }
		}
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || !body.Partial || body.Completed != 1 || len(body.Errors) != 1 || body.Errors[0].Status != 400 || body.Errors[0].Error.Message != "请标明位置。" || body.Errors[0].Error.Code != "upstream_rejected_request_parameter" {
		t.Fatal(recorder.Body)
	}
}

func TestWriteImageErrorRetryAfterAndQuotaMessage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	writeImageError(context, &service.ImageError{
		Err:        errors.New(`/backend-api/files failed: HTTP 429: throttled`),
		Status:     http.StatusTooManyRequests,
		Type:       "insufficient_quota",
		Code:       "insufficient_quota",
		RetryAfter: 1860,
	})
	if recorder.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d", recorder.Code)
	}
	if got := recorder.Header().Get("Retry-After"); got != "1860" {
		t.Fatalf("Retry-After = %q, want 1860", got)
	}
	var body struct {
		Error struct {
			Message string `json:"message"`
			Code    string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error.Code != "upstream_quota_exhausted" || body.Error.Message != "no available image quota" {
		t.Fatalf("unexpected body: %+v", body.Error)
	}
}

func TestWriteImageErrorNoAuthorizedAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	writeImageError(context, &service.ImageError{
		Err:    errors.New("no available image account for authorized plans/routes"),
		Status: http.StatusForbidden,
		Type:   "permission_error",
		Code:   "no_authorized_image_account",
	})
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", recorder.Code)
	}
	if got := recorder.Header().Get("Retry-After"); got != "" {
		t.Fatalf("Retry-After = %q, want empty", got)
	}
	var body struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Code    string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error.Code != "model_not_allowed" || body.Error.Type != "model_not_allowed" || body.Error.Message != "no available image account for authorized plans/routes" {
		t.Fatalf("unexpected body: %+v", body.Error)
	}
}
