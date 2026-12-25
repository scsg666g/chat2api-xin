package service

import (
	"errors"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/basketikun/chatgpt2api/internal/config"
)

// publicImageReply already filters transport details. In smart mode prefer
// the full final answer, but fall back to the closed-vocabulary extractors
// for personal records, prompt dumps and other sensitive text.
var sensitiveSessionText = regexp.MustCompile(`(?i)\[已隐藏\]|\x60\x60\x60|[a-z0-9_-]{32,}|\d{6,}|(?:\d[ -]){5,}|` +
	`\b(?:private|confidential|secret|password|token|cookie|authorization|system prompt|developer message|user input|passport|phone number|date of birth|home address)\b|` +
	`姓名|身份信息|身份证|护照|证件号|号码|联系方式|手机号|电话|住址|诊断证明|病历|银行卡|账号|账户|密钥|密码|令牌|内部|系统指令|系统提示词|用户输入|原始提示词|提示词[：:]|^示例[：:]`)

func shareableSessionText(text string) bool {
	return strings.IndexFunc(text, unicode.IsLetter) >= 0 && !sensitiveSessionText.MatchString(text) &&
		!translationHeading.MatchString(text) && !promptHeading.MatchString(text)
}

// The verdict and the wording are separate. These patterns are only used
// for display, after publicImageReply and the same-attempt assistant checks.
// Accept complete sentences, not free-form tails after a recognized prefix.
var (
	sampleAdvice = regexp.MustCompile(`^(?:不过[，,]?|但)?我?可以(?:帮你|为你|为您)?(?:制作|生成|设计|提供|改为)(?:一份|一个|一张)?` +
		`(?:明确|清晰|醒目)?(?:标注|标有|标明|注明|标记)(?:为)?\s*[“「『"]?(?:样本|示例|虚构|非正式文件|仅供示意|无效)` +
		`(?:\s*[/／、]\s*(?:非正式文件|样本|示例|仅供示意|无效))?[”」』"]?的(?:虚构)?(?:示意版本|示意图|版本|样稿|模板|道具|示例|样本|文件)[。！!]?$`)
	editAdvice = regexp.MustCompile(`^(?:但|不过[，,]?)?我?可以(?:帮你|为你|为您)?(?:改为|调整为|改成|制作|生成|提供)(?:一张|一个|一份)?(?:明显|明确)?(?:虚构|非写实|非性化|不含裸露|不涉及真实身份信息|不含个人信息|符合安全要求)的(?:示例|样稿|模板|示意图|影视道具|版本|图片|日常场景|场景)[。！!]?$`)
	// No wildcard names, filenames, numbers or quoted prompts.
	explanationRequest = regexp.MustCompile(`^(?:` + apology + `)?请(?:先|再|重新|再次)?(?:` +
		`(?:上传|提供|更换|补充)(?:一下)?(?:第[一二三]张|[一两二三]张|第二份|一份)?(?:清晰的?|完整的?|原始的?|需要编辑的|需要修改的|更清晰的)?(?:原图|参考图片?|参考照片|源图片?|目标图片?|原始图片|图片|照片|文档|文件|截图|视频截图)(?:作为参考)?|` +
		`(?:说明|描述|补充|提供|标明|指明)(?:一下)?(?:更具体的|具体的?|详细的|清晰的)?(?:图片描述|画面描述|生图提示词|提示词|修改要求|需要修改的区域|需要编辑的区域|修改区域|位置|图片主题)|` +
		`(?:调整|修改|更换|简化)(?:一下)?(?:提示词|参考图|图片描述|图片格式|图片尺寸|图片大小)(?:后重试)?|上传|稍后(?:再试|重试)` +
		`)[。！!]?$`)
	// Without the authenticity clause, a document edit can have many
	// other failure causes. Display what the model said; do not infer policy.
	explanationRecord = regexp.MustCompile(refusedEdit + changeDocument + `(?:这份|该份)?(?:真实|正式|官方)?的?(?:` +
		medicalRecords + `|` + officialRecords + `)(?:上|中|里)?的?` + recordFields + `$`)
	explanationInput = regexp.MustCompile(`^(?:我(?:目前|现在)?|目前)?(?:` +
		`(?:还没有|没有|未|无法|没能)(?:收到|看到|检测到|找到|读取|识别|解析|访问)(?:你|您)?(?:上传的|提供的|提到的|这张|该)?(?:任何|可用的|清晰的|第二张|需要编辑的)?(?:原图|源图片?|参考图片?|参考照片|图片|图像|照片|文档|附件|文件)|` +
		`(?:这张|该|上传的|你上传的|您上传的)?(?:原图|参考图片?|图片|图像|照片|文件)(?:的)?(?:分辨率过低|分辨率太低|太模糊|不清晰|不够清晰|过于模糊|太大|尺寸过大|已损坏|格式不支持|格式无效|格式不受支持|无法读取|无法识别)|` +
		`(?:缺少|需要)(?:一张|第二张|更清晰的|清晰的)?(?:原图|源图|参考图片?|图片|照片|画面描述|提示词)` +
		`)$`)
	explanationAction = regexp.MustCompile(`^我?(?:目前|暂时|现在|在此)?(?:无法|不能|没法|未能|不支持)(?:直接|继续|按要求|按原样|帮你|为你|帮您|为您|协助|帮助|成功){0,2}` +
		`(?:完成|处理|生成|创建|制作|编辑|修改|绘制|修复|合成|转换|还原|满足|执行|进行|识别|读取)(?:或编辑|或修改)?` +
		`(?:这张|这幅|这类|这种|此次|这个|这项|该|你要求的|您要求的|所需的|这次的?)?(?:图片|图像|照片|画面|内容|要求|请求|操作|任务|修改|编辑|图片编辑|图像编辑|图片生成|图像生成|生图请求|编辑请求|图片生成请求|图像生成请求|效果)$`)
	explanationProblem = regexp.MustCompile(`^(?:当前|目前|本次)?(?:图片生成|图像生成|生图|图片编辑|图像编辑)(?:工具|功能|服务|过程)?(?:中)?(?:暂时)?(?:不可用|无法使用|未启用|失败|出现了?(?:技术|系统)?(?:问题|错误|异常|故障)|遇到了?(?:技术|系统)?(?:问题|错误|异常|故障))$`)
	explanationEnglish = regexp.MustCompile(`(?i)^(?:sorry,\s*)?(?:(?:i (?:can['’]t|cannot|couldn['’]t|am unable to) (?:generate|create|edit|read|access|see|find|process) (?:the |this |your |a |an )?(?:reference |uploaded |original )?(?:image|photo|file|request)|i (?:did not|didn['’]t) receive (?:an? |the |your )?(?:reference )?(?:image|photo)|image generation is (?:temporarily )?unavailable)(?:,? (?:because|as) (?:the (?:original |reference )?image is (?:missing|too blurry|too large)|the file format is not supported))?|please (?:upload|provide|re-upload) (?:a |an |the |your )?(?:clearer |second |original |reference )?(?:image|photo|file|image description)|please try again later)[.!]?$`)
)

// Only consider consecutive sentences starting at the beginning. Stop on
// unexpected material rather than searching inside a quoted prompt or script.
func replySentence(text string) (string, string) {
	text = strings.TrimSpace(text)
	for i, r := range text {
		if i > 1024 {
			return "", ""
		}
		if strings.ContainsRune("。！？!?.\r\n", r) {
			end := i + utf8.RuneLen(r)
			return strings.TrimSpace(text[:end]), strings.TrimSpace(text[end:])
		}
	}
	return text, ""
}

func policyExplanation(text, mode string) (string, string) {
	if mode != config.ImagePolicyReason && mode != config.ImagePolicyAdvice {
		return "", ""
	}
	reason, _, fallback := matchImageRefusal(text)
	if reason == "" {
		// Existing verdicts also cover other languages. Only quote a full
		// match with a closed vocabulary, not any arbitrary keyword match.
		first, _ := replySentence(text)
		if explanationAction.MatchString(withoutApology(strings.TrimRight(first, "。！!."))) {
			return first, "拒绝说明"
		}
		for _, pattern := range []*regexp.Regexp{englishImageRefusal, russianImageRefusal, russianContactRefusal, japaneseExploitationRefusal, faEditDenied, persianEditRefusal} {
			if part := pattern.FindString(first); part != "" && strings.TrimRight(part, ".!") == strings.TrimRight(first, ".!") {
				return first, "拒绝原因"
			}
		}
		return "", ""
	}
	if mode == config.ImagePolicyAdvice {
		first, tail := replySentence(refusalBody(text))
		if strings.Join(strings.Fields(first), " ") == reason {
			next, _ := replySentence(tail)
			if sampleAdvice.MatchString(next) || editAdvice.MatchString(next) {
				return reason + next, "拒绝原因与建议"
			}
		}
		return reason + " " + fallback, "拒绝原因与系统建议"
	}
	return reason, "拒绝原因"
}

func matchesFullReply(sentence string, patterns ...*regexp.Regexp) bool {
	for _, pattern := range patterns {
		if pattern.FindString(sentence) == sentence {
			return true
		}
	}
	return false
}

func modelFailureExplanation(e *ImageError, text string) string {
	if errors.Is(e.Err, errTextOnlyPrompt) || errors.Is(e.Err, errImagePromptEcho) {
		return ""
	}
	first, tail := replySentence(text)
	if first == "" || strings.Contains(first, "[已隐藏]") {
		return ""
	}
	if e.Code == "image_generation_unavailable" {
		body := withoutApology(first)
		if isolatedSessionFailure(body) {
			return first
		}
		// A comma may introduce an offer to write a prompt, possibly
		// followed by the entire design brief. Do not copy that tail.
		for _, p := range []*regexp.Regexp{chatImageUnavailable, unavailableImageReply, spanishSession} {
			if lead := p.FindString(body); strings.HasSuffix(lead, "，") || strings.HasSuffix(lead, ",") {
				end := "。"
				if strings.HasSuffix(lead, ",") {
					end = "."
				}
				return strings.TrimSuffix(first, body) + strings.TrimRight(lead, ",，") + end
			}
		}
	}
	if e.Code == "invalid_image_prompt" && matchesFullReply(first, clarifyImageTheme, clarifyImageEdit, clarifyImagePrompt) {
		return first
	}
	if matchesFullReply(first, explanationRequest, photoRequest, videoFrameRequest, documentRequest) {
		return first
	}
	// The Persian matcher also accepts a free-form parenthesized note
	// for classification. Never include that note in the public message.
	if !strings.Contains(first, "(") && secondPhotoRequest.FindString(first) == first {
		return first
	}
	if explanationEnglish.MatchString(first) {
		if next, _ := replySentence(tail); strings.HasPrefix(strings.ToLower(next), "please ") && explanationEnglish.MatchString(next) {
			return first + " " + next
		}
		return first
	}
	if !safeExplanationClauses(first) {
		return ""
	}
	if next, _ := replySentence(tail); explanationRequest.MatchString(next) {
		return first + next
	}
	return first
}

// Combine only complete, known clauses. For example a previously unclassified
// "cannot edit + because the reference is blurry" can be shown without
// changing its status, accounting or retry behavior.
func safeExplanationClauses(sentence string) bool {
	if strings.HasSuffix(sentence, "？") || strings.HasSuffix(sentence, "?") {
		return false
	}
	body := withoutApology(strings.TrimRight(sentence, "。！!."))
	clauses := strings.Split(strings.ReplaceAll(body, ",", "，"), "，")
	if len(clauses) > 3 {
		return false
	}
	for i, clause := range clauses {
		clause = strings.TrimSpace(clause)
		if i > 0 {
			if i == len(clauses)-1 && explanationRequest.MatchString(clause) {
				return true
			}
			clause = strings.TrimPrefix(strings.TrimPrefix(clause, "因为"), "由于")
		}
		if clause == "" || (!explanationInput.MatchString(clause) && !explanationAction.MatchString(clause) && !explanationProblem.MatchString(clause) && !explanationRecord.MatchString(clause)) {
			return false
		}
	}
	return true
}
