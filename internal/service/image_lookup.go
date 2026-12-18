package service

import (
	"context"
	"errors"
	"strings"
	"time"

	chatgpt "github.com/basketikun/chatgpt2api/internal/upstream"
)

var errImageQuotaText = errors.New("上游生图额度不足")

type imageLookup interface {
	Check(context.Context, bool) ([]string, error)
	Poll(context.Context) ([]string, error)
	Stats() (int, string)
	ImageActive() bool
	ImageProcessing() bool
}

type imageReply struct {
	text   string
	policy bool
}

func imageRefusal(text string) bool {
	// Compatibility with legacy final replies that lack is_error. Do not
	// treat arbitrary descriptions/quotations of a policy as a refusal.
	text = strings.ToLower(strings.TrimSpace(text))
	if text == "content_policy_violation" {
		return true
	}
	for _, prefix := range []string{
		"your request ", "this request ", "this image generation request ", "this prompt ",
		"i'm sorry", "i’m sorry", "sorry,", "i can't generate", "i can’t generate", "i cannot generate",
		"抱歉", "很抱歉", "非常抱歉", "该请求", "该提示", "你的请求", "您的请求",
	} {
		if !strings.HasPrefix(text, prefix) {
			continue
		}
		return strings.Contains(text, "violates our content polic") || strings.Contains(text, "violates the content polic") ||
			strings.Contains(text, "does not comply with our content polic") || strings.Contains(text, "doesn't comply with our content polic") ||
			(strings.Contains(text, "违反") && strings.Contains(text, "内容政策"))
	}
	return false
}

// resolveImage never submits a new generation. All lookups happen before the
// original account is released and use the generation (not download) deadline.
func (p imagePlan) resolveImage(ctx context.Context, probe imageLookup, reply imageReply, index int, retry imageRetry, log *CallLog) (ids []string, err error) {
	start := time.Now()
	source := "正常轮询"
	var extra *pollExtension
	var timeoutState, decision string
	var active, processing bool
	defer func() {
		checks, state := probe.Stats()
		if errors.Is(err, chatgpt.ErrImagePolicy) {
			state = "上游内容策略拒绝"
		}
		fields := map[string]any{
			"position": index, "generation_round": retry.number + 1,
			"lookup_count": checks, "lookup_state": state, "lookup_source": source,
			"lookup_ms": time.Since(start).Milliseconds(),
		}
		if err != nil {
			fields["error_code"] = newImageError(err).Code
			var failure *chatgpt.UpstreamHTTPError
			if errors.As(err, &failure) {
				fields["http_status"] = failure.StatusCode
			}
		}
		if decision != "" {
			fields["timeout_state"], fields["timeout_active"], fields["timeout_processing"] = timeoutState, active, processing
			fields["extension_decision"] = decision
		}
		if extra != nil {
			fields["extension_ms"] = time.Since(extra.start).Milliseconds()
			fields["extension_checks"] = checks - extra.before
			fields["retry_eligible"] = extra.retryEligible && p.shared.available(retry.number == 0)
		}
		log.Add("图片查询结束", fields)
	}()
	if reply.text != "" || reply.policy {
		source = "提前查询"
		ids, err = probe.Check(ctx, false)
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		if len(ids) > 0 {
			return ids, err
		}
		if err != nil && !imageRetryable(newImageError(err)) {
			return nil, err
		}
		switch {
		case probe.ImageActive():
			// A pending image or unresolved pointer beats a text hint.
		case reply.policy:
			return nil, chatgpt.ErrImagePolicy
		case imageQuotaDenied(reply.text):
			return nil, errImageQuotaText
		case imageRefusal(reply.text):
			return nil, chatgpt.ErrImagePolicy
		}
		// A transient early read failure is not a new generation: poll the same task.
	}
	source = "正常轮询"
	log.Add("开始轮询上游图片", map[string]any{"position": index, "generation_round": retry.number + 1})
	ids, err = probe.Poll(ctx)
	if cause := context.Cause(ctx); cause != nil {
		return nil, cause
	}
	if err == nil {
		if len(ids) == 0 {
			return nil, chatgpt.ErrImageStream
		}
		return ids, nil
	}
	timeout := errors.Is(err, chatgpt.ErrImagePollTimeout)
	// After transport retries have run out, allow at most one single-shot GET.
	// Never replay the generation POST or retry explicit refusals and rate limits.
	if !timeout && (!p.settings.AdaptivePoll || !chatgpt.TransientImageQuery(err)) {
		return ids, err
	}
	end, eligible := p.lookupDeadline(ctx, retry, timeout)
	var deadline time.Time
	if timeout {
		_, timeoutState = probe.Stats()
		active, processing = probe.ImageActive(), probe.ImageProcessing()
		seconds := p.settings.ActivePollExtend
		if retry.number > 0 {
			seconds = p.settings.RetryPollExtend
		}
		deadline = time.Now().Add(time.Duration(seconds) * time.Second)
		if end.Before(deadline) {
			deadline = end
		}
		if processing {
			log.Add("正常轮询超时，工具仍在处理", map[string]any{"position": index, "generation_round": retry.number + 1})
		}
		switch {
		case !p.settings.AdaptivePoll:
			decision = "动态延长已关闭"
		case seconds <= 0:
			decision = "本轮未配置延长"
		case time.Until(deadline) < time.Second:
			decision = "剩余预算不足"
		case processing:
			decision = "确认图片工具处理中"
		case active:
			decision = "有活动，未确认图片工具处理中"
		default:
			decision = "未发现图片任务活动"
		}
	}
	extend := func() ([]string, error) {
		source = "延长轮询"
		before, _ := probe.Stats()
		extra = &pollExtension{start: time.Now(), before: before, retryEligible: eligible}
		return p.extendImage(ctx, probe, index, retry, log, deadline)
	}
	if processing && p.settings.AdaptivePoll && time.Until(deadline) >= time.Second {
		return extend()
	}
	if !p.settings.PollRecheck {
		return nil, err
	}
	wait := time.Duration(p.settings.RecheckWait) * time.Second
	if time.Until(end) < wait+queryLimit {
		source = "预算不足，跳过复查"
		return nil, err
	}
	reason := "等待原会话复查"
	if !timeout {
		reason = "查询异常，等待原会话复查"
	}
	log.Add(reason, map[string]any{"position": index, "generation_round": retry.number + 1, "recheck_wait_secs": p.settings.RecheckWait})
	if cause := waitLookup(ctx, wait); cause != nil {
		return nil, cause
	}
	if time.Until(end) <= 0 {
		source = "预算不足，跳过复查"
		return nil, err
	}
	source = "原会话复查"
	last, cancel := context.WithTimeout(ctx, min(queryLimit, time.Until(end)))
	defer cancel()
	ids, checkErr := probe.Check(last, true)
	if ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	if len(ids) > 0 {
		return ids, nil
	}
	if checkErr != nil && !imageRetryable(newImageError(checkErr)) {
		return nil, checkErr
	}
	// A live signal can arrive only on the recheck. Its wait and GET consume
	// the same extension window, never a second full allowance.
	if timeout && checkErr == nil && !processing && probe.ImageProcessing() && p.settings.AdaptivePoll && time.Until(deadline) >= time.Second {
		decision = "复查确认图片工具处理中"
		return extend()
	}
	// A transient read failure must not reset the poll retry ceiling.
	return nil, err
}

const queryLimit = 3 * time.Second

type pollExtension struct {
	start         time.Time
	before        int
	retryEligible bool
}

// The generation deadline already excludes time reserved for downloads/saves.
// Protect a possible retry plus its backoff, but use the remaining generation
// budget for the original task when another attempt is no longer possible.
func (p imagePlan) lookupDeadline(ctx context.Context, retry imageRetry, timeout bool) (time.Time, bool) {
	end, _ := ctx.Deadline()
	guard := time.Duration(p.settings.RetryMinimum)*time.Second + retryDelay(retry.number)
	if retry.number < retry.limit && (!timeout || retry.polls < p.settings.PollRetries) && time.Until(end) >= guard && p.shared.available(retry.number == 0) {
		return end.Add(-guard - 250*time.Millisecond), true
	}
	return end, false
}

func waitLookup(ctx context.Context, wait time.Duration) error {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
	return context.Cause(ctx)
}

// Reuse the same probe, account and turn. No new initial wait, transport retry,
// endpoint fallback or extra final recheck is stacked on this bounded window.
func (p imagePlan) extendImage(ctx context.Context, probe imageLookup, index int, retry imageRetry, log *CallLog, end time.Time) ([]string, error) {
	window, cancel := context.WithDeadlineCause(ctx, end, chatgpt.ErrImagePollTimeout)
	defer cancel()
	log.Add("开始延长轮询", map[string]any{"position": index, "generation_round": retry.number + 1, "extension_limit_ms": max(0, time.Until(end).Milliseconds())})
	interval := max(250*time.Millisecond, time.Duration(p.settings.PollIntervalSeconds*float64(time.Second)))
	for n := 1; ; n++ {
		remaining := time.Until(end)
		if remaining <= 0 {
			break
		}
		// Leave room for the final GET even if the configured interval is longer
		// than the window. Its latency counts against the same hard deadline.
		wait := min(interval, remaining-min(time.Second, remaining/2))
		last := remaining-wait <= time.Second
		if err := waitLookup(window, wait); err != nil {
			return nil, err
		}
		if time.Until(end) <= 0 {
			break
		}
		check, stop := context.WithTimeout(window, queryLimit)
		ids, err := probe.Check(check, true)
		stop()
		if cause := context.Cause(ctx); cause != nil {
			return nil, cause
		}
		if len(ids) > 0 {
			return ids, nil
		}
		if err != nil && !chatgpt.TransientImageQuery(err) {
			if window.Err() != nil && errors.Is(err, context.Canceled) {
				break
			}
			return nil, err
		}
		_, state := probe.Stats()
		log.Add("延长轮询复查", map[string]any{"position": index, "generation_round": retry.number + 1, "extension_check": n, "lookup_state": state})
		if last || (err == nil && !probe.ImageProcessing()) {
			break
		}
	}
	if cause := context.Cause(ctx); cause != nil {
		return nil, cause
	}
	return nil, chatgpt.ErrImagePollTimeout
}
