package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

// Only report numeric values or a fixed description. Arbitrary strings from
// clients must never end up in the log summary or in an error response.
func invalidCount(message string) *service.ImageError {
	return &service.ImageError{Status: http.StatusBadRequest, Type: "invalid_request_error",
		Code: "invalid_image_request", Param: "n", Err: errors.New(message)}
}

func parseImageCount(raw any, format string) (int, error) {
	limit := service.MaxImageCount
	if strings.EqualFold(strings.TrimSpace(format), "svg") {
		limit = 1
	}
	badType := func() error {
		return invalidCount(fmt.Sprintf("图片数量 n 必须是 1–%d 的整数", limit))
	}
	var count int64
	switch v := raw.(type) {
	case nil:
		return 1, nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Trunc(v) != v || math.Abs(v) > 1<<53 {
			return 0, badType()
		}
		count = int64(v)
	case json.Number:
		return parseImageCount(v.String(), format)
	case string:
		v = strings.TrimSpace(v)
		if v == "" {
			return 1, nil
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return 0, badType()
		}
		count = n
	default:
		return 0, badType()
	}
	// Legacy clients serialize an omitted count as zero.
	if count == 0 {
		return 1, nil
	}
	if count < 1 || count > int64(limit) {
		return 0, invalidCount(fmt.Sprintf("图片数量 n=%d 超出范围，允许 1–%d 张", count, limit))
	}
	return int(count), nil
}

func jsonImageCount(body map[string]any) (int, error) {
	format, _ := body["output_format"].(string)
	return parseImageCount(body["n"], format)
}

func (h *AIHandler) rejectImageInput(c *gin.Context, summary string, started time.Time, failure *service.ImageError) {
	ctx := c.Request.Context()
	call := h.logs.NewCallLog(ctx, identity(c), c.Request.URL.Path, "", summary, "", started)
	call.SaveImageInputFailure(ctx, failure)
	if failure.Param == "n" {
		// Keep detail.error for older clients alongside the structured API error.
		c.JSON(failure.Status, gin.H{
			"detail": gin.H{"error": failure.Error()},
			"error":  gin.H{"message": failure.Error(), "type": failure.Type, "param": failure.Param, "code": failure.Code},
		})
	} else if failure.Status == http.StatusBadRequest {
		writeError(c, failure.Status, failure.Err)
	} else {
		writeImageError(c, failure)
	}
}
