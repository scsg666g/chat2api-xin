package service

import (
	"context"
	"encoding/base64"
	"errors"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/upstream"
)

const (
	resumeLifetime = 10 * time.Minute
	resumeWindow   = 30 * time.Second
)

// The studio submits each image separately. A single conversation ID cannot
// identify all missing positions of a batch submitted by other clients.
func canOfferResume(t repository.Task, e *ImageError) bool {
	return t.OutputCount == 1 && (t.Type == "image_generation" || t.Type == "image_edit") &&
		e.Code == "image_poll_timeout" && errors.Is(e.Err, upstream.ErrImagePollTimeout) &&
		e.confirmedFour == "" && !errors.Is(e.Err, upstream.ErrImageAsync4Confirmed) &&
		e.accountID > 0 && e.AccountEmail != "" && e.ConversationID != "" &&
		!strings.ContainsAny(e.ConversationID, "/?#\\%") && e.ConversationID != "." && e.ConversationID != ".."
}

func (s *TaskService) ResumePoll(ctx context.Context, identity Identity, id int64) (repository.Task, error) {
	task, err := s.repo.Task(ctx, identity.ID, id)
	if err != nil {
		return repository.Task{}, err
	}
	if !task.CanResumePoll(time.Now()) || (len(identity.Routes) > 0 && !slices.Contains(identity.Routes, "web")) {
		return repository.Task{}, repository.ErrResumeUnavailable
	}
	account, err := s.repo.AccountByID(ctx, task.ResumeAccountID)
	if err != nil && !errors.Is(err, repository.ErrNotFound) {
		return repository.Task{}, err
	}
	if account.Status != "正常" || account.Email == nil || *account.Email != task.AccountEmail ||
		account.AccountID != task.ResumeScope || (len(identity.Plans) > 0 && !slices.Contains(identity.Plans, account.Type)) {
		return repository.Task{}, repository.ErrResumeUnavailable
	}

	s.submitMu.Lock()
	defer s.submitMu.Unlock()
	if err := s.checkTaskLimit(ctx, identity.ID); err != nil {
		return repository.Task{}, err
	}
	slot, err := s.requests.ReserveContext(context.WithoutCancel(ctx), RequestInfo{Kind: "image_resume_poll", Model: task.Model, Source: "创作台"})
	if err != nil {
		return repository.Task{}, err
	}
	task, err = s.repo.QueueResume(ctx, task, time.Now().UTC())
	if err != nil {
		slot.Cancel()
		return repository.Task{}, err
	}
	go s.runResumePoll(identity, task, slot)
	return task, nil
}

func (s *TaskService) runResumePoll(identity Identity, task repository.Task, slot *Reservation) {
	bg := context.Background()
	fail := func(message string) {
		ended := time.Now().UTC()
		task.Status, task.Progress, task.Error = "error", "", message
		task.EndedAt, task.UpdatedAt = &ended, ended
		if _, err := s.repo.SaveTask(bg, task); err != nil {
			log.Printf("保存继续轮询任务 %d 失败: %v", task.ID, err)
		}
	}
	if err := slot.Wait(slot.Context()); err != nil {
		fail(err.Error())
		return
	}
	defer slot.Release()
	ctx := slot.Context()
	settings := slot.settings
	// Never fall back to another account, even if the original one is busy.
	lease, ok, err := s.repo.AcquireImageAccount(ctx, repository.ImageSelectFilter{
		OnlyAccountID: task.ResumeAccountID, Routes: []string{"web"}, Plans: identity.Plans,
	}, settings.AccountConcurrency)
	if err != nil || !ok {
		fail("暂时无法查询原任务，请稍后再试")
		return
	}
	outcome := repository.ImageOutcome{Kind: repository.ImageOutcomeReleaseOnly}
	defer func() { s.ai.accounts.FinishImageLease(bg, lease, outcome) }()
	now := time.Now().UTC()
	if now.Unix() >= task.ResumeUntil || lease.Email != task.AccountEmail || lease.AccountIDHeader != task.ResumeScope {
		task.ResumeUntil = 0
		fail(repository.ErrResumeUnavailable.Error())
		return
	}

	// Persist consumption before the first upstream read. A queue rejection
	// or unavailable slot above leaves the original deadline unchanged.
	task.ResumeUntil, task.ResumeAccountID, task.ResumeScope = 0, 0, ""
	task.Status, task.StartedAt, task.UpdatedAt = "running", &now, now
	if _, err := s.repo.SaveTask(bg, task); err != nil {
		fail("无法开始继续查询原任务")
		return
	}
	call := s.ai.logs.NewCallLog(ctx, identity, "/api/tasks/:id/resume-poll", task.Model, "继续轮询 ", "", now)
	defer call.FinishIfRunning()
	call.Update(map[string]any{"task_id": task.ID, "generation_attempts": 0, "queue_ms": slot.queueMillis()})
	slot.report("继续查询原任务", 0, imageProgress{})
	result, failure := s.recoverImage(slot, task, lease, &outcome, call)
	end := time.Now().UTC()
	duration := int(end.Sub(now).Milliseconds())
	if task.DurationMS != nil {
		duration += *task.DurationMS
	}
	task.DurationMS, task.EndedAt, task.UpdatedAt = &duration, &end, end
	if failure != nil {
		message := failure.withResponseSettings(settings).PublicMessage()
		if failure.Code == "image_poll_timeout" {
			message = "继续等待 30 秒后仍未获取图片，请重新生成"
		}
		fail(message)
		call.Save("继续轮询失败", "failed", map[string]any{"error_code": failure.Code, "error": message})
		return
	}
	request := ImageRequest{Model: task.Model, Prompt: task.Prompt, Size: task.Size, Quality: task.Quality, Count: 1}
	if err := s.finishImages(bg, task, request, []ImageResult{result}); err != nil {
		log.Printf("保存继续轮询任务 %d 的结果失败: %v", task.ID, err)
		call.Save("继续轮询保存失败", "failed", map[string]any{"error_code": "image_save_failed"})
		return
	}
	outcome.Kind = repository.ImageOutcomeSuccess
	call.Save("已取回原任务图片", "success", map[string]any{"urls": []string{result.URL}})
}

// Only read the existing turn and transfer its result. No submission or upload.
func (s *TaskService) recoverImage(slot *Reservation, task repository.Task, lease repository.ImageLease, outcome *repository.ImageOutcome, call *CallLog) (ImageResult, *ImageError) {
	settings := slot.settings
	client := upstream.NewOpenAIBackendWithSettings(lease.AccessToken, lease.Proxy, s.ai.proxy, s.config, settings).WithAccountID(lease.AccountIDHeader)
	ids, err := client.PollImagesFor(slot.Context(), task.ConversationID, resumeWindow)
	if errors.Is(err, upstream.ErrImageAsync4Confirmed) {
		return ImageResult{}, newImageError(upstream.ErrImageNotGenerated)
	}
	if err != nil {
		return ImageResult{}, newImageError(err)
	}
	if len(ids) == 0 {
		return ImageResult{}, newImageError(upstream.ErrImageNotGenerated)
	}
	outcome.Generated = true
	slot.report("取回原任务图片", 0, imageProgress{})
	ctx, cancel := context.WithTimeout(slot.Context(), time.Duration(max(10, settings.ResultReserve))*time.Second)
	defer cancel()
	left := settings.AccountRetries
	var data []byte
	err = retryTransfer(ctx, settings.DownloadRetries, &left, "下载图片", call, 0, func() error {
		var e error
		data, e = client.Download(ctx, task.ConversationID, ids[0])
		return e
	})
	if err != nil {
		return ImageResult{}, &ImageError{Err: err, Code: "image_download_failed", Status: 502, Type: "server_error"}
	}
	now := time.Now()
	var stored StoredImage
	err = retryTransfer(ctx, settings.SaveRetries, &left, "保存图片", call, 0, func() error {
		var e error
		stored, e = s.ai.images.saveAt(ctx, data, task.BaseURL, now, settings.Storage, task.Prompt)
		return e
	})
	if err != nil {
		return ImageResult{}, &ImageError{Err: err, Code: "image_save_failed", Status: 502, Type: "server_error"}
	}
	return ImageResult{B64: base64.StdEncoding.EncodeToString(data), URL: stored.URL, RevisedPrompt: task.Prompt}, nil
}
