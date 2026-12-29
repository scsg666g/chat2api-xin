package service

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/google/uuid"
)

type LogService struct{ repo *repository.Repository }
type CallLog struct {
	slot          *Reservation
	polling       repository.PollMetrics
	pollRetried   map[int]bool
	usedAccounts  map[string]bool
	retries       int
	pollTimeouts  int
	directHits    int
	rechecks      int
	recheckHits   int
	sharedStops   int
	service       *LogService
	identity      Identity
	id            string
	summary       string
	started       time.Time
	detail        map[string]any
	events        []map[string]any
	progressTimer *time.Timer
	lastProgress  time.Time
	finished      bool
	mu            sync.Mutex
}

func NewLogService(repo *repository.Repository) *LogService { return &LogService{repo: repo} }
func (s *LogService) ReplyRuleUsage(ctx context.Context, version string) (map[int]repository.ReplyRuleUsage, error) {
	return s.repo.ReplyRuleUsage(ctx, version)
}

func (s *LogService) Page(ctx context.Context, filter repository.LogFilter, page, size int) ([]repository.Log, map[string]int64, error) {
	return s.repo.LogPage(ctx, filter, page, size)
}

func (s *LogService) SelectIDs(ctx context.Context, filter repository.LogFilter) ([]string, error) {
	return s.repo.SelectLogIDs(ctx, filter)
}

func (s *LogService) DeleteSelected(ctx context.Context, filter repository.LogFilter, ids []string) (int64, error) {
	return s.repo.DeleteSelectedLogs(ctx, filter, ids)
}

func (s *LogService) Create(ctx context.Context, summary string, detail map[string]any) (repository.Log, error) {
	item := repository.Log{ID: uuid.NewString()[:32], Time: time.Now(), Summary: summary, Detail: detail}
	return item, s.repo.SaveLog(ctx, item)
}

func (s *LogService) NewCallLog(ctx context.Context, identity Identity, endpoint string, model string, summary string, requestText string, started time.Time) *CallLog {
	if started.IsZero() {
		started = time.Now()
	}
	stamp := started.Format("2006-01-02 15:04:05")
	events := []map[string]any{{"time": stamp, "elapsed_ms": int64(0), "message": "调用已接收"}}
	detail := map[string]any{"key_id": identity.ID, "key_name": identity.Name, "role": identity.Role, "endpoint": endpoint, "model": model, "started_at": stamp, "updated_at": stamp, "duration_ms": int64(0), "status": "running", "stage": "调用已接收", "events": events}
	if requestText != "" {
		value := []rune(requestText)
		if len(value) > 1000 {
			requestText = string(value[:999]) + "…"
		}
		detail["request_text"] = requestText
	}
	call := &CallLog{service: s, identity: identity, summary: summary, started: started, detail: detail, events: events}
	id := uuid.NewString()[:32]
	if slot, ok := ctx.Value(slotKey{}).(*Reservation); ok {
		id = slot.ID
		detail["request_id"] = id
		slot.limiter.mu.Lock()
		slot.LogID = id
		slot.Stage = "执行中"
		slot.limiter.mu.Unlock()
	}
	item := repository.Log{ID: id, Time: started, Summary: summary + "调用已接收", Detail: detail}
	// Keep the ID even if the initial insert fails. The final snapshot can
	// reconstruct the complete call, including events collected in memory.
	call.id = id
	initial, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.repo.SaveLog(initial, item); err != nil {
		log.Printf("创建调用日志失败 id=%s err=%T", id, err)
	}
	return call
}

// Input failures happen before imagePlan attaches the reservation. Record them
// once, with zero generation attempts and no unvalidated prompt or image data.
func (l *CallLog) SaveImageInputFailure(ctx context.Context, failure *ImageError) {
	l.slot, _ = ctx.Value(slotKey{}).(*Reservation)
	started := l.started
	if l.slot != nil {
		started = l.slot.at
		l.Update(map[string]any{"queue_ms": l.slot.queueMillis()})
	}
	stage := "图片请求解析失败"
	detail := map[string]any{
		"error": failure.Error(), "error_code": failure.Code, "http_status": failure.Status,
		"saved_count": 0, "total_ms": time.Since(started).Milliseconds(),
	}
	failure.logHint(detail)
	if failure.Param != nil {
		detail["error_param"] = failure.Param
	}
	if failure.Param == "n" {
		stage = failure.Error()
	}
	status := neutralImageStatus(failure.Code)
	if failure.inputHint != "" {
		status = "invalid"
	} else if status == "" {
		status = "failed"
	}
	l.Save(stage, status, detail)
}

func (l *CallLog) Add(message string, detail map[string]any) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.finished {
		return
	}
	now := time.Now()
	event := map[string]any{"time": now.Format("2006-01-02 15:04:05"), "elapsed_ms": time.Since(l.started).Milliseconds(), "message": message}
	if len(detail) > 0 {
		event["detail"] = detail
	}
	stage := message
	if l.slot != nil {
		position, ok := detail["position"].(int)
		if !ok {
			position = -1
		}
		if detail["network_error"] == connectionResetLabel {
			l.polling.ConnectionResets++
			l.detail["connection_resets"] = l.polling.ConnectionResets
		}
		if detail["classification_source"] == unspecifiedRefusal {
			l.polling.TextRefusals++
			l.detail["text_refusals"] = l.polling.TextRefusals
		}
		if _, ok := detail["attempt"]; ok {
			l.retries++
			if _, generation := detail["max_retries"]; generation {
				l.polling.GenerationRetries++
			}
			if detail["error_code"] == "image_poll_timeout" && position >= 0 && !l.pollRetried[position] {
				if l.pollRetried == nil {
					l.pollRetried = make(map[int]bool)
				}
				l.pollRetried[position] = true
				l.polling.PollRetryImages++
			}
		}
		switch message {
		case "已选择上游账号":
			if email, _ := detail["account_email"].(string); email != "" {
				if l.usedAccounts == nil {
					l.usedAccounts = make(map[string]bool)
				}
				l.usedAccounts[email] = true
			}
			if detail["account_switch"] == true {
				l.polling.AccountSwitches++
			}
		case "请求上游对话", "请求 Codex 图片生成":
			l.polling.GenerationAttempts++
		case "正常轮询超时，工具仍在处理":
			l.polling.ActiveTimeouts++
		case "图片轮询超时":
			l.pollTimeouts++
		case "多图共享重试额度不足":
			l.sharedStops++
		case "图片查询结束":
			switch detail["lookup_source"] {
			case "正常轮询":
				if detail["error_code"] == nil {
					l.polling.NormalHits++
				}
			case "延长轮询":
				if detail["timeout_processing"] == false || detail["edit_confirmation"] == "纯文字复查" {
					l.rechecks++
				}
				l.polling.Extensions++
				ms, _ := detail["extension_ms"].(int64)
				l.polling.ExtensionMS += ms
				switch detail["error_code"] {
				case nil:
					l.polling.ExtensionHits++
					if detail["retry_eligible"] == true {
						l.polling.AvoidedRetries++
					}
				case "image_poll_timeout":
					l.polling.ExtensionTimeouts++
				case "content_policy_violation", "invalid_image_request", "invalid_image_prompt", "invalid_image_reference", "upstream_prepare_rejected":
					l.polling.ExtensionRefusals++
				}
			case "提前查询":
				if detail["error_code"] == nil {
					l.directHits++
				}
			case "原会话复查":
				l.rechecks++
				if detail["error_code"] == nil {
					l.recheckHits++
				}
			}
		}
		if message == "图片已保存" {
			l.polling.StoredImages++
			if l.pollRetried[position] {
				l.polling.PollRetrySaved++
			}
		}
		stage = l.slot.report(message, position, imageProgress{
			Saved: l.polling.StoredImages, Retries: l.retries,
			AccountSwitches: l.polling.AccountSwitches, GenerationAttempts: l.polling.GenerationAttempts,
		})
		l.updateImageCounts()
	}
	l.events = append(l.events, event)
	l.detail["updated_at"], l.detail["duration_ms"], l.detail["stage"], l.detail["events"] = event["time"], event["elapsed_ms"], stage, l.events
	// Preserve individual reads in the timeline, but flush them together with
	// the next stage rather than rewriting the whole JSON log on each GET.
	if message != "延长轮询复查" {
		l.persistProgress(now, stage)
	}
}

// Keep the live reservation current on every event. Coalesce bursts of image
// events into one trailing snapshot so a long upstream wait still shows the
// latest stage. All writes, including the final one, run under l.mu.
func (l *CallLog) persistProgress(now time.Time, stage string) {
	if l.id == "" || l.progressTimer != nil {
		return
	}
	wait := time.Second - now.Sub(l.lastProgress)
	if l.slot == nil || wait <= 0 {
		l.persist(l.summary + stage)
		l.lastProgress = now
		return
	}
	l.progressTimer = time.AfterFunc(wait, func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.finished {
			return
		}
		l.progressTimer = nil
		stage, _ := l.detail["stage"].(string)
		l.persist(l.summary + stage)
		l.lastProgress = time.Now()
	})
}

func (l *CallLog) Update(detail map[string]any) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.finished {
		return
	}
	for key, value := range detail {
		l.detail[key] = value
	}
	l.detail["updated_at"], l.detail["duration_ms"] = time.Now().Format("2006-01-02 15:04:05"), time.Since(l.started).Milliseconds()
}

// FinishIfRunning closes a call on an early return or panic. Save is
// idempotent, so completed calls keep their recorded result.
func (l *CallLog) FinishIfRunning() {
	l.Save("调用未正常结束", "failed", map[string]any{"error": "调用未正常结束", "error_code": "internal_call_unfinished"})
}

func (l *CallLog) Save(suffix string, status string, detail map[string]any) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.finished {
		return
	}
	l.finished = true
	if l.progressTimer != nil {
		l.progressTimer.Stop()
		l.progressTimer = nil
	}
	for key, value := range detail {
		l.detail[key] = value
	}
	now := time.Now()
	event := map[string]any{"time": now.Format("2006-01-02 15:04:05"), "elapsed_ms": time.Since(l.started).Milliseconds(), "message": suffix}
	l.events = append(l.events, event)
	l.detail["ended_at"], l.detail["updated_at"], l.detail["duration_ms"], l.detail["status"], l.detail["stage"], l.detail["events"] = event["time"], event["time"], event["elapsed_ms"], status, suffix, l.events
	if l.slot != nil {
		l.updateImageCounts()
	}
	l.persist(l.summary + suffix)
	if l.slot != nil && l.service != nil {
		l.saveMetric(status)
	}
}

// Called under l.mu for both live and completed image requests. Preserve the
// original retry_count (generation + transfer) for existing clients.
func (l *CallLog) updateImageCounts() {
	l.detail["retry_count"] = l.retries
	l.detail["poll_timeouts"] = l.pollTimeouts
	l.detail["account_count"] = len(l.usedAccounts)
	l.detail["account_switches"] = l.polling.AccountSwitches
	l.detail["generation_attempts"] = l.polling.GenerationAttempts
	l.detail["generation_retries"] = l.polling.GenerationRetries
	l.detail["transfer_retries"] = l.retries - l.polling.GenerationRetries
	l.detail["rechecks"] = l.rechecks
}

func (l *CallLog) persist(summary string) {
	if l.id == "" {
		return
	}
	// Intermediate progress is best effort. Bound its wait for a connection
	// and give the terminal write a separate budget.
	timeout := time.Second
	if l.finished {
		timeout = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	err := l.service.repo.UpdateLog(ctx, l.id, summary, l.detail)
	if err == nil {
		return
	}
	if !l.finished {
		log.Printf("更新调用进度失败 id=%s err=%T", l.id, err)
		return
	}
	// A missing row or a transient write failure must not silently leave
	// the result out of the log while the image metric is recorded.
	retry, stop := context.WithTimeout(context.Background(), 2*time.Second)
	defer stop()
	item := repository.Log{ID: l.id, Time: l.started, Summary: summary, Detail: l.detail}
	if second := l.service.repo.SaveLog(retry, item); second != nil {
		log.Printf("补写调用日志失败 id=%s status=%s err=%T retry=%T", l.id, l.detail["status"], err, second)
	} else {
		log.Printf("已补写调用日志 id=%s status=%s err=%T", l.id, l.detail["status"], err)
	}
}

func (s *LogService) Delete(ctx context.Context, ids []string) (int64, error) {
	return s.repo.DeleteLogs(ctx, ids)
}

func (s *LogService) DeleteRange(ctx context.Context, startDate string, endDate string) (int64, error) {
	return s.repo.DeleteLogsInRange(ctx, startDate, endDate)
}

func (s *LogService) CleanupExpired(ctx context.Context, cutoff time.Time) error {
	return s.repo.DeleteLogsBefore(ctx, cutoff)
}
