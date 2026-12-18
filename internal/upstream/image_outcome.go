package upstream

import (
	"crypto/sha256"
	"strings"
)

// One snapshot of the current user turn. Never log assistant text or use it
// as a generated image. A final text answer needs a second matching read.
type imageObservation struct {
	info        imageTurnInfo
	ids         []string
	state       string
	err         error
	task        bool
	active      bool
	processing  bool
	fourBlock   string
	fourPending bool
	textKey     [sha256.Size]byte
}

func imageRole(m map[string]any) string {
	author, _ := m["author"].(map[string]any)
	role, _ := author["role"].(string)
	return role
}

// Only a completed error message may use the broader guardrail phrases.
// Ordinary text mentioning a policy is not a rejection.
func imageAssistantError(m map[string]any) error {
	if imageRole(m) != "assistant" || m["end_turn"] != true || m["status"] != "finished_successfully" {
		return nil
	}
	meta, _ := m["metadata"].(map[string]any)
	if meta["is_error"] != true {
		return nil
	}
	for _, src := range []map[string]any{m, meta} {
		if err := imageSignal(src); err != nil {
			return err
		}
	}
	c, _ := m["content"].(map[string]any)
	if c["content_type"] != "text" {
		return nil
	}
	text := strings.ToLower(messageText(m))
	if strings.Contains(text, "content_policy_violation") || strings.Contains(text, "content polic") ||
		strings.Contains(text, "safety policy") || strings.Contains(text, "guardrails") ||
		(strings.Contains(text, "违反") && (strings.Contains(text, "防护限制") || strings.Contains(text, "内容政策"))) {
		return ErrImagePolicy
	}
	return nil
}

func imageToolName(name string) bool {
	return strings.HasPrefix(name, "t2uay3k") || name == "image_gen" || strings.HasPrefix(name, "image_gen.")
}

func finalImageText(m map[string]any) string {
	content, _ := m["content"].(map[string]any)
	meta, _ := m["metadata"].(map[string]any)
	finish, _ := meta["finish_details"].(map[string]any)
	if m["channel"] != "final" || m["end_turn"] != true || m["status"] != "finished_successfully" ||
		(m["recipient"] != nil && m["recipient"] != "all") || content["content_type"] != "text" || meta["is_error"] == true || finish["type"] != "stop" {
		return ""
	}
	return strings.TrimSpace(messageText(m))
}

// Count only output pointers from tool messages, never user reference images.
func (out *imageObservation) collectPointers(content map[string]any, fromTool bool, seen map[string]bool) {
	parts, _ := content["parts"].([]any)
	for _, raw := range parts {
		part, _ := raw.(map[string]any)
		if part["content_type"] != "image_asset_pointer" {
			continue
		}
		out.task = true
		pm, _ := part["metadata"].(map[string]any)
		out.info.pointer = true
		marked := pm["generation"] != nil && pm["generation"] != false
		out.info.generation = out.info.generation || marked
		pointer, _ := part["asset_pointer"].(string)
		id := strings.TrimPrefix(strings.TrimPrefix(pointer, "sediment://"), "file-service://")
		if !fromTool || !marked || id == "" {
			out.state = "图片指针缺少生成标记"
			out.active = true
			continue
		}
		if !seen[id] {
			seen[id] = true
			out.ids = append(out.ids, id)
		}
	}
}

func inspectImageTurn(detail map[string]any) imageObservation {
	msgs := conversationMessages(detail)
	for i := len(msgs) - 1; i >= 0; i-- {
		if imageRole(msgs[i]) == "user" {
			msgs = msgs[i+1:]
			break
		}
	}
	out := imageObservation{state: "未发现生成工具结果", info: imageTurnInfo{role: "无", tool: "未发现工具"}}
	switch detail["async_status"] {
	case nil, "", false, "completed", "finished", "finished_successfully":
	case "in_progress", "pending", "running", "processing", "queued":
		out.active, out.processing = true, true
	default:
		out.active = true
	}
	out.info.unknown = out.active && !out.processing
	var last map[string]any
	var toolErr error
	var unfinished bool
	var imageToolDone bool
	// An unrecognized error is not a refusal, but is unsafe for a quick verdict.
	ambiguous := detail["error"] != nil || detail["error_code"] != nil || detail["is_error"] == true
	seen := map[string]bool{}
	for _, m := range msgs {
		author, _ := m["author"].(map[string]any)
		meta, _ := m["metadata"].(map[string]any)
		content, _ := m["content"].(map[string]any)
		name, _ := author["name"].(string)
		recipient, _ := m["recipient"].(string)
		role := imageRole(m)
		tool := meta["image_gen_async"] == true || imageToolName(name)
		if detail["async_status"] == float64(4) {
			if tool || imageToolName(recipient) {
				imageToolDone = m["status"] == "finished_successfully"
			}
			for _, src := range []map[string]any{m, meta} {
				if src["is_error"] == true || src["error"] != nil || src["error_code"] != nil || imageSignal(src) != nil {
					ambiguous = true
				}
			}
		}
		switch role {
		case "assistant", "tool", "system", "developer":
			out.info.role = role
		default:
			out.info.role = "其他"
		}
		if tool || role == "tool" || imageToolName(recipient) {
			out.info.tool = "未提供状态"
			if s, ok := m["status"].(string); ok {
				out.info.tool = safeImageStatus(s)
			}
		}
		if role == "assistant" {
			last = m
		}
		if tool || role == "tool" || imageToolName(recipient) || meta["image_gen_estimated_duration_ms"] != nil ||
			(role == "assistant" && content["content_type"] == "code") {
			out.task = true
		}
		running := m["status"] == "in_progress" || m["status"] == "pending" || m["status"] == "running" ||
			m["status"] == "processing" || m["status"] == "queued"
		unfinished = unfinished || running
		if tool {
			for _, src := range []map[string]any{m, meta} {
				if err := imageSignal(src); err != nil {
					toolErr = err
				}
			}
			if m["status"] == "failed" || m["status"] == "cancelled" || m["status"] == "canceled" {
				if toolErr == nil {
					toolErr = ErrImageStream
				}
			}
		}
		// Earlier non-image reasoning messages may stay in_progress even
		// after a later, explicit terminal refusal.
		if (running && (tool || role == "tool" || imageToolName(recipient))) ||
			(meta["image_gen_async"] == true && m["status"] == nil) {
			out.active = true
			// Unknown async states and incomplete pointers block early rejection,
			// but only a live image tool warrants an additional polling window.
			if tool || imageToolName(recipient) {
				out.processing = true
			}
		}
		out.collectPointers(content, tool || role == "tool", seen)
	}
	rootErr := imageSignal(detail)
	assistantErr := imageAssistantError(last)
	if detail["async_status"] == float64(4) {
		switch {
		case len(out.ids) > 0:
			out.fourBlock = "已获取生成图片"
		case out.info.pointer || out.info.generation:
			out.fourBlock = "存在图片指针或生成标记"
		case rootErr != nil || toolErr != nil || assistantErr != nil || ambiguous:
			out.fourBlock = "存在异常信号"
		case out.processing:
			out.fourBlock = "图片工具仍在处理"
			out.fourPending = true
		case unfinished:
			out.fourBlock = "仍有未完成的消息"
		case !imageToolDone:
			out.fourBlock = "未确认图片工具已完成"
		case out.info.tool != "finished_successfully":
			out.fourBlock = "最近工具未确认完成"
		}
	}
	switch {
	case len(out.ids) > 0:
		out.state = "已获取生成图片"
	case rootErr != nil:
		out.state, out.err = "上游明确拒绝", rootErr
	case toolErr != nil && toolErr != ErrImageStream:
		out.state, out.err = "上游明确拒绝", toolErr
	case out.active:
		if out.processing {
			out.state = "工具处理中"
		} else if out.state != "图片指针缺少生成标记" && out.info.unknown {
			out.state = "异步状态未知"
		} else if out.state != "图片指针缺少生成标记" {
			out.state = "其他工具活动，未确认生图"
		}
	case assistantErr != nil:
		out.state, out.err = "上游明确拒绝", assistantErr
	case toolErr == ErrImageStream:
		out.state, out.err = "图片工具执行终止", toolErr
	case out.task:
		out.state = "工具消息尚无生成图片"
	case !unfinished:
		if text := finalImageText(last); text != "" {
			id, _ := last["id"].(string)
			out.textKey = sha256.Sum256([]byte(id + "\x00" + text))
			out.state = "纯文字回复待确认"
		}
	}
	return out
}
