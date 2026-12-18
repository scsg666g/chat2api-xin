package service

import (
	"errors"

	"github.com/basketikun/chatgpt2api/internal/repository"
)

// The public error stays in request order. Statistics must consider every
// final image, including a local failure after a policy or upstream error.
type imageOutcome struct {
	blocked, invalid, failed int
	projectFailed            int
	firstFailure             string
}

// Only positive evidence of a project fault affects technical rates.
// Older image_save_failed rows do not distinguish local writes from WebDAV.
func projectFailure(code string, projectImages int) bool {
	return projectImages > 0 || code == "image_temp_storage_full" ||
		code == "image_temp_storage_error" || code == "internal_call_unfinished"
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

func (o *imageOutcome) record(e *ImageError) {
	code := e.Code
	switch neutralImageStatus(code) {
	case "blocked":
		o.blocked++
	case "invalid":
		o.invalid++
	default:
		o.failed++
		var local projectSaveError
		if projectFailure(code, 0) || (code == "image_save_failed" && errors.As(e.Err, &local)) {
			o.projectFailed++
		}
		if o.firstFailure == "" {
			o.firstFailure = code
		}
	}
}
