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
	if err == nil && len(ids) == 0 {
		return nil, chatgpt.ErrImageStream
	}
	if !errors.Is(err, chatgpt.ErrImagePollTimeout) || !p.settings.PollRecheck {
		return ids, err
	}

	// If a regeneration would still be possible, do not spend its minimum
	// budget or its retry backoff on this optional final check.
	wait := time.Duration(p.settings.RecheckWait) * time.Second
	const queryLimit = 3 * time.Second
	end, _ := ctx.Deadline()
	guard := time.Duration(p.settings.RetryMinimum)*time.Second + retryDelay(retry.number)
	if retry.number < retry.limit && retry.polls < p.settings.PollRetries && time.Until(end) >= guard {
		end = end.Add(-guard - 250*time.Millisecond)
	}
	if time.Until(end) < wait+queryLimit {
		source = "预算不足，跳过复查"
		return nil, err
	}
	log.Add("等待原会话复查", map[string]any{"position": index, "recheck_wait_secs": p.settings.RecheckWait})
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	case <-timer.C:
	}
	if ctx.Err() != nil {
		return nil, context.Cause(ctx)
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
	if checkErr != nil {
		// A transient read failure must not reset the poll retry ceiling.
		if !imageRetryable(newImageError(checkErr)) {
			return nil, checkErr
		}
		return nil, chatgpt.ErrImagePollTimeout
	}
	if len(ids) == 0 {
		return nil, chatgpt.ErrImagePollTimeout
	}
	return ids, nil
}
