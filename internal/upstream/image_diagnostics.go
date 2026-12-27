package upstream

import (
	"crypto/sha256"
	"strconv"
	"strings"
	"time"
)

// Diagnostics are local to one generation attempt. Keep only bounded labels;
// never forward arbitrary strings, message bodies or asset IDs to the log.
type imageTurnInfo struct {
	asyncType, asyncValue string
	unknown               bool
	role, tool            string
	pointer, generation   bool
	finalText             bool
}

type imageDiagnostics struct {
	trace        asyncTrace
	textWait     textWaitTrace
	resultAt     time.Time
	latest       imageTurnInfo
	firstUnknown string
	changes      int
	previous     [sha256.Size]byte
}

// Measure the longest consecutive run, not time since the first reply.
// A changed message or failed read must not bridge two unrelated waits.
type textWaitTrace struct {
	key                 [sha256.Size]byte
	start               time.Time
	reads, longestReads int
	longest             time.Duration
}

func (t *textWaitTrace) reset() {
	t.reads = 0
}

func (t *textWaitTrace) observe(now time.Time, key [sha256.Size]byte) {
	if t.reads == 0 || t.key != key {
		t.key, t.start, t.reads = key, now, 0
	}
	t.reads++
	if span := now.Sub(t.start); t.reads >= 2 && span >= t.longest {
		t.longest, t.longestReads = span, t.reads
	}
}

func (t textWaitTrace) addFields(fields map[string]any, hasImage bool) {
	if t.longestReads == 0 {
		return
	}
	fields["text_wait_reads"] = t.longestReads
	fields["text_wait_ms"] = t.longest.Milliseconds()
	switch {
	case hasImage:
		fields["text_wait_result"] = "后续查询发现图片"
	case fields["error_code"] == "image_poll_timeout":
		fields["text_wait_result"] = "本轮轮询超时"
	default:
		fields["text_wait_result"] = "本轮未发现生成图片"
	}
}

func safeImageStatus(s string) string {
	switch s {
	case "":
		return "空字符串"
	case "in_progress", "pending", "running", "processing", "queued",
		"completed", "finished", "finished_successfully", "done", "success", "succeeded",
		"failed", "finished_with_error", "error", "cancelled", "canceled", "timeout", "timed_out",
		"waiting", "waiting_for_tool", "waiting_for_response", "in_queue", "started", "generating",
		"not_started", "not_run", "incomplete", "blocked", "expired", "paused", "idle",
		"unknown", "none", "async", "true", "false", "0", "1", "2":
		return s
	}
	return "未识别（已隐藏）"
}

func objectState(v map[string]any) (string, string) {
	for _, k := range []string{"status", "state", "code"} {
		if s, ok := v[k].(string); ok && s != "" {
			return k, s
		}
	}
	return "", ""
}

// asyncLabel handles values as decoded by encoding/json. For objects inspect
// only a status field, never serialize the object or display arbitrary keys.
func asyncLabel(raw any, present bool) (string, string) {
	if !present {
		return "missing", "未提供"
	}
	switch v := raw.(type) {
	case nil:
		return "null", "null"
	case bool:
		return "boolean", strconv.FormatBool(v)
	case string:
		return "string", safeImageStatus(v)
	case float64:
		if v >= 0 && v <= 9 && float64(int(v)) == v {
			return "number", strconv.Itoa(int(v))
		}
		return "number", "已隐藏"
	case map[string]any:
		if k, s := objectState(v); k != "" {
			return "object", k + "=" + safeImageStatus(s)
		}
		return "object", "未识别结构"
	case []any:
		return "array", "已隐藏"
	}
	return "other", "已隐藏"
}

func (d *imageDiagnostics) observe(raw any, present bool, info imageTurnInfo, hasImage bool) {
	info.asyncType, info.asyncValue = asyncLabel(raw, present)
	// Distinguish changes between redacted string states in memory only.
	key := info.asyncValue
	switch v := raw.(type) {
	case string:
		key = v
	case float64:
		key = strconv.FormatFloat(v, 'g', -1, 64)
	case map[string]any:
		k, s := objectState(v)
		key = k + "=" + s
	}
	fingerprint := sha256.Sum256([]byte(key))
	changed := d.latest.asyncType != "" && (info.asyncType != d.latest.asyncType || fingerprint != d.previous)
	now := time.Now()
	d.trace.observe(now, raw, info, changed)
	if hasImage {
		d.resultAt = now
	}
	if changed {
		d.changes++
	}
	if info.unknown && d.firstUnknown == "" {
		d.firstUnknown = info.asyncType + ": " + info.asyncValue
	}
	d.previous = fingerprint
	d.latest = info
}

// AddDiagnostics includes recovered unknown states, but keeps ordinary
// successes small. A failed GET must not erase the last decoded observation.
func (p *ImageProbe) AddDiagnostics(fields map[string]any) {
	d := p.diagnostics
	if p.authRefreshTried {
		fields["poll_auth_refresh_attempted"] = true
		fields["poll_auth_refresh_succeeded"] = p.authRefreshSucceeded
	}
	last := d.latest
	if last.asyncType == "" {
		return
	}
	d.trace.addFields(fields, d.resultAt)
	d.textWait.addFields(fields, !d.resultAt.IsZero())
	if p.fourDecision != "" {
		fields["async_4_decision"] = p.fourDecision
	}
	if p.fourSignal != "" {
		fields["async_4_signal"] = p.fourSignal
	}
	if p.fourVerified != "" {
		fields["async_4_confirmed"] = p.fourVerified
	}
	fields["async_changes"] = d.changes
	if d.firstUnknown == "" && fields["error_code"] == nil && d.trace.fourReads == 0 {
		return
	}
	fields["async_type"] = last.asyncType
	fields["async_value"] = last.asyncValue
	if d.firstUnknown != "" {
		fields["async_first_unknown"] = d.firstUnknown
	}
	fields["last_message_role"] = last.role
	fields["tool_status"] = last.tool
	fields["image_pointer_seen"] = last.pointer
	fields["image_generation_marker"] = last.generation
	// Describe the last decoded snapshot only. A completed tool and final
	// text cannot prove a refusal or rule out a late image.
	if fields["error_code"] == "image_poll_timeout" && last.finalText && last.tool == "finished_successfully" &&
		!last.pointer && !last.generation && !p.active && !p.processing && fields["classification_source"] == nil {
		fields["poll_diagnosis"] = "工具已结束，最后一次查询仅有文字回复，未发现图片指针"
	}
}

// One trace per generation attempt. Only safe, typed labels are persisted.
// A gap in successful reads breaks the observed run of numeric 4.
type asyncTrace struct {
	start, firstFour, runStart time.Time
	fourReads                  int
	longestRun                 time.Duration
	path                       []string
}

func (t *asyncTrace) observe(now time.Time, raw any, info imageTurnInfo, changed bool) {
	if len(t.path) == 0 || changed {
		const maxEntries = 8
		label := info.asyncType + ":" + info.asyncValue
		if len(t.path) < maxEntries {
			t.path = append(t.path, label)
		} else {
			// Preserve the prefix and the last state without growing the log.
			t.path[maxEntries-2] = "…"
			t.path[maxEntries-1] = label
		}
	}
	if n, ok := raw.(float64); !ok || n != 4 {
		t.runStart = time.Time{}
		return
	}
	if t.fourReads == 0 {
		t.firstFour = now
	}
	if t.runStart.IsZero() {
		t.runStart = now
	}
	t.fourReads++
	t.longestRun = max(t.longestRun, now.Sub(t.runStart))
}

func (t *asyncTrace) addFields(fields map[string]any, resultAt time.Time) {
	fields["async_path"] = strings.Join(t.path, " → ")
	if t.fourReads == 0 {
		return
	}
	fields["async_4_reads"] = t.fourReads
	fields["async_4_first_ms"] = t.firstFour.Sub(t.start).Milliseconds()
	fields["async_4_span_ms"] = t.longestRun.Milliseconds()
	switch {
	case resultAt.IsZero():
		fields["async_4_result"] = "本轮未发现生成图片"
	case resultAt.Equal(t.firstFour):
		fields["async_4_result"] = "首次观察到 4 时已有图片"
		fields["async_4_to_image_ms"] = int64(0)
	default:
		fields["async_4_result"] = "后续查询发现图片"
		fields["async_4_to_image_ms"] = resultAt.Sub(t.firstFour).Milliseconds()
	}
}
