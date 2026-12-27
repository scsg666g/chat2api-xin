package handler

import (
	"encoding/hex"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type LogHandler struct {
	service    *service.LogService
	limiter    *service.RequestLimiter
	mu         sync.Mutex
	selections map[string]*logSelection
}

// Store only IDs, never request bodies. An exact set excludes backdated
// inserts and calls that were running when the user selected all pages.
type logSelection struct {
	filter repository.LogFilter
	ids    map[string]bool
}

func (h *LogHandler) selection(key string, filter repository.LogFilter, consume bool) *logSelection {
	h.mu.Lock()
	defer h.mu.Unlock()
	set := h.selections[key]
	if set == nil || set.filter.Status != filter.Status || set.filter.StartDate != filter.StartDate || set.filter.EndDate != filter.EndDate || !set.filter.Start.Equal(filter.Start) || !set.filter.End.Equal(filter.End) {
		return nil
	}
	if consume {
		delete(h.selections, key)
	}
	return set
}

func (h *LogHandler) selectAll(c *gin.Context) {
	var filter repository.LogFilter
	if err := c.ShouldBindJSON(&filter); err != nil || filter.Validate() != nil {
		writeError(c, 400, errors.New("无效的日志筛选条件"))
		return
	}
	ids, err := h.service.SelectIDs(c.Request.Context(), filter)
	if err != nil {
		writeError(c, 500, err)
		return
	}
	if len(ids) == 0 {
		c.JSON(200, gin.H{"count": 0})
		return
	}
	set := &logSelection{filter: filter, ids: make(map[string]bool, len(ids))}
	for _, id := range ids {
		set.ids[id] = true
	}
	token := uuid.NewString()
	h.mu.Lock()
	if len(h.selections) >= 32 {
		h.mu.Unlock()
		writeError(c, 429, errors.New("跨页选择过多，请取消已有选择后再试"))
		return
	}
	h.selections[token] = set
	h.mu.Unlock()
	time.AfterFunc(15*time.Minute, func() { h.release(token) })
	c.JSON(200, gin.H{"selection": token, "count": len(set.ids)})
}

func (h *LogHandler) release(token string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.selections, token)
}

func logFilter(c *gin.Context) (repository.LogFilter, error) {
	f := repository.LogFilter{Status: c.Query("status"), StartDate: c.Query("start_date"), EndDate: c.Query("end_date")}
	for name, dst := range map[string]*time.Time{"start": &f.Start, "end": &f.End} {
		if raw := c.Query(name); raw != "" {
			t, err := time.Parse(time.RFC3339Nano, raw)
			if err != nil {
				return f, errors.New("无效的统计时段")
			}
			*dst = t
		}
	}
	return f, f.Validate()
}

func NewLogHandler(logs *service.LogService, limiter *service.RequestLimiter) *LogHandler {
	return &LogHandler{service: logs, limiter: limiter, selections: make(map[string]*logSelection)}
}
func (h *LogHandler) RegisterRoutes(router *gin.RouterGroup) {
	router.GET("/logs", h.list)
	router.GET("/logs/reply-rules", h.replyRuleUsage)
	router.POST("/logs/select", h.selectAll)
	router.DELETE("/logs/selections/:token", func(c *gin.Context) { h.release(c.Param("token")); c.JSON(200, gin.H{}) })
	router.POST("/logs/delete", h.deleteMany)
	router.POST("/logs/delete-range", h.deleteRange)
}
func (h *LogHandler) replyRuleUsage(c *gin.Context) {
	version := c.Query("version")
	if _, err := hex.DecodeString(version); err != nil || len(version) != 16 {
		writeError(c, 400, errors.New("无效的规则版本"))
		return
	}
	const limit = 1000
	items, err := h.service.ReplyRuleUsage(c.Request.Context(), version, limit)
	writeResult(c, gin.H{"items": items, "limit": limit, "version": version}, err)
}

func (h *LogHandler) list(c *gin.Context) {
	page, size := intQuery(c.Query("page"), 1), intQuery(c.Query("page_size"), 20)
	page, size = max(page, 1), min(max(size, 1), 100)
	filter, err := logFilter(c)
	if err != nil {
		writeError(c, 400, err)
		return
	}
	items, counts, err := h.service.Page(c.Request.Context(), filter, page, size)
	total := counts["all"]
	if filter.Status != "" {
		total = counts[filter.Status]
	}
	var selected []string
	set := h.selection(c.Query("selection"), filter, false)
	result := make([]LogResponse, 0, len(items))
	for _, item := range items {
		if set != nil && set.ids[item.ID] && item.Status != "running" {
			selected = append(selected, item.ID)
		}
		omitImageReplies(item.Detail)
		h.limiter.AttachSelections(item)
		result = append(result, toLogResponse(item))
	}
	writeResult(c, gin.H{"counts": counts, "selected_ids": selected, "selection_valid": set != nil, "items": result, "total": total, "page": page, "page_size": size}, err)
}

// List rows come from fresh JSON-decoded records. Only the single-log admin
// endpoint sends bodies. A null marker requests lazy loading, [] means no text.
func omitImageReplies(detail map[string]any) {
	if _, ok := detail["public_message"]; ok {
		detail["public_message"] = nil
	}
	events, _ := detail["events"].([]any)
	for _, raw := range events {
		event, _ := raw.(map[string]any)
		fields, _ := event["detail"].(map[string]any)
		if _, ok := fields["public_message"]; ok {
			fields["public_message"] = nil
		}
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
	if err := body.Filter.Validate(); err != nil {
		writeError(c, 400, err)
		return
	}
	ids := body.IDs
	if body.Selection != "" {
		if len(ids) > 0 {
			writeError(c, 400, errors.New("请选择一种删除方式"))
			return
		}
		set := h.selection(body.Selection, body.Filter, true)
		if set == nil {
			writeError(c, 409, errors.New("选择已失效，请重新选择日志"))
			return
		}
		excluded := map[string]bool{}
		for _, id := range body.Excluded {
			excluded[id] = true
		}
		for id := range set.ids {
			if !excluded[id] {
				ids = append(ids, id)
			}
		}
		if len(ids) != body.Count || len(ids) == 0 {
			writeError(c, 409, errors.New("删除数量不一致，请重新选择"))
			return
		}
	} else if len(ids) == 0 || len(body.Excluded) > 0 {
		writeError(c, 400, errors.New("请先选择要删除的日志"))
		return
	}
	removed, err := h.service.DeleteSelected(c.Request.Context(), body.Filter, ids)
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
	if status := item.Status; status != "" && item.Detail != nil && status != item.Detail["status"] {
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
	IDs       []string             `json:"ids"`
	Filter    repository.LogFilter `json:"filter"`
	Selection string               `json:"selection"`
	Excluded  []string             `json:"excluded"`
	Count     int                  `json:"count"`
}
