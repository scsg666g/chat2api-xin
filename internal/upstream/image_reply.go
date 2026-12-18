package upstream

import "strings"

// ImageReplyText is transient. The service redacts and bounds failed replies
// before logging or returning them.
type ImageReplyText struct {
	Text, Status, Finish string
	ToolError            string
	Assistant            bool
	IsError, Partial     bool
}

// ImageErrorText selects a human-readable error and skips inputs, request
// headers, arbitrary metadata and raw tool payloads.
func ImageErrorText(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case map[string]any:
		for _, key := range []string{"error", "message", "detail", "msg"} {
			if s := ImageErrorText(v[key]); strings.TrimSpace(s) != "" {
				return s
			}
		}
	case []any:
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				if s := ImageErrorText(m); s != "" {
					return s
				}
			}
		}
	}
	return ""
}

func visibleImageMessage(m map[string]any) bool {
	meta, _ := m["metadata"].(map[string]any)
	content, _ := m["content"].(map[string]any)
	channel, _ := m["channel"].(string)
	recipient, _ := m["recipient"].(string)
	return imageRole(m) == "assistant" && meta["is_visually_hidden_from_conversation"] != true &&
		(recipient == "" || recipient == "all") && content["content_type"] == "text" &&
		(channel == "final" || channel == "" || (channel == "commentary" && meta["is_error"] == true && m["end_turn"] == true))
}

func visibleImageReply(m map[string]any) ImageReplyText {
	if !visibleImageMessage(m) {
		return ImageReplyText{}
	}
	meta, _ := m["metadata"].(map[string]any)
	finish, _ := meta["finish_details"].(map[string]any)
	r := ImageReplyText{Assistant: true, Text: messageText(m), IsError: meta["is_error"] == true, Partial: m["end_turn"] != true}
	if status, ok := m["status"].(string); ok {
		r.Status = safeImageStatus(status)
	}
	switch finish["type"] {
	case "stop", "length", "content_filter", "error":
		r.Finish = finish["type"].(string)
	}
	return r
}

// Follow only visible assistant text. A new message (including a tool or
// reasoning message) ends the previous patch stream. Replacements overwrite.
func (r *ImageReplyText) observeStream(event map[string]any, capture *bool) {
	nested, _ := event["v"].(map[string]any)
	for _, src := range []map[string]any{event, nested} {
		if m, ok := src["message"].(map[string]any); ok {
			previous := *capture
			*capture = visibleImageMessage(m)
			if !*capture && r.Text != "" {
				r.Partial = true
			}
			if *capture {
				next := visibleImageReply(m)
				if previous && r.Partial && next.Text == "" && !next.Partial {
					next.Text = r.Text
				}
				*r = next
			}
			return
		}
	}
	message := ImageErrorText(event["error"])
	if message == "" && event["type"] == "error" {
		message = ImageErrorText(event)
	}
	if message != "" {
		*capture = false
		*r = ImageReplyText{Text: message, IsError: true}
	} else if *capture {
		r.Text = applyConversationTextPatch(event, r.Text)
	}
}
