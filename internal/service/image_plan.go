package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	chatgpt "github.com/basketikun/chatgpt2api/internal/upstream"
)

const (
	MaxImageCount            = 10
	parallelImagesPerRequest = 4
)

func ImageContextError(cause error) *ImageError {
	e := &ImageError{Err: cause, Type: "server_error", Status: http.StatusGatewayTimeout, Code: "request_budget_exceeded"}
	switch {
	case errors.Is(cause, ErrAdminCancelled):
		e.Code = "admin_cancelled"
		e.Status = http.StatusConflict
	case errors.Is(cause, context.Canceled):
		e.Code = "request_context_cancelled"
		e.Status = http.StatusRequestTimeout
	case errors.Is(cause, context.DeadlineExceeded):
		e.Code = "request_deadline_exceeded"
	}
	return e
}

type imagePlan struct {
	outcome  imageOutcome
	failures []ImageFailure
	settings config.ImageSettings
	result   context.Context
	generate context.Context
	partial  bool
	arrived  time.Time
	shared   *imageRetryPool
	batch    *imageBatch
}

func (s *AIService) imagePlan(ctx context.Context, log *CallLog, count int) (imagePlan, func()) {
	slot, _ := ctx.Value(slotKey{}).(*Reservation)
	p := imagePlan{settings: s.config.ImageSnapshot(), arrived: time.Now()}
	task := false
	if slot != nil {
		ctx = slot.EnableImageBudget()
		p.settings = slot.settings
		p.arrived = slot.at
		task = slot.info.Source == "创作台"
		slot.limiter.mu.Lock()
		slot.Total = count
		slot.LogID = log.id
		slot.Stage = "选择账号"
		slot.stages = make([]string, count)
		slot.conversations = make([]*chatgpt.ConversationTrace, count)
		for i := range slot.stages {
			slot.stages[i] = slot.Stage
		}
		slot.limiter.mu.Unlock()
		log.slot = slot
		log.Update(map[string]any{"request_id": slot.ID, "queue_ms": slot.queueMillis(), "budget_until": slot.Until})
	}
	seconds := p.settings.APIBudget
	p.partial = p.settings.APIPartial
	if task {
		seconds = p.settings.TaskBudget
		p.partial = p.settings.TaskPartial
	}
	var stop, finish context.CancelFunc
	p.result, stop = context.WithDeadlineCause(ctx, p.arrived.Add(time.Duration(seconds)*time.Second), ErrImageBudget)
	end, _ := p.result.Deadline()
	p.generate, finish = context.WithDeadlineCause(p.result, end.Add(-time.Duration(p.settings.ResultReserve)*time.Second), ErrImageBudget)
	return p, func() { finish(); stop() }
}

func retryDelay(n int) time.Duration { return time.Duration(1<<min(n, 3)) * 250 * time.Millisecond }

func delayRetry(ctx context.Context, n int) error {
	timer := time.NewTimer(retryDelay(n))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-timer.C:
		return nil
	}
}

// A transfer failure must never trigger a new generation. Both transfer stages
// and generation retries share a per-picture ceiling.
func retryTransfer(ctx context.Context, limit int, budget *int, name string, log *CallLog, index int, op func() error) error {
	for n := 0; ; n++ {
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
		err := op()
		if err == nil {
			return nil
		}
		var upstream *chatgpt.UpstreamHTTPError
		if n >= limit || *budget <= 0 || errors.Is(err, context.Canceled) || (errors.As(err, &upstream) && (upstream.StatusCode < 500 || upstream.RetryAfter != "")) {
			return err
		}
		if e := delayRetry(ctx, n); e != nil {
			return e
		}
		*budget--
		fields := map[string]any{"position": index, "attempt": n + 1}
		if name == "下载图片" {
			recordConnectionReset(fields, err)
		}
		log.Add(name+"重试", fields)
	}
}

// Reserve a first retry for each pending picture when the limit allows.
// Once a picture finishes, its unused reservation is available to other workers.
type imageRetryPool struct {
	mu      sync.Mutex
	left    int
	pending int
}

// Snapshot only: a lookup must not consume or reserve a shared retry.
func (b *imageRetryPool) available(first bool) bool {
	if b == nil {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.left > 0 && (first || b.left > b.pending)
}

func (b *imageRetryPool) take(first bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.left == 0 || (!first && b.left <= b.pending) {
		return false
	}
	if first {
		b.pending--
	}
	b.left--
	return true
}

func (b *imageRetryPool) release() {
	b.mu.Lock()
	b.pending--
	b.mu.Unlock()
}

// Only mark a verified final answer or an explicitly account-scoped
// cooldown. Keep the public error, response mode and accounting unchanged.
type imageRecoveryError struct {
	error
	reason string
}

func (e *imageRecoveryError) Unwrap() error { return e.error }

// Keep the diagnostic through reply wrapping, separate from the positive
// recovery marker. Neither Error() nor the public reply includes this reason.
type imageRecoveryBlocked struct {
	error
	reason string
}

func (e *imageRecoveryBlocked) Unwrap() error { return e.error }

func recoveryReason(e *ImageError) string {
	if e == nil {
		return ""
	}
	if e.Code == "image_upload_rate_limited" && (e.AccountEmail == "" || e.RetryAt.IsZero()) {
		return ""
	}
	var hint *imageRecoveryError
	if errors.As(e.Err, &hint) {
		return hint.reason
	}
	return ""
}

func repeatedInputFailure(previous, current *ImageError) bool {
	if previous == nil || current.Code != "upstream_error" || previous.Code != current.Code {
		return false
	}
	var a, b *chatgpt.UpstreamHTTPError
	return errors.As(previous.Err, &a) && errors.As(current.Err, &b) && (a.StatusCode == 400 || a.StatusCode == 422) && a.StatusCode == b.StatusCode && a.Context == b.Context
}

type imageAttempt func(context.Context, int, map[string]bool, imageRetry, *int) (ImageResult, bool, *ImageError)

func insufficientRetryBudget() *ImageError {
	return &ImageError{Status: 504, Type: "server_error", Code: "insufficient_retry_budget", Err: errors.New("剩余时间不足以重新生成图片")}
}

func (p imagePlan) submissionError(ctx context.Context, retry imageRetry) *ImageError {
	if cause := context.Cause(ctx); cause != nil {
		return ImageContextError(cause)
	}
	// The generation deadline already excludes time reserved for saving results.
	if end, ok := ctx.Deadline(); ok && retry.number > 0 && time.Until(end) < time.Duration(p.settings.RetryMinimum)*time.Second {
		return insufficientRetryBudget()
	}
	return nil
}

func (p imagePlan) one(index int, log *CallLog, attempt imageAttempt) (ImageResult, *ImageError) {
	attempted := make(map[string]bool)
	retry := imageRetry{limit: p.settings.AccountRetries}
	left := retry.limit
	if p.shared != nil {
		defer func() {
			p.batch.finish(index, nil, false)
			if retry.number == 0 {
				p.shared.release()
			}
		}()
	}
	for {
		if cause := context.Cause(p.generate); cause != nil {
			return ImageResult{}, ImageContextError(cause)
		}
		result, again, err := attempt(p.generate, index, attempted, retry, &left)
		p.batch.finish(index, err, err == nil)
		if err == nil {
			result.Position = index
			return result, nil
		}
		if cause := context.Cause(p.result); cause != nil {
			return ImageResult{}, ImageContextError(cause)
		}
		if cause := context.Cause(p.generate); cause != nil && err.Code != "image_download_failed" && err.Code != "image_save_failed" {
			return ImageResult{}, ImageContextError(cause)
		}
		stop := func(message, reason string) {
			fields := map[string]any{
				"position": index, "generation_round": retry.number + 1, "error_code": err.Code,
				"retry_reason": reason, "retry_stop": true, "retry_count": retry.number,
			}
			addRetryBudget(p.generate, fields)
			err.logRetryWindow(fields)
			log.Add(message, fields)
		}
		if err.Code == "image_poll_timeout" {
			log.Add("图片轮询超时", map[string]any{"position": index, "error_code": err.Code})
			retry.polls++
		}
		// A recovery is a single last attempt, even if it fails differently.
		// When selection returns the exact prior cause, nothing was submitted.
		if recoveryReason(retry.previous) != "" {
			if !again && err == retry.previous {
				if p.shared != nil {
					p.shared.mu.Lock()
					p.shared.left++
					p.shared.mu.Unlock()
				}
			} else {
				stop("单次分类重试已用完", "单次补救已用完（1/1），不再重新生成")
			}
			return ImageResult{}, err
		}
		if err.accountID != 0 {
			retry.excludedIDs = append(retry.excludedIDs, err.accountID)
		}
		// Explicit account cooldowns are separate from transient retries. They
		// don't consume the shared multi-image budget, but still obey its deadline.
		if again && err.accountSwitched {
			retry.switches++
			if retry.switches >= max(10, retry.limit+1) {
				stop("已达切换上限", "已达限流或失效账号切换上限")
				return ImageResult{}, err
			}
			fields := map[string]any{"position": index, "switch": retry.switches, "error_code": err.Code}
			err.logRetryWindow(fields)
			log.Add("账号限流或失效，切换其他账号", fields)
			retry.previous = err
			continue
		}
		if !again || !imageRetryable(err) {
			stop("图片重试已跳过", imageRetrySkipReason(err))
			return ImageResult{}, err
		}
		// One chance for opaque 400/422 responses. Repeating the same client
		// error at the same endpoint should not consume all account retries.
		if repeatedInputFailure(retry.previous, err) {
			stop("相同请求错误停止重试", "相同接口连续返回相同的请求错误")
			return ImageResult{}, err
		}
		if err.Code == "image_poll_timeout" && retry.polls > p.settings.PollRetries {
			stop("已达轮询超时重试上限", fmt.Sprintf("轮询超时重试上限为 %d 次", p.settings.PollRetries))
			return ImageResult{}, err
		}
		if left <= 0 {
			stop("已达重试上限", fmt.Sprintf("单图重试总上限为 %d 次", retry.limit))
			return ImageResult{}, err
		}
		end, _ := p.generate.Deadline()
		minimum := time.Duration(p.settings.RetryMinimum) * time.Second
		if time.Until(end) >= minimum {
			if e := delayRetry(p.generate, retry.number); e != nil {
				return ImageResult{}, ImageContextError(e)
			}
		}
		if p.batch != nil && err.confirmedFour != "" && time.Until(end) >= minimum {
			decision := p.batch.verify(p.generate, index, err.confirmedFour, end.Add(-minimum-time.Second))
			if cause := context.Cause(p.generate); cause != nil {
				return ImageResult{}, ImageContextError(cause)
			}
			if decision == stopEmptyRetry {
				stop(decision, decision)
				return ImageResult{}, err
			}
			if decision != "" {
				log.Add(decision, map[string]any{"position": index, "retry_reason": err.confirmedFour, "error_code": err.Code})
			}
		}
		if time.Until(end) < minimum {
			stop("剩余重试时间不足", "剩余时间低于重试要求")
			if recoveryReason(err) != "" {
				return ImageResult{}, err
			}
			return ImageResult{}, insufficientRetryBudget()
		}
		if cause := context.Cause(p.generate); cause != nil {
			return ImageResult{}, ImageContextError(cause)
		}
		next := retry
		if !next.advance(p.generate, err, again) {
			return ImageResult{}, err
		}
		if p.shared != nil && !p.shared.take(retry.number == 0) {
			stop("多图共享重试额度不足", "多图共享重试额度不足")
			return ImageResult{}, err
		}
		retry = next
		left--
	}
}

func (e *ImageError) logRetryWindow(fields map[string]any) {
	if !e.RetryAt.IsZero() {
		fields["retry_at"] = e.RetryAt.Format(time.RFC3339)
	}
	if e.RetryAfter > 0 {
		fields["retry_after_secs"] = e.RetryAfter
	}
}

func addRetryBudget(ctx context.Context, fields map[string]any) {
	if end, ok := ctx.Deadline(); ok {
		fields["retry_remaining_ms"] = max(0, time.Until(end).Milliseconds())
	}
}

const replyRuleStopReason = "自定义回复规则已拦截，不重试"

func imageRetrySkipReason(err *ImageError) string {
	if errors.Is(err.Err, errReplyRuleBlocked) {
		return replyRuleStopReason
	}
	var blocked *imageRecoveryBlocked
	if errors.As(err.Err, &blocked) {
		return blocked.reason
	}
	switch err.Code {
	case "upstream_auth_failed":
		return "上游认证失败，不重复提交生图请求"
	case "content_policy_violation":
		return "明确安全拒绝，不重试"
	case "invalid_image_prompt", "invalid_image_reference", "invalid_image_request", "image_capability_mismatch", "upstream_prepare_rejected":
		return "请求输入或能力不匹配，需调用者修正"
	case "image_not_generated":
		if errors.Is(err.Err, errImageDeclined) {
			return "模型已拒绝执行，未确认可恢复的临时故障"
		}
		return "仅返回文字，未确认可恢复的临时故障"
	case "image_generation_unavailable":
		return "未确认故障仅限当前会话"
	case "image_reference_unavailable":
		return "已收到参考图但未能使用，不重复提交"
	case "image_upload_rate_limited":
		return "参考图上传受限，请等待上传冷却结束"
	case "image_save_failed", "image_download_failed":
		return "图片已生成，传输失败后不重新生成"
	case "insufficient_quota":
		return "没有可用图片额度"
	case "insufficient_retry_budget":
		return "剩余总时间不足"
	case "image_rate_limited", "upstream_image_poll_rate_limited":
		return "上游限流，遵守限流时间"
	default:
		return "错误类别不允许自动重试"
	}
}

// Keep original positions, even when an earlier picture failed or finished last.
func (p *imagePlan) run(count int, log *CallLog, attempt imageAttempt) ([]ImageResult, *ImageError) {
	p.outcome = imageOutcome{}
	p.failures = nil
	// The attempt closure also reads this plan when deciding how much of
	// the deadline to reserve. Publish the same pool before workers start.
	p.shared, p.batch = nil, nil
	slots := make(chan struct{}, parallelImagesPerRequest)
	if count > 1 && p.settings.SharedRetries {
		limit := p.settings.MultiRetries
		if limit == 0 {
			limit = count
		}
		p.shared = &imageRetryPool{left: limit, pending: count}
		p.batch = &imageBatch{slots: slots}
	}
	items := make([]ImageResult, count)
	failures := make([]*ImageError, count)
	// Bound concurrent generations independently of the requested output count.
	// Workers share the original deadline, retry pool and ordered result slots.
	var group sync.WaitGroup
	for i := range count {
		slots <- struct{}{}
		group.Go(func() {
			defer func() { <-slots }()
			items[i], failures[i] = p.one(i, log, attempt)
			if e := failures[i]; e != nil {
				// Pin the same response policy for the slot, its log, and the
				// eventual API or studio error without mutating a shared cause.
				e = e.withResponseSettings(p.settings)
				failures[i] = e
				detail := map[string]any{"position": i, "error_code": e.Code, "http_status": e.Status}
				e.logHint(detail)
				log.Add("单图失败", detail)
			}
		})
	}
	group.Wait()
	var first *ImageError
	saved := make([]ImageResult, 0, count)
	for i, e := range failures {
		if e == nil {
			saved = append(saved, items[i])
		} else {
			p.outcome.record(e)
			p.failures = append(p.failures, e.failure(i))
			if first == nil {
				first = e
			}
		}
	}
	// Keep request-order error codes and per-slot messages stable. Include
	// counts only when no result can be returned and the causes differ.
	o := p.outcome
	if len(saved) == 0 && first != nil && o.failed > 0 && o.blocked+o.invalid > 0 {
		interrupted := false
		for _, e := range failures {
			if neutralImageStatus(e.Code) == "interrupted" {
				interrupted = true
			}
		}
		if !interrupted {
			summary := fmt.Sprintf("生成失败%d张", o.failed)
			if o.blocked > 0 {
				summary += fmt.Sprintf("，安全拦截%d张", o.blocked)
			}
			if o.invalid > 0 {
				summary += fmt.Sprintf("，输入无效%d张", o.invalid)
			}
			first.batchSummary = summary + "。首个错误："
		}
	}
	return saved, first
}

// A cancelled parent alone cannot distinguish a client disconnect from a
// proxy timeout. Report only the observed cause and both effective deadlines.
func (p imagePlan) recordInterruption(detail map[string]any, code string) {
	switch code {
	case "admin_cancelled":
		detail["interruption_cause"] = "管理员取消"
	case "request_context_cancelled":
		detail["interruption_cause"] = "请求上下文取消，来源未确认"
	case "request_deadline_exceeded":
		detail["interruption_cause"] = "上下文截止时间已到"
	case "request_budget_exceeded":
		switch {
		case errors.Is(context.Cause(p.result), ErrImageBudget):
			detail["interruption_cause"] = "请求总预算耗尽"
		case p.generate != nil && errors.Is(context.Cause(p.generate), ErrImageBudget):
			detail["interruption_cause"] = "生成阶段预算耗尽"
		default:
			detail["interruption_cause"] = "请求预算不足"
		}
	default:
		return
	}
	now := time.Now()
	detail["interrupted_at_ms"] = now.UnixMilli()
	if deadline, ok := p.result.Deadline(); ok {
		detail["result_remaining_ms"] = max(0, deadline.Sub(now).Milliseconds())
	}
	if p.generate != nil {
		if deadline, ok := p.generate.Deadline(); ok {
			detail["generation_remaining_ms"] = max(0, deadline.Sub(now).Milliseconds())
		}
	}
}

func (p imagePlan) finish(log *CallLog, count int, results []ImageResult, err *ImageError) ([]ImageResult, error) {
	if cause := context.Cause(p.result); errors.Is(cause, ErrAdminCancelled) || errors.Is(cause, context.Canceled) {
		err = ImageContextError(cause)
	}
	urls := make([]string, 0, len(results))
	for _, result := range results {
		urls = append(urls, result.URL)
	}
	detail := map[string]any{"urls": urls, "requested_count": count, "saved_count": len(results), "total_ms": time.Since(p.arrived).Milliseconds()}
	// Only count final slots. Retries and validation failures before run are not images.
	if len(results)+p.outcome.failures() == count && (err == nil || neutralImageStatus(err.Code) != "interrupted") {
		detail["blocked_images"] = p.outcome.blocked
		detail["invalid_images"] = p.outcome.invalid
		detail["failed_images"] = p.outcome.failed
		if p.outcome.projectFailed > 0 {
			detail["project_failed_images"] = p.outcome.projectFailed
		}
	}
	if err != nil {
		detail["error"], detail["error_code"], detail["http_status"] = imageLogError(err), err.Code, err.Status
		p.recordInterruption(detail, err.Code)
		if p.outcome.firstFailure != "" && p.outcome.firstFailure != err.Code && neutralImageStatus(err.Code) != "interrupted" {
			detail["technical_error_code"] = p.outcome.firstFailure
		}
		if err.Param != nil {
			detail["error_param"] = err.Param
		}
		if err.AccountEmail != "" {
			detail["account_email"] = err.AccountEmail
		}
		if err.ConversationID != "" {
			detail["conversation_id"] = err.ConversationID
		}
		err.logRetryWindow(detail)
		if len(results) == 0 || !p.partial || err.Code == "admin_cancelled" || err.Code == "request_context_cancelled" {
			err.logHint(detail)
			status, stage := "failed", "调用失败"
			if kind := neutralImageStatus(err.Code); kind == "interrupted" || kind != "" && p.outcome.failed == 0 {
				status = kind
				if kind != "interrupted" && p.outcome.invalid > 0 {
					status = "invalid"
				}
				stage = ImageStatusLabel(status)
			}
			log.Save(stage, status, detail)
			return nil, err
		}
		detail["failed_http_status"] = err.Status
		detail["http_status"] = 200
		log.Save(fmt.Sprintf("部分成功 %d/%d", len(results), count), "partial", detail)
	} else {
		log.Save("调用完成", "success", detail)
	}
	return results, nil
}

func (p imagePlan) finishAPI(log *CallLog, count int, results []ImageResult, failure *ImageError) ([]ImageResult, []ImageFailure, error) {
	saved, err := p.finish(log, count, results, failure)
	if err != nil {
		return nil, nil, err
	}
	return saved, p.failures, nil
}
