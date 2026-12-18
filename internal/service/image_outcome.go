package service

import "github.com/basketikun/chatgpt2api/internal/repository"

// The public error stays in request order. Statistics must consider every
// final image, including technical failures after a policy rejection.
type imageOutcome struct {
	blocked, invalid, failed int
	technical                string
}

func neutralImageStatus(code string) string { return repository.NeutralImageStatus(code) }

func ImageStatusLabel(status string) string {
	switch status {
	case "blocked":
		return "安全拦截"
	case "interrupted":
		return "调用中断"
	}
	return "输入无效"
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
