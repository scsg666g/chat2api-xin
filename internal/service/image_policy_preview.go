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
	Hits        []ReplyRuleHit `json:"hits,omitempty"`
	Selected    int            `json:"selected,omitempty"`
	Status      int            `json:"status"`
	Code        string         `json:"code"`
	Message     string         `json:"message"`
	Retryable   bool           `json:"retryable"`
	RetryReason string         `json:"retry_reason,omitempty"`
}

// PreviewImagePolicy assumes a completed text-only reply, without a prompt,
// reference images or tool errors. Never modify the running configuration.
func PreviewImagePolicy(text string, draft config.ImageSettings) (PolicyPreviewDetails, error) {
	var result PolicyPreviewDetails
	if strings.TrimSpace(text) == "" {
		return result, errors.New("请输入模型最终回复")
	}
	if err := draft.NormalizePolicyRules(); err != nil {
		return result, err
	}
	reply := imageReply{rules: imagePlan{settings: draft}.policyRules()}
	r := chatgpt.ImageReplyText{Text: text, Assistant: true, Status: "finished_successfully", Finish: "stop"}
	match := reply.rules.match(text, true, &result.Hits)
	result.Source, result.Ignored, result.Excluded = match.source, match.ignored, match.excluded
	fields := make(map[string]any)
	err := reply.classifyMatchedText(r, chatgpt.ErrImageNotGenerated, fields, match)
	if rule, ok := fields["reply_rule"].(string); ok {
		result.Source, result.Ignored, result.Selected = rule, "", match.index
	} else if match.source != "" && fields["policy_source"] == match.source {
		result.Selected = match.index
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
