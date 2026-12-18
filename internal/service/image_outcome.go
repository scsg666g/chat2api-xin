package service

// The public error stays in request order. Statistics must consider every
// final image, including technical failures after a policy rejection.
type imageOutcome struct {
	blocked, invalid, failed int
	technical                string
}

func neutralImageStatus(code string) string {
	switch code {
	case "content_policy_violation":
		return "blocked"
	case "invalid_image_request", "image_upload_too_large":
		return "invalid"
	case "admin_cancelled", "request_context_cancelled":
		return "interrupted"
	}
	return ""
}

func ImageStatusLabel(status string) string {
	switch status {
	case "blocked":
		return "安全拦截"
	case "interrupted":
		return "调用中断"
	}
	return "输入无效"
}

// Old logs predate per-image counters. Keep a real failure if a later
// position failed technically, regardless of the error returned to the API.
func HistoricalImageStatus(status string, detail map[string]any) string {
	if status != "failed" || detail["failed_images"] != nil {
		return status
	}
	code, _ := detail["error_code"].(string)
	kind := neutralImageStatus(code)
	if kind == "" {
		return status
	}
	if kind == "interrupted" {
		return kind
	}
	events, _ := detail["events"].([]any)
	for _, raw := range events {
		event, _ := raw.(map[string]any)
		if event["message"] != "单图失败" {
			continue
		}
		fields, _ := event["detail"].(map[string]any)
		reason, _ := fields["error_code"].(string)
		switch neutralImageStatus(reason) {
		case "blocked":
		case "invalid":
			kind = "invalid"
		default:
			return status
		}
	}
	return kind
}

func (o *imageOutcome) failures() int { return o.blocked + o.invalid + o.failed }

func (o *imageOutcome) record(code string) {
	switch neutralImageStatus(code) {
	case "blocked":
		o.blocked++
	case "invalid":
		o.invalid++
	default:
		o.failed++
		if o.technical == "" {
			o.technical = code
		}
	}
}
