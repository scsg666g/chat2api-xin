package handler

import (
	"errors"
	"net/http"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

type LogHandler struct{ service *service.LogService }

func NewLogHandler(service *service.LogService) *LogHandler { return &LogHandler{service: service} }
func (h *LogHandler) RegisterRoutes(router *gin.RouterGroup) {
	router.GET("/logs", h.list)
	router.POST("/logs/delete", h.deleteMany)
	router.POST("/logs/delete-range", h.deleteRange)
}
func (h *LogHandler) list(c *gin.Context) {
	page, size := intQuery(c.Query("page"), 1), intQuery(c.Query("page_size"), 20)
	page, size = max(page, 1), min(max(size, 1), 100)
	items, total, err := h.service.List(c.Request.Context(), c.Query("start_date"), c.Query("end_date"), page, size)
	result := make([]LogResponse, 0, len(items))
	for _, item := range items {
		omitImageReplies(item.Detail)
		result = append(result, toLogResponse(item))
	}
	writeResult(c, gin.H{"items": result, "total": total, "page": page, "page_size": size}, err)
}

// List rows come from fresh JSON-decoded records. Only the single-log admin
// endpoint sends bodies. A null marker requests lazy loading, [] means no text.
func omitImageReplies(detail map[string]any) {
	events, _ := detail["events"].([]any)
	for _, raw := range events {
		event, _ := raw.(map[string]any)
		fields, _ := event["detail"].(map[string]any)
		if replies, ok := fields["upstream_replies"].([]any); ok && len(replies) > 0 {
			fields["upstream_replies"] = nil
		}
	}
}
func (h *LogHandler) deleteMany(c *gin.Context) {
	var body DeleteLogsRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	removed, err := h.service.Delete(c.Request.Context(), body.IDs)
	writeResult(c, gin.H{"removed": removed}, err)
}

func (h *LogHandler) deleteRange(c *gin.Context) {
	var body struct {
		StartDate string `json:"start_date"`
		EndDate   string `json:"end_date"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, errors.New("请选择有效的日期范围"))
		return
	}
	const dateFormat = "2006-01-02"
	start, startErr := time.Parse(dateFormat, body.StartDate)
	end, endErr := time.Parse(dateFormat, body.EndDate)
	if startErr != nil || endErr != nil || end.Before(start) {
		writeError(c, http.StatusBadRequest, errors.New("请选择有效的日期范围"))
		return
	}
	removed, err := h.service.DeleteRange(c.Request.Context(), start.Format(dateFormat), end.Format(dateFormat))
	writeResult(c, gin.H{"removed": removed}, err)
}

func toLogResponse(item repository.Log) LogResponse {
	if status := service.HistoricalImageStatus(item.Status, item.Detail); status != item.Status {
		item.Detail["status"] = status
		item.Detail["stage"] = service.ImageStatusLabel(status)
	}
	return LogResponse{ID: item.ID, Time: item.Time, Summary: item.Summary, Detail: item.Detail}
}

type LogResponse struct {
	ID      string         `json:"id"`
	Time    time.Time      `json:"time"`
	Summary string         `json:"summary"`
	Detail  map[string]any `json:"detail"`
}
type DeleteLogsRequest struct {
	IDs []string `json:"ids"`
}
