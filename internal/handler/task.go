package handler

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

type TaskHandler struct {
	service  *service.TaskService
	resolver *localImageResolver
}

func NewTaskHandler(service *service.TaskService, uploads *service.UploadService, images *service.ImageService, cfg *config.Config) *TaskHandler {
	return &TaskHandler{service: service, resolver: newLocalImageResolver(uploads, images, cfg)}
}
func (h *TaskHandler) RegisterRoutes(router *gin.RouterGroup) {
	router.GET("/tasks", h.list)
	router.POST("/tasks/image-generation", h.imageGeneration)
	router.POST("/tasks/image-edit", h.imageEdit)
	router.POST("/tasks/:id/resume-poll", h.resumePoll)
}

func (h *TaskHandler) resumePoll(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, http.StatusBadRequest, errors.New("任务编号格式不正确"))
		return
	}
	item, err := h.service.ResumePoll(c.Request.Context(), identity(c), id)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		writeError(c, http.StatusNotFound, errors.New("任务不存在"))
	case errors.Is(err, repository.ErrResumeUnavailable):
		writeError(c, http.StatusConflict, err)
	default:
		writeTask(c, item, err)
	}
}

func (h *TaskHandler) list(c *gin.Context) {
	ids := []int64{}
	for _, value := range splitQuery(c.Query("ids")) {
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			writeError(c, http.StatusBadRequest, errors.New("任务编号格式不正确"))
			return
		}
		ids = append(ids, id)
	}
	items, missing, err := h.service.List(c.Request.Context(), identity(c).ID, ids, splitQuery(c.Query("type")))
	result := make([]gin.H, 0, len(items))
	for _, item := range items {
		result = append(result, taskResponse(item))
	}
	writeResult(c, gin.H{"items": result, "missing_ids": missing}, err)
}
func (h *TaskHandler) imageGeneration(c *gin.Context) {
	c.Request = c.Request.WithContext(h.service.ImageArrival(c.Request.Context()))
	var body ImageGenerationRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, errors.New("请填写图片描述"))
		return
	}
	count, err := parseImageCount(body.Count, body.OutputFormat)
	if err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	if body.Quality == "" {
		body.Quality = "auto"
	}
	item, err := h.service.SubmitImage(c.Request.Context(), identity(c), service.ImageRequest{Prompt: body.Prompt, Model: body.Model, Count: count, Size: body.Size, Quality: body.Quality, ResponseFormat: "url", BaseURL: requestBaseURL(c)}, body.HistoryID, body.TurnID, "image_generation")
	writeTask(c, item, err)
}
func (h *TaskHandler) imageEdit(c *gin.Context) {
	c.Request = c.Request.WithContext(h.service.ImageArrival(c.Request.Context()))
	request, err := parseImageRequestWithResolver(c, h.resolver)
	if err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	if len(request.Images) == 0 {
		writeError(c, http.StatusBadRequest, errors.New("image file or image_url is required"))
		return
	}
	request.ResponseFormat = "url"
	item, err := h.service.SubmitImage(c.Request.Context(), identity(c), request, request.HistoryID, request.TurnID, "image_edit")
	writeTask(c, item, err)
}
func writeTask(c *gin.Context, item repository.Task, err error) {
	if err == service.ErrImageBudget || err == service.ErrRequestConcurrency || err == service.ErrQueueFull {
		writeRequestConcurrencyError(c, err)
		return
	}
	if errors.Is(err, service.ErrTooManyTasks) {
		writeError(c, http.StatusTooManyRequests, err)
		return
	}
	writeResult(c, taskResponse(item), err)
}
func splitQuery(value string) []string {
	if value == "" {
		return nil
	}
	return strings.Split(value, ",")
}
func taskResponse(item repository.Task) gin.H {
	var resumeUntil *time.Time
	if item.CanResumePoll(time.Now()) {
		end := time.Unix(item.ResumeUntil, 0).UTC()
		resumeUntil = &end
	}
	results := make([]gin.H, 0, len(item.Results))
	for _, result := range item.Results {
		results = append(results, gin.H{"position": result.Position, "type": result.Type, "name": result.Name, "url": result.URL, "revised_prompt": result.RevisedPrompt, "content_type": result.ContentType, "size": result.Size})
	}
	return gin.H{
		"id": item.ID, "title": item.Title, "history_id": item.HistoryID, "turn_id": item.TurnID,
		"type": item.Type, "status": item.Status, "prompt": item.Prompt,
		"prompt_deleted": item.PromptDeleted, "results_deleted": item.ResultsDeleted,
		"model": item.Model, "size": item.Size, "quality": item.Quality, "output_count": item.OutputCount,
		"error": item.Error, "progress": item.Progress, "duration_ms": item.DurationMS,
		"input_tokens": item.InputTokens, "output_tokens": item.OutputTokens, "total_tokens": item.TotalTokens,
		"created_at": item.CreatedAt, "updated_at": item.UpdatedAt, "started_at": item.StartedAt, "ended_at": item.EndedAt,
		"elapsed_seconds": item.ElapsedSeconds(), "results": results,
		"can_resume_poll": resumeUntil != nil, "resume_until": resumeUntil,
	}
}

type ImageGenerationRequest struct {
	Prompt       string `json:"prompt" binding:"required"`
	HistoryID    *int64 `json:"history_id"`
	TurnID       *int64 `json:"turn_id"`
	Model        string `json:"model"`
	Count        any    `json:"n"`
	OutputFormat string `json:"output_format"`
	Size         string `json:"size"`
	Quality      string `json:"quality"`
}
