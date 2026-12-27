package upstream

import (
	"crypto/sha256"
	"regexp"
	"strings"
)

// Evidence only. Never resolve, fetch or store the path as an asset.
var imageFileLink = regexp.MustCompile(`(?i)\[[^\]\r\n]{1,128}\]\(sandbox:/mnt/data/[^/\\()\r\n]{1,190}\.(?:png|webp|jpe?g)\)`)

// One snapshot of the current user turn. A final text answer needs a second
// matching read unless the assistant itself reports a terminal error.
type imageObservation struct {
	reply       ImageReplyText
	errorReply  bool
	info        imageTurnInfo
	ids         []string
	state       string
	err         error
	task        bool
	imageTask   bool
	deferred    bool
	active      bool
	processing  bool
	fourBlock   string
	fourSignal  string
	fourPending bool
	finalError  bool
	textKey     [sha256.Size]byte
	waitKey     [sha256.Size]byte // stable final text without an image task; not a verdict by itself

	fileLinkOnly bool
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
	if messageTooLong.MatchString(strings.TrimSpace(text)) {
		return ErrImageMessageTooLong
	}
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

// Only bounded labels leave the probe. An opaque error flag is not evidence
// of a policy refusal, a bad parameter, or a failed tool.
func fourErrorLabel(source string, err error) string {
	switch err {
	case ErrImagePolicy:
		return source + "：内容策略拒绝"
	case ErrImageCapability:
		return source + "：图片能力不支持"
	case ErrImageInput, ErrImageMessageTooLong, ErrImageReference, ErrImagePrompt:
		return source + "：参数无效"
	case ErrImageRateLimit, ErrImageQuota:
		return source + "：请求受限"
	case ErrImageStream:
		return source + "：工具执行终止"
	}
	return source + "：未分类错误"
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
	var uncertainTool bool
	// An unrecognized error is not a refusal, but is unsafe for a quick verdict.
	four := detail["async_status"] == float64(4)
	var unknown string
	if four && (detail["error"] != nil || detail["error_code"] != nil || detail["is_error"] == true) {
		unknown = "会话"
	}
	seen := map[string]bool{}
	for i, m := range msgs {
		author, _ := m["author"].(map[string]any)
		meta, _ := m["metadata"].(map[string]any)
		content, _ := m["content"].(map[string]any)
		name, _ := author["name"].(string)
		recipient, _ := m["recipient"].(string)
		role := imageRole(m)
		tool := meta["image_gen_async"] == true || imageToolName(name)
		if four {
			if tool || imageToolName(recipient) {
				imageToolDone = m["status"] == "finished_successfully"
			}
			out.finalError = i == len(msgs)-1 && role == "assistant" && m["end_turn"] == true &&
				m["status"] == "finished_successfully" && meta["is_error"] == true
			for _, src := range []map[string]any{m, meta} {
				if unknown != "" || (src["is_error"] != true && src["error"] == nil && src["error_code"] == nil && imageSignal(src) == nil) {
					continue
				}
				switch {
				case tool || imageToolName(recipient):
					unknown = "生图工具"
				case role == "assistant" && !out.finalError:
					unknown = "助手消息"
				case role != "assistant":
					unknown = "其他消息"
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
			if m["status"] != "finished_successfully" {
				uncertainTool = true
			}
			out.info.tool = "未提供状态"
			if s, ok := m["status"].(string); ok {
				out.info.tool = safeImageStatus(s)
			}
		}
		if role == "assistant" {
			last = m
		}
		if tool || imageToolName(recipient) || meta["image_gen_estimated_duration_ms"] != nil {
			out.imageTask = true
		}
		if out.imageTask || role == "tool" ||
			(role == "assistant" && content["content_type"] == "code") {
			out.task = true
		}
		running := m["status"] == "in_progress" || m["status"] == "pending" || m["status"] == "running" ||
			m["status"] == "processing" || m["status"] == "queued"
		unfinished = unfinished || running
		if tool {
			for _, src := range []map[string]any{m, meta} {
				if message := ImageErrorText(src["error"]); message != "" {
					out.reply.ToolError = message
				}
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
	reply := visibleImageReply(last)
	if reply.Text == "" {
		message := ImageErrorText(detail["error"])
		if message == "" {
			message = ImageErrorText(detail["detail"])
		}
		reply = ImageReplyText{Text: message, IsError: message != ""}
	}
	reply.ToolError = out.reply.ToolError
	out.reply = reply
	if four {
		switch {
		case rootErr != nil:
			out.fourSignal = fourErrorLabel("会话", rootErr)
		case toolErr != nil:
			out.fourSignal = fourErrorLabel("生图工具", toolErr)
		case assistantErr != nil:
			out.fourSignal = fourErrorLabel("助手终态", assistantErr)
		case unknown != "":
			out.fourSignal = fourErrorLabel(unknown, nil)
		case out.finalError:
			out.fourSignal = fourErrorLabel("助手终态", nil)
		}
		switch {
		case len(out.ids) > 0:
			out.fourBlock = "已获取生成图片"
		case out.info.pointer || out.info.generation:
			out.fourBlock = "存在图片指针或生成标记"
		case out.processing:
			out.fourBlock = "图片工具仍在处理"
			out.fourPending = out.fourSignal == ""
		case unfinished:
			out.fourBlock = "仍有未完成的消息"
		case rootErr != nil || toolErr != nil || assistantErr != nil || unknown != "":
			out.fourBlock = out.fourSignal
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
	case four && (out.processing || out.info.pointer):
		// A live tool or pending output can outlast an assistant reply.
		if out.processing {
			out.state = "工具处理中"
		}
	case four && out.finalError && assistantErr != nil:
		out.state, out.err = "上游明确拒绝", assistantErr
	case four && toolErr == ErrImageStream && !unfinished:
		out.state, out.err = "图片工具执行终止", toolErr
	case four && out.fourSignal != "":
		out.state = out.fourSignal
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
	}
	// A completed helper tool can precede a request for a missing photo
	// or a research-only answer. Never use an earlier reply as the verdict.
	if !unfinished && !out.active && len(out.ids) == 0 && out.err == nil && reply.Assistant {
		text := finalImageText(last)
		out.deferred = !out.imageTask && out.info.role == "assistant" &&
			(!out.task || out.info.tool == "finished_successfully") && ImageGenerationDeferred(text)
		uncertain := uncertainTool || out.info.role != "assistant" ||
			detail["error"] != nil || detail["error_code"] != nil || detail["is_error"] == true
		if out.task && uncertain {
			return out
		}
		if text != "" {
			out.info.finalText = !uncertain && !reply.Partial && !reply.IsError
			id, _ := last["id"].(string)
			key := sha256.Sum256([]byte(id + "\x00" + text))
			out.fileLinkOnly = !uncertain && !out.info.pointer && !reply.Partial && !reply.IsError &&
				(!out.task || out.info.tool == "finished_successfully") && imageFileLink.MatchString(text)
			if !uncertain && !out.imageTask {
				out.waitKey = key
			}
			if out.task && !RequestsImageUpload(text) && !out.deferred {
				return out
			}
			out.textKey = key
			out.state = "纯文字回复待确认"
		}
	}
	// Only associate a visible assistant error with its own terminal signal.
	// A tool or conversation error can supersede the assistant's explanation.
	out.errorReply = assistantErr != nil && out.err == assistantErr &&
		reply.Assistant && !unfinished && !out.processing && !out.info.pointer
	return out
}
