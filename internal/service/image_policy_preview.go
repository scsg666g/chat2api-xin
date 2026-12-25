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

// PreviewImagePolicy assumes a completed text-only reply, without a prompt,
// reference images or tool errors. Never modify the running configuration.
func PreviewImagePolicy(text string, draft config.ImageSettings) (PolicyPreview, error) {
	if strings.TrimSpace(text) == "" {
		return PolicyPreview{}, errors.New("请输入模型最终回复")
	}
	if err := draft.NormalizePolicyRules(); err != nil {
		return PolicyPreview{}, err
	}
	reply := imageReply{rules: imagePlan{settings: draft}.policyRules()}
	r := chatgpt.ImageReplyText{Text: text, Assistant: true, Status: "finished_successfully", Finish: "stop"}
	source, ignored, excluded := reply.rules.match(text)
	fields := make(map[string]any)
	reply.classifyMatchedText(r, chatgpt.ErrImageNotGenerated, fields, source, ignored, excluded)
	if rule, ok := fields["reply_rule"].(string); ok {
		source, ignored = rule, ""
	}
	classification, _ := fields["classification_source"].(string)
	return PolicyPreview{Source: source, Ignored: ignored, Excluded: excluded, Classification: classification}, nil
}
