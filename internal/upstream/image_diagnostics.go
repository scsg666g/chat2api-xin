package upstream

import (
	"crypto/sha256"
	"strconv"
)

// Diagnostics are local to one generation attempt. Keep only bounded labels;
// never forward arbitrary strings, message bodies or asset IDs to the log.
type imageTurnInfo struct {
	asyncType, asyncValue string
	unknown               bool
	role, tool            string
	pointer, generation   bool
}

type imageDiagnostics struct {
	latest       imageTurnInfo
	firstUnknown string
	changes      int
	previous     [sha256.Size]byte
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

func (d *imageDiagnostics) observe(raw any, present bool, info imageTurnInfo) {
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
	if d.latest.asyncType != "" && (info.asyncType != d.latest.asyncType || fingerprint != d.previous) {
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
	last := d.latest
	if last.asyncType == "" || (d.firstUnknown == "" && fields["error_code"] == nil) {
		return
	}
	fields["async_type"] = last.asyncType
	fields["async_value"] = last.asyncValue
	fields["async_changes"] = d.changes
	if d.firstUnknown != "" {
		fields["async_first_unknown"] = d.firstUnknown
	}
	fields["last_message_role"] = last.role
	fields["tool_status"] = last.tool
	fields["image_pointer_seen"] = last.pointer
	fields["image_generation_marker"] = last.generation
}
