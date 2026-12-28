package service

import (
	"errors"
	"strings"

	"github.com/basketikun/chatgpt2api/internal/config"
	chatgpt "github.com/basketikun/chatgpt2api/internal/upstream"
)

type PolicyPreview struct {
	Source         string `json:"source,omitempty"`
	Ignored        string `json:"ignored,omitempty"`
	Excluded       string `json:"excluded,omitempty"`
	Classification string `json:"classification"`
}

type ReplyRuleHit struct {
	Index   int    `json:"index"`
	Pattern string `json:"pattern"`
	Kind    string `json:"kind"`
	Ignored string `json:"ignored,omitempty"`
}

type PolicyPreviewDetails struct {
	PolicyPreview
	Version     string         `json:"version"`
	RuleReason  string         `json:"rule_reason,omitempty"`
	Hits        []ReplyRuleHit `json:"hits,omitempty"`
	Selected    int            `json:"selected,omitempty"`
	Original    string         `json:"original_classification,omitempty"`
	Status      int            `json:"status"`
	Code        string         `json:"code"`
	Message     string         `json:"message"`
	Retryable   bool           `json:"retryable"`
	RetryReason string         `json:"retry_reason,omitempty"`
}

// PreviewImagePolicy assumes a completed text-only reply, without a prompt,
// reference images or tool errors. Never modify the running configuration.
func PreviewImagePolicy(text string, draft config.ImageSettings) (PolicyPreviewDetails, error) {
	return PreviewImageReply(text, draft, 0)
}

// PreviewImageReply evaluates only the provided final text. A replay can
// distinguish missing input from an unreadable, already supplied reference.
func PreviewImageReply(text string, draft config.ImageSettings, references int) (PolicyPreviewDetails, error) {
	var result PolicyPreviewDetails
	if references < 0 {
		return result, errors.New("参考图片数量不能为负数")
	}
	if strings.TrimSpace(text) == "" {
		return result, errors.New("请输入模型最终回复")
	}
	if err := draft.NormalizePolicyRules(); err != nil {
		return result, err
	}
	result.Version = draft.ReplyRuleVersion()
	reply := imageReply{rules: imagePlan{settings: draft}.policyRules(), references: references}
	r := chatgpt.ImageReplyText{Text: text, Assistant: true, Status: "finished_successfully", Finish: "stop"}
	match := reply.rules.match(text, true, &result.Hits)
	result.Source, result.Ignored, result.Excluded = match.source, match.ignored, match.excluded
	fields := make(map[string]any)
	err := reply.classifyMatchedText(r, chatgpt.ErrImageNotGenerated, fields, match)
	result.RuleReason, _ = fields["reply_rule_reason"].(string)
	result.Selected, _ = fields["reply_rule_index"].(int)
	result.Original, _ = fields["reply_rule_original"].(string)
	if rule, ok := fields["reply_rule"].(string); ok {
		result.Source, result.Ignored = rule, ""
	}
	result.Classification, _ = fields["classification_source"].(string)
	// A frequency signal on the text path is converted to 429 after lookup.
	if result.Classification == "请求限流" && errors.Is(err, chatgpt.ErrImageNotGenerated) {
		err = chatgpt.ErrImageRateLimit
	}
	failure := newImageError(withImageReply(err, text, "AI 最终回复")).withResponseSettings(draft)
	result.Status, result.Code, result.Message = failure.Status, failure.Code, failure.PublicMessage()
	result.Retryable = imageRetryable(failure)
	result.RetryReason, _ = fields["retry_reason"].(string)
	return result, nil
}
