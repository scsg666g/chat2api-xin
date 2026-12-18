package repository

import "gorm.io/gorm"

func NeutralImageStatus(code string) string {
	switch code {
	case "content_policy_violation":
		return "blocked"
	case "invalid_image_request", "invalid_image_prompt", "invalid_image_reference", "image_upload_too_large", "upstream_prepare_rejected":
		return "invalid"
	case "admin_cancelled", "request_context_cancelled":
		return "interrupted"
	}
	return ""
}

// Old logs predate per-image counters. Keep a real failure if a later
// position failed technically, regardless of the error returned to the API.
func HistoricalImageStatus(status string, detail map[string]any) string {
	if status != "failed" || detail["failed_images"] != nil {
		return status
	}
	code, _ := detail["error_code"].(string)
	kind := NeutralImageStatus(code)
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
		switch NeutralImageStatus(reason) {
		case "blocked":
		case "invalid":
			kind = "invalid"
		default:
			return status
		}
	}
	return kind
}

// Normalize only the indexed status. The original JSON remains intact.
func normalizeLogStatuses(db *gorm.DB) error {
	var batch []Log
	return db.Model(&Log{}).Select("id, status, detail").Where("status = ? AND detail NOT LIKE ?", "failed", `%"failed_images"%`).
		FindInBatches(&batch, 100, func(tx *gorm.DB, _ int) error {
			byStatus := map[string][]string{}
			for _, item := range batch {
				if status := HistoricalImageStatus(item.Status, item.Detail); status != item.Status {
					byStatus[status] = append(byStatus[status], item.ID)
				}
			}
			for status, ids := range byStatus {
				if err := tx.Model(&Log{}).Where("id IN ? AND status = ?", ids, "failed").UpdateColumn("status", status).Error; err != nil {
					return err
				}
			}
			return nil
		}).Error
}
