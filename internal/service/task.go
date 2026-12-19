package service

import (
	"context"
	"errors"
	"log"
	"strconv"
	"sync"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
)

const maxActiveTasks = 10

var ErrTooManyTasks = errors.New("进行中的任务太多了，请等一部分完成后再提交")

type TaskService struct {
	repo     *repository.Repository
	ai       *AIService
	config   *config.Config
	requests *RequestLimiter
	submitMu sync.Mutex
}

func NewTaskService(repo *repository.Repository, ai *AIService, config *config.Config, requests *RequestLimiter) *TaskService {
	return &TaskService{repo: repo, ai: ai, config: config, requests: requests}
}

func (s *TaskService) List(ctx context.Context, ownerID string, ids []int64, types []string) ([]repository.Task, []int64, error) {
	if err := s.CleanupExpired(ctx); err != nil {
		return nil, nil, err
	}
	items, err := s.repo.Tasks(ctx, ownerID, ids, types)
	if err != nil {
		return nil, nil, err
	}
	found := map[int64]bool{}
	for _, item := range items {
		found[item.ID] = true
	}
	missing := []int64{}
	for _, id := range ids {
		if !found[id] {
			missing = append(missing, id)
		}
	}
	return items, missing, nil
}

func (s *TaskService) SubmitImage(ctx context.Context, identity Identity, request ImageRequest, historyID *int64, turnID *int64, kind string) (repository.Task, error) {
	model := request.Model
	if model == "" || model == "auto" {
		model, _ = s.config.ResolveImageModel(model)
	}
	slot, err := s.requests.ReserveContext(context.WithoutCancel(ctx), RequestInfo{Kind: kind, Model: model, Source: "创作台"})
	if err != nil {
		return repository.Task{}, err
	}
	started := false
	defer func() {
		if !started {
			slot.Cancel()
		}
	}()
	request.Model = model
	// Serialize the per-owner count and insert, never the actual queue wait.
	s.submitMu.Lock()
	defer s.submitMu.Unlock()
	active, err := s.repo.CountActiveTasks(ctx, identity.ID)
	if err != nil {
		return repository.Task{}, err
	}
	if active >= maxActiveTasks {
		return repository.Task{}, ErrTooManyTasks
	}
	if s.config.BaseURL != "" {
		request.BaseURL = s.config.BaseURL
	}
	taskTitle := title(request.Prompt)
	if historyID != nil {
		if history, err := s.repo.Task(ctx, identity.ID, *historyID); err == nil {
			taskTitle = history.Title
		}
	}
	now := time.Now().UTC()
	item := repository.Task{OwnerID: identity.ID, HistoryID: historyID, TurnID: turnID, Title: taskTitle, Type: kind, Status: "queued", Prompt: request.Prompt, Model: request.Model, Size: request.Size, Quality: request.Quality, OutputCount: request.Count, BaseURL: request.BaseURL, CreatedAt: now, UpdatedAt: now}
	item, err = s.repo.CreateTask(ctx, item)
	if err == nil {
		started = true
		go s.runImage(identity, item, request, slot)
	}
	return item, err
}

func (s *TaskService) runImage(identity Identity, task repository.Task, request ImageRequest, slot *Reservation) {
	ctx := context.Background()
	if err := slot.Wait(slot.Context()); err != nil {
		ended := time.Now().UTC()
		task.Status, task.Error = "error", err.Error()
		task.EndedAt, task.UpdatedAt = &ended, ended
		s.repo.SaveTask(ctx, task)
		return
	}
	defer slot.Release()
	now := time.Now().UTC()
	task.Status, task.Progress, task.StartedAt, task.UpdatedAt = "running", "", &now, now
	s.repo.SaveTask(ctx, task)
	started := time.Now()
	callLog := s.ai.logs.NewCallLog(slot.Context(), identity, map[string]string{"image_generation": "/api/tasks/image-generation", "image_edit": "/api/tasks/image-edit"}[task.Type], task.Model, task.Type+" ", task.Prompt, started)
	defer callLog.FinishIfRunning()
	results, err := s.ai.Images(slot.Context(), request, callLog)
	ended := time.Now().UTC()
	duration := int(time.Since(started).Milliseconds())
	task.EndedAt, task.UpdatedAt, task.DurationMS = &ended, ended, &duration
	if err != nil {
		var imageErr *ImageError
		if errors.As(err, &imageErr) {
			task.ConversationID = imageErr.ConversationID
			task.AccountEmail = imageErr.AccountEmail
		}
		task.Status, task.Error, task.Progress = "error", imageErr.PublicMessage(), ""
		s.repo.SaveTask(ctx, task)
		return
	}
	output := make([]repository.TaskResult, 0, len(results))
	for _, result := range results {
		index := result.Position
		output = append(output, repository.TaskResult{TaskID: task.ID, Position: index, Type: "image", Name: "image-" + strconv.Itoa(index+1) + ".png", URL: result.URL, RevisedPrompt: result.RevisedPrompt, ContentType: "image/png"})
	}
	if err := s.repo.ReplaceTaskResults(ctx, task.ID, output); err != nil {
		log.Printf("保存图片任务 %d 的结果失败: %v", task.ID, err)
		task.Status, task.Error = "error", imageSaveFailureMessage
		s.repo.SaveTask(ctx, task)
		return
	}
	task.InputTokens, task.OutputTokens, task.TotalTokens = imageTaskUsage(request, results)
	task.Status, task.Progress = "success", ""
	if len(results) < request.Count {
		task.Status = "partial"
	}
	s.repo.SaveTask(ctx, task)
}

func (s *TaskService) CleanupExpired(ctx context.Context) error {
	return s.repo.DeleteFinishedTasksBefore(ctx, time.Now().AddDate(0, 0, -s.config.Image.RetentionDays))
}
func title(value string) string {
	runes := []rune(value)
	if len(runes) > 24 {
		return string(runes[:24])
	}
	return value
}
