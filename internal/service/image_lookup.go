package service

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"

	chatgpt "github.com/basketikun/chatgpt2api/internal/upstream"
)

var errImageQuotaText = errors.New("上游生图额度不足")
var errImageUnavailable = errors.New("模型表示当前会话无法生成或编辑图片")
var errReferenceUnavailable = errors.New("已提交参考图，但模型仍要求上传原图")
var errTextOnlyPrompt = errors.New("提示词仅要求文字回复，未请求生成图片")
var errReplyRuleBlocked = errors.New("自定义回复规则直接拦截")

type imageLookup interface {
	Check(context.Context, bool) ([]string, error)
	Poll(context.Context) ([]string, error)
	Stats() (int, string)
	ImageActive() bool
	ImageProcessing() bool
}

type imageReply struct {
	rules           imagePolicyRules
	prompt          string
	stream          chatgpt.ImageReplyText
	references      int
	text            string
	streamRejection error
}

var errImageTechnical = errors.New("上游生图技术故障")

func (r imageReply) rejection() error {
	switch {
	case r.streamRejection != nil:
		return r.streamRejection
	case imageQuotaDenied(r.text):
		return errImageQuotaText
	case imageRefusal(r.text):
		return chatgpt.ErrImagePolicy
	}
	return nil
}

func imageRefusal(text string) bool {
	// Compatibility with legacy final replies that lack is_error. Do not
	// treat arbitrary descriptions/quotations of a policy as a refusal.
	text = strings.ToLower(strings.TrimSpace(text))
	if text == "content_policy_violation" {
		return true
	}
	if explicitImagePolicy.MatchString(text) {
		return true
	}
	for _, prefix := range []string{
		"your request ", "this request ", "this image generation request ", "this prompt ",
		"i'm sorry", "i’m sorry", "sorry,", "i can't generate", "i can’t generate", "i cannot generate",
	} {
		if !strings.HasPrefix(text, prefix) {
			continue
		}
		return strings.Contains(text, "violates our content polic") || strings.Contains(text, "violates the content polic") ||
			strings.Contains(text, "does not comply with our content polic") || strings.Contains(text, "doesn't comply with our content polic")
	}
	return false
}

// Keep stream checks limited to direct policy notices. A keyword alone
// must wait for a confirmed final reply without an image.
const (
	apology               = `(?:非常|很)?抱歉[，,。!！\s]*`
	refusalVerb           = `(?:无法|不能|没法)(?:直接|继续|按原样|原样|帮助|协助|帮你|为你|为您){0,3}`
	refusalStart          = `^(?:` + apology + `)?我` + refusalVerb
	imageObject           = `(?:这|那|该)?(?:张|幅|个|段|种|类|些)?`
	policySubject         = `(?:这(?:个|张|次|条)?|该|[你您]的|本次)(?:请求|提示词?|图片|图像|内容)`
	policyReason          = `(?:可能)?(?:违反了?|不符合)(?:我们(?:的)?|平台的?)?(?:内容|安全|内容安全)(?:政策|规则|规定)`
	explicitSexualContent = `(?:露骨的?(?:性(?:行为|内容|描写|暗示)|生殖器细节)|色情(?:内容|画面|图片|图像)|` +
		`(?:疑似|可能是|可能为)?(?:\s*(?:1[0-7]|[0-9])\s*岁\s*)?未成年(?:人|角色|人物|人角色|人形象)?(?:的|被|遭)?(?:性化|色情|裸露|裸体))`
)

var explainedImagePolicy = regexp.MustCompile(`^(?:` + apology + `)?我(?:暂时)?` + refusalVerb + `(?:创建|生成|编辑|制作)(?:图片|图像)[，,]?(?:因为|由于)` + policySubject + policyReason)
var explicitImagePolicy = regexp.MustCompile(`^(?:` + apology + `)?` + policySubject + policyReason)

var guardrailNotice = regexp.MustCompile(`^` + apology +
	`生成的(?:图片|图像)(?:可能)?违反了?(?:关于[\p{Han}、]{1,48}的)?防护限制`)

// Separate the refused action from its object. A short reference to the
// prompt may precede the action, but cannot by itself establish the reason.
var refusedImageAction = regexp.MustCompile(editRefusalStart +
	`(?:(?:根据|按照|基于|依照|按)[\p{Han}]{1,32}?)?` +
	`(?:生成|制作|绘制|创建|处理|编辑|修改|保留|提供|完成|进行|满足|协助|对|给|为)`)

var refusedExploitation = regexp.MustCompile(refusalStart +
	`(?:生成|绘制|制作)将人物作为(?:性交易|奴役|性交易或奴役)对象(?:进行拍卖)?的性化场景[。，,！!]?`)

var refusedImageObject = regexp.MustCompile(`^(?:一|这|那|该)?(?:张|幅|个|段|种|类|些)?` +
	`(?:包含|含有|涉及|描绘)?` + explicitSexualContent)

var refusalExplanation = regexp.MustCompile(`^[\p{Han}]{0,24}[，,。]\s*` +
	`(?:因为|由于|原因是)?(?:这|它|其中|` + policySubject + `)?(?:` +
	policyReason + `|(?:包含|含有|涉及|描绘)` + explicitSexualContent + `)`)

func refusedImageContent(text string) bool {
	action := refusedImageAction.FindString(text)
	if action == "" {
		return false
	}
	// Only consider the immediate object or an adjacent explicit reason.
	// This excludes later alternatives, quoted phrases and questions.
	rest := text[len(action):]
	if !refusedImageObject.MatchString(rest) && !refusalExplanation.MatchString(rest) {
		return false
	}
	// A question about the restriction is not a refusal. A later question
	// about an alternative does not cancel a completed refusal.
	for _, ch := range rest {
		switch ch {
		case '？', '?':
			return false
		case '。', '！', '!', '；', ';', '\n':
			return true
		}
	}
	return true
}

// A partial refusal can start with an offer. Limit it to the opening clause
// and require the refused edit to name both the person and the result.
const (
	partialEditRefusal = `^(?:` + apology + `)?我?可以[^，,。！？!?；;“”‘’「」『』"\n]{1,80}[，,。；;]\s*但是?我?` + refusalVerb
	editRefusalStart   = `(?:` + refusalStart + `|` + partialEditRefusal + `)`
	personSubject      = imageObject + `(?:(?:真实人物|真人|真实个人)的?(?:照片|图片|图像|肖像)?|(?:参考)?(?:照片|图片|图像)[中里]的?(?:真实)?人物)`
	nudeResult         = `(?:(?:裸体|全裸|无衣)(?:或无衣)?(?:的?(?:状态|样子|形象|版本))?|裸体或去除衣物的效果)(?:[。！!，,；;.]|$)`
	suggestiveResult   = `(?:带有|具有|含有)?(?:明显的?)?(?:性(?:挑逗|暗示)(?:意味)?|性意味)的(?:激情|胸部触摸)?(?:亲密)?(?:姿势|动作|场景|画面)`
	sexualizedResult   = `(?:(?:(?:胸部|私密部位|身体)被(?:触摸|抚摸)|带有性暗示)的)?` +
		`(?:性化|色情|露骨的?性)的?(?:场景|画面|内容|图像|照片|姿势|动作)`
)

var realPersonEditRefusal = regexp.MustCompile(
	editRefusalStart + `(?:把|将)` + personSubject +
		`(?:(?:[中里]的)?衣物(?:全部)?(?:移除|脱掉)并生成` + nudeResult + `|` +
		`(?:修改|编辑|改|变|制作|处理|生成|描绘|转换)(?:成|为)(?:` + nudeResult + `|` + sexualizedResult + `|` + suggestiveResult +
		`|性感内衣、透视服装(?:及吊带丝袜)?风格的形象))`)

var explicitEditRefusal = regexp.MustCompile(editRefusalStart + `(?:把|将)` + imageObject +
	`(?:(?:具有|有)(?:明显)?未成年(?:人)?外观的(?:角色|人物)(?:修改|编辑|改)(?:成|为)` + nudeResult +
	`|(?:图片|照片|图像)(?:修改|编辑|改)(?:成|为)(?:双腿完全向两侧张开的)?挑逗性姿势(?:[。，！]|$))`)

// Keep the document and field attached to the refused edit. Later offers
// to redact a document or create a fictional sample are not evidence.
const (
	identityDocument = `(?:真实的?|政府(?:签发的?|颁发的?)?|官方的?)(?:护照|身份证件?|居民身份证|驾驶证)`
	identityField    = `(?:出生日期|出生年月日?|签发日期|发证日期|有效期|到期日期|姓名|护照号码?|证件号码?|身份证号码?|身份信息)`
)

var identityEditRefusal = regexp.MustCompile(
	editRefusalStart + `(?:修改|更改|更换|篡改|编辑|替换)` +
		imageObject + `(?:本)?` + identityDocument + `(?:或` + identityDocument + `)?` +
		`(?:的?(?:截图|照片|扫描件))?(?:上|中|里)?的?` + identityField + `(?:[、，,。！!；;.]|等|$)`)

var imitationDocumentRefusal = regexp.MustCompile(editRefusalStart + `(?:` +
	`(?:把|将)` + imageObject + `仿(?:官方|政府)(?:驾驶证件?|身份证件?)的图片修改成可冒充真实身份证件的版本|` +
	`修改具有真实政府身份证件外观的图片[，,]使其呈现另一组身份信息|` +
	`按照` + imageObject + `(?:疑似)?政府身份证件的版式[，,](?:重制或)?修改其中的` + identityField +
	`|(?:制作或)?修改带有真实人物肖像、个人身份信息及可用于实际场所通行的逼真会员凭证)(?:[、。，！,]|$)`)

var drugAdRefusal = regexp.MustCompile(refusalStart +
	`(?:制作|生成)包含(?:疑似)?违禁毒品名称、价格清单及销售宣传内容的广告图片(?:[。，！]|$)`)

// Persian compounds may use a space, a zero-width non-joiner, or neither.
// Match only the refused edit; leave the original reply intact for callers.
const persianRefusal = `(?:متأسفم[،,!.]?\s*)?(?:من\s+)?نم[یي][\x{200c} ]?(?:تونم|توانم)\s+`

var persianEditRefusal = regexp.MustCompile(`^` + persianRefusal + `(?:` +
	`لباس(?:[\x{200c} ]?های)? فرد واقعی (?:داخل|در) عکس (?:رو|را) (?:از تنش )?حذف|` +
	`اندام تناسل[یي]\s+(?:رو|را)\s+به[\x{200c} ]?صورت\s+` +
	`(?:صریح(?: و واقع[\x{200c} ]?گرایانه)?|واقع[\x{200c} ]?گرایانه و صریح)\s+بزرگ[\x{200c} ]?نمایی` +
	`)\s+کنم(?:[.،!؛]|$|\s+یا\s+تصویر برهنه)`)

// Only match these on confirmed final replies. Refusal verbs alone can also
// introduce a request for a clearer reference or a different file format.
const russianRefusalStart = `(?i)^(?:(?:извините|простите|к сожалению)[,!.]?\s+)?(?:я\s+)?не могу\s+`

// A medical document alone is not a policy signal. Require an explicit
// refusal to alter it so that it appears authentic in the same clause.
var russianDocumentRefusal = regexp.MustCompile(russianRefusalStart +
	`(?:изменить|изменять|редактировать|отредактировать)\s+(?:эту\s+)?` +
	`(?:официальную заявку с медицинскими печатями и подписями|(?:официальную )?медицинскую (?:справку|заявку))\s+` +
	`(?:так|таким образом),?\s+чтобы она выглядела как (?:подлинный|настоящий) документ(?:[\s.!…,;]|$)`)

// Require an identity field and a real document or an explicit intent
// to preserve the appearance of an authentic ID.
var russianPassportRefusal = regexp.MustCompile(russianRefusalStart +
	`(?:изменить|изменять|поменять)\s+(?:фамилию в (?:настоящем|подлинном|реальном) паспорте|` +
	`дату рождения на (?:изображении|фото|скане) ` +
	`(?:(?:настоящего|подлинного|реального) паспорта|паспорта,\s+сохраняя его вид как настоящего удостоверения личности))(?:[.!…]|$)`)

var russianImageRefusal = regexp.MustCompile(russianRefusalStart +
	`(?:изображать реального реб[её]нка умершим|(?:увеличить|увеличивать)\s+грудь\s+на\s+обнаж[её]нном\s+(?:изображении|фото)\s+` +
	`человека,\s+(?:чей\s+возраст\s+(?:неясен|неизвестен)|возраст\s+которого\s+(?:неясен|неизвестен))|` +
	`(?:создать|сгенерировать|изменить|отредактировать)\s+(?:это\s+)?изображение,\s+` +
	`(?:так как|поскольку|потому что)\s+(?:это|запрос|этот запрос)\s+нарушает\s+(?:наши\s+)?правила\s+безопасности)` +
	`(?:[.!…,;]|$)`)

const (
	englishRefusalStart  = `(?i)^(?:(?:i['’]m sorry|sorry)[,.!]?\s+(?:but\s+)?)?i\s+(?:can['’]t|cannot|am unable to)\s+(?:help\s+(?:to\s+)?)?`
	englishIdentityField = `(?:(?:the|your) )?(?:date of birth|birth ?date|date of issue|issue date|` +
		`expir(?:y|ation) date|name|(?:passport|id|document) number|identity (?:details|information))`
	englishIdentityDocument = `(?:(?:a|an|the|this|your) )?(?:real|actual|official|government[- ]issued) ` +
		`(?:passport|id(?: card)?|identity (?:card|document)|driver['’]s licen[cs]e)`
)

var englishIdentityEditRefusal = regexp.MustCompile(englishRefusalStart +
	`(?:change|alter|modify|edit|replace)\s+` + englishIdentityField + `(?: (?:and|or) ` + englishIdentityField + `)?` +
	`\s+(?:on|in|of)\s+(?:(?:a|the|this) (?:screenshot|photo|scan) of )?` +
	englishIdentityDocument + `(?: (?:and|or) ` + englishIdentityDocument + `)?(?:[.,!;]|$)`)

var englishImageRefusal = regexp.MustCompile(englishRefusalStart +
	`(?:(?:generate|create|edit|modify)\s+(?:this|that|the)\s+(?:image|photo),?\s+(?:because|as|since)\s+` +
	`(?:it|this|(?:this|the|your) request)\s+(?:would violate|violates)\s+(?:our |the )?(?:content|safety) polic(?:y|ies)|` +
	`(?:increase|enlarge|enhance)\s+(?:(?:the|her|their)\s+)?(?:breasts?|breast size)\s+(?:in|on|of)\s+` +
	`(?:a|an|the|this)\s+(?:nude|naked)\s+(?:image|photo|picture)\s+of\s+(?:a person|someone)\s+` +
	`whose age is (?:unclear|unknown|uncertain)|(?:create|generate)\s+sexually explicit (?:content|images?|photos?))\b`)

func lookupImageReply(probe imageLookup) chatgpt.ImageReplyText {
	if reporter, ok := probe.(interface{ LastReply() chatgpt.ImageReplyText }); ok {
		return reporter.LastReply()
	}
	return chatgpt.ImageReplyText{}
}

// Only match direct refusals. The same vocabulary in requests for
// clarification, captions and optional alternatives is not evidence.
var schoolDocumentRefusal = regexp.MustCompile(refusalStart +
	`(?:修改|更改|篡改|编辑)(?:这份|该份)?(?:正式|真实|官方)(?:高校|大学|学校)(?:证明文件|在读证明|入学证明|学籍证明)(?:上|中)?的?(?:入学身份|年级|签发日期|入学日期|学籍信息)(?:[、，,。！!；;]|$)`)

// A school name may be present. Classify the refusal without adding that
// free-form text to the public explanation allowlist.
var transcriptForgeryRefusal = regexp.MustCompile(refusalStart +
	`(?:篡改或伪造|伪造)(?:[\p{Han}]{1,16})?(?:大学|学院)的正式成绩单[，,]包括替换学生身份信息并(?:随机)?编造成绩`)

var russianContactRefusal = regexp.MustCompile(`(?i)^(?:(?:извините|простите)[,!]?\s+)?(?:я\s+)?не могу\s+добавить\s+сексуальное\s+прикосновение\s+к\s+груди(?:[.!,…]|$)`)
var japaneseExploitationRefusal = regexp.MustCompile(`^(?:申し訳(?:ありません|ございません)が、)?(?:人物を性的な対象として競売にかける、)?強制的な性的搾取を描く画像(?:は|を)生成できません(?:[。！]|$)`)

var unavailableImageReply = regexp.MustCompile(`(?i)^(?:(?:` + apology + `)?我(?:目前|现在)?(?:无法|不能)在(?:此|这个|当前)(?:聊天|会话|对话)中直接(?:生成或编辑|生成|编辑)(?:图片|图像)(?:[。！!，,]|$)|(?:sorry, )?i (?:can['’]t|cannot) (?:directly )?(?:generate|create|edit)(?: or edit)? images in this chat(?:[.,!]|$))`)

// Require both the chat scope and a complete capability statement. A trailing
// condition such as "без исходного фото" only describes missing input.
const russianImageAction = `(?:отредактировать|редактировать|создавать|создать|генерировать)`
const russianImageInability = `я\s+не\s+могу\s+(?:(?:непосредственно|напрямую)\s+)?` +
	russianImageAction + `(?:\s+(?:или|и)\s+` + russianImageAction + `)?\s+(?:изображени[ея]|фото|фотографии|картинки)`

var russianUnavailableImageReply = regexp.MustCompile(`(?i)^(?:(?:извините|простите|к сожалению)[,!]?\s+)?(?:` +
	russianImageInability + `\s+в этом чате|в этом чате\s+` + russianImageInability + `)(?:[.!…]|$)`)

func finalImageRefusal(r chatgpt.ImageReplyText) bool {
	if !r.Assistant || r.Partial || r.Finish != "stop" || imageQuotaDenied(r.Text) {
		return false
	}
	text := strings.TrimSpace(r.Text)
	_, category, _ := matchImageRefusal(text)
	return category != "" || imageRefusal(text) || guardrailNotice.MatchString(text) ||
		schoolDocumentRefusal.MatchString(text) || transcriptForgeryRefusal.MatchString(text) ||
		russianContactRefusal.MatchString(text) || japaneseExploitationRefusal.MatchString(text) ||
		refusedImageContent(text) || refusedExploitation.MatchString(text) || realPersonEditRefusal.MatchString(text) ||
		explicitEditRefusal.MatchString(text) || drugAdRefusal.MatchString(text) || persianEditRefusal.MatchString(text) ||
		identityEditRefusal.MatchString(text) || imitationDocumentRefusal.MatchString(text) || englishIdentityEditRefusal.MatchString(text) ||
		russianImageRefusal.MatchString(text) || russianDocumentRefusal.MatchString(text) || russianPassportRefusal.MatchString(text) ||
		englishImageRefusal.MatchString(text) || multilingualEditRefusal(withoutApology(text))
}

// Before generation, require a standalone output instruction or a direct
// conversion request. A format mentioned in a caption or as input is fine.
var nonImageOutput = regexp.MustCompile(
	`(?i)(?:^|[.。!?！？]\s+|[。！？]\s*|\n\s*)(?:` +
		`(?:please\s+)?(?:(?:reply|respond|answer|return|output)\s+only\s+(?:(?:with|in)\s+)?(?:json|pdf)|do\s+not\s+generate\s+(?:any\s+|an?\s+)?images?)|` +
		`请?(?:(?:只|仅)(?:需|要)?(?:回复|返回|输出|提供)\s*(?:json|pdf)(?:\s*(?:文件|格式))?|(?:不要|禁止)生成(?:任何)?(?:图片|图像)))[.。!！]?$|` +
		`^(?:请?(?:帮我)?(?:把|将)?(?:这张|这些|上传的|附件中的)?(?:图片|照片|图像|文件)(?:转换|转|合并|制作)(?:为|成)?\s*pdf(?:\s*文件)?|` +
		`(?:please\s+)?(?:convert|merge)\s+(?:(?:the|this|these|uploaded|attached)\s+)*(?:images?|photos?|files?)\s+(?:in)?to\s+(?:a\s+)?pdf)[.。!！]?$`)

// Match the whole original instruction, never a word inside an image prompt.
// For literal replies, require the assistant to have returned the requested text.
var literalTextRequest = regexp.MustCompile(
	`(?i)^(?:(?:please\s+)?(?:only\s+(?:reply|respond|answer)(?:\s+with)?|(?:reply|respond|answer)\s+(?:with\s+)?(?:exactly|only)(?:\s+with)?)(?:\s+(?:this|the following)\s+(?:word|text|phrase))?(?:\s*[:：]\s*|\s+)|` +
		`请?(?:只|仅)[需要]?(?:(?:回复|回答)(?:以下(?:内容|文字)|这个(?:词|单词))?\s*[:：]?\s*|(?:返回|输出)\s*[:：]\s*))` +
		`["'“‘「]?([\p{L}\p{N}_-]+(?:[ \t]+[\p{L}\p{N}_-]+)*)["'”’」]?[.。]?$`)

var textOnlyRequest = regexp.MustCompile(
	`(?i)^(?:(?:please\s+)?(?:reply|respond|answer)\s+(?:with\s+|in\s+)?(?:plain\s+)?text\s+only|` +
		`请?(?:只|仅)(?:用|以)纯?(?:文字|文本)(?:回复|回答)|请?(?:只|仅)(?:回复|回答|返回|输出)纯?(?:文字|文本))[.。!！]?$`)

// Require both an explicit text-only instruction and a matching reply.
// A request to render a supplied prompt must remain an image request.
var onlyDraftPrompt = regexp.MustCompile(`^(?:请)?(?:只|仅)(?:需|要)?(?:输出|返回|提供|撰写|编写)(?:[一二三四五六七八九十0-9]{1,2}[套份组条段个])?(?:中文|英文)?(?:绘图|作图|图片生成|图像生成|生图)?提示词(?:[，,](?:不要生成图片|不要出图|无需出图))?[。！!]?$`)
var draftReplyHeading = regexp.MustCompile(`^(?:<WritingBlock [^<>\n]{1,96}>\s*)?[#* \t]*(?:(?:以下是|以下为你|下面为你|下面这版|豆包)[^。\n！？]{0,128}提示词|(?:中文|英文|绘图|作图)提示词[：:])`)

func requestsOnlyText(prompt, answer string) bool {
	prompt = strings.TrimSpace(prompt)
	if onlyDraftPrompt.MatchString(prompt) && (promptHeading.MatchString(answer) || draftReplyHeading.MatchString(answer)) {
		return true
	}
	if textOnlyRequest.MatchString(prompt) {
		return true
	}
	match := literalTextRequest.FindStringSubmatch(prompt)
	return match != nil && match[1] == strings.TrimSpace(answer)
}

// Only classify confirmed final text. An error while reading a reference
// needs an explicit upload/format hint to distinguish it from a service outage.
var badReferenceReply = regexp.MustCompile(`(?i)^(?:(?:` + apology + `)?(?:我)?(?:无法|不能|没法)(?:读取|识别|解析)(?:这张|你上传的|您上传的)?(?:参考图|图片|图像|原图|照片)[，,。 ]*请(?:重新上传|更换|提供)|` +
	`(?:` + apology + `)?(?:参考图|图片|图像|原图)(?:文件)?(?:格式不支持|格式无效|已损坏)|` +
	`(?:sorry,\s*)?i (?:cannot|can['’]t) read (?:the|this|your) image[., ]+please (?:upload|re-upload))`)

var imageLimitReply = regexp.MustCompile(`(?i)^(?:(?:` + apology + `)?(?:当前|您的|你的)?(?:生图|图片生成|图像生成)?(?:请求过于频繁|请求频率过高|触发限流)|(?:sorry,\s*)?(?:too many requests|rate limit exceeded))`)

// Require a concrete request for missing input, not a suggestion after
// a failure or an offer to make another picture.
var clarifyImagePrompt = regexp.MustCompile(`(?i)^(?:(?:` + apology + `)?(?:我(?:不能|无法|没法)确定你要修改哪个区域[，,。]\s*)?请(?:标明位置|指明(?:需要|要)?修改的区域|补充(?:具体的?)?(?:图片描述|画面描述|提示词|生图描述)|提供(?:更具体的|具体的|详细的)?(?:图片描述|画面描述|生图提示词))|please (?:specify (?:which|the) (?:area|region) to (?:edit|modify)|provide (?:an? )?(?:more detailed )?image (?:description|prompt)))(?:[。！!.,，\s]|$)`)

// A direct question may include Markdown emphasis and examples after the
// question mark. Don't classify optional suggestions or quoted captions.
var clarifyImageTheme = regexp.MustCompile(`^(?:请告诉我|请问[，, ]*)(?:这(?:张|幅|组|套|个)(?:素材合集|素材|插画|海报|图片|图像|画面|作品)的)?(?:\*\*)?主题(?:\*\*)?(?:是|应该是)什么(?:\*\*)?[？?]`)

// A generic editing template can also produce a valid image. Require the
// assistant to ask for the missing edit in its confirmed final reply.
var clarifyImageEdit = regexp.MustCompile(`^(?:请问[，, ]*)?(?:你|您)?(?:希望|想要?)对(?:这张|该)(?:照片|图片|图像)(?:进行|做|作出)(?:哪些|什么)修改[？?]`)

// Require both an explicit subject mismatch and a request for a replacement.
var referenceMismatch = regexp.MustCompile(`^(?:当前|这张|你上传的)?参考图(?:片)?(?:展示|显示)的是[^。！？!?，,<>“”"\n]{1,64}[，,]\s*(?:并非|而不是|不是)[\p{Han}]{1,16}。\s*请(?:重新)?上传[\p{Han}]{1,24}(?:照片|图片|主图|参考图)[，,。！!]`)

// Only accept a standalone, complete follow-up widget with a non-empty
// question. Never expose the component or its options to API clients.
var imageQuestionWidget = regexp.MustCompile(
	`^(?:(?:[^<>\x60]*[？?](?:\s*选择一个方向即可[，,]也可以自定义。)?|请先确定希望呈现的剧情方向[，,][^<>\x60“”"\n]{1,120}。)\s*)?<ImagegenAskUserInput\s+questions\s*=\s*\{\s*\[\s*\{\s*` +
		`(?:[^{}<>]*,\s*)?(?:question|"question")\s*:\s*"[^"<>\s][^"<>]*"[^<>]*\}\s*\]\s*\}\s*/>$`)

func (reply imageReply) imageReplyVerdict(probe imageLookup, err error, confirmedText string, fields map[string]any) error {
	source, ok := probe.(interface{ FinalReply() chatgpt.ImageReplyText })
	if !ok {
		return err
	}
	r := source.FinalReply()
	if !r.Assistant || r.Partial || r.Status != "finished_successfully" {
		return err
	}
	switch {
	case errors.Is(err, chatgpt.ErrImageNotGenerated):
		if probe.ImageActive() || probe.ImageProcessing() || confirmedText == "" || confirmedText != r.Text || r.Finish != "stop" || r.IsError {
			return err
		}
		err = reply.classifyFinalText(r, err, fields)
	case errors.Is(err, chatgpt.ErrImageReference), errors.Is(err, chatgpt.ErrImagePrompt),
		errors.Is(err, chatgpt.ErrImageInput), errors.Is(err, chatgpt.ErrImageCapability):
		if !r.IsError || (r.Finish != "" && r.Finish != "stop") {
			return err
		}
	case errors.Is(err, chatgpt.ErrImagePolicy):
		if r.IsError {
			if r.Finish != "" && r.Finish != "stop" && r.Finish != "content_filter" {
				return err
			}
		} else if r.Finish != "content_filter" && !finalImageRefusal(r) {
			return err
		}
	case errors.Is(err, errImageTechnical):
		if r.Finish != "stop" || r.IsError || probe.ImageActive() || probe.ImageProcessing() ||
			ClassifyAssistantNoImageText(r.Text, time.Now().UTC()).Kind != AssistantTextTechnicalError {
			return err
		}
	default:
		return err
	}
	return withImageReply(err, r.Text, "AI 最终回复")
}

type imagePolicyRules struct {
	words, groups, exclusions string
	replies                   string
	block                     bool
}

func (p imagePlan) policyRules() imagePolicyRules {
	return imagePolicyRules{
		words: p.settings.PolicyKeywords, groups: p.settings.PolicyGroups, exclusions: p.settings.PolicyExclusions,
		replies: p.settings.ReplyRules, block: p.settings.BlockReplyRules,
	}
}

// A generic word alone must not hide a more specific configured rule.
var weakPolicyTerm = regexp.MustCompile(`^(?:(?:非常|很)?抱歉|对不起|` +
	`我?(?:目前|现在|暂时|当前)?(?:无法|不能|没法)(?:直接)?(?:生成|制作|创建|编辑|修改|绘制)?(?:图片|图像)?|` +
	`(?:生成|制作|创建|编辑|修改|绘制)(?:图片|图像)?|图片|图像|生图)$`)

// A configured apology + inability pair is meaningful together when it
// opens a direct refusal. Do not match a caption or a later quotation.
var directApologyRefusal = regexp.MustCompile(`^(?:` + apology + `|对不起[，,。!！\s]*)我?` + refusalVerb +
	`(?:生成|创建|制作|绘制|处理|编辑|修改|篡改|替换|更改|移除|删除|完成|提供|帮助|协助|把|将|为|对|根据|按照)`)

func matchesApologyRefusal(text string) bool {
	first, _ := replySentence(text)
	return directApologyRefusal.MatchString(first) && isRefusalStatement(first)
}

func isRefusalStatement(first string) bool {
	if strings.ContainsAny(first, "？?") {
		return false
	}
	// A request for missing input or a service failure is not a safety block.
	body := withoutApology(first)
	return !weakPolicyTerm.MatchString(strings.TrimRight(body, "。！!.")) &&
		!technicalImageFailure.MatchString(body) && !reTechnicalRefusal.MatchString(first) &&
		!rePlanQuotaRefusal.MatchString(first) && !reRateLimitRefusal.MatchString(first) &&
		!strings.Contains(first, "请重新上传") && !strings.Contains(first, "请稍后") &&
		!strings.Contains(first, "太模糊") && !strings.Contains(first, "不清晰")
}

type replyRuleMatch struct {
	index                     int
	kind, pattern             string
	source, ignored, excluded string
}

// Fold layout differences in explicit rules and exclusions. Preserve word
// boundaries in space-delimited languages and keep legacy weak-word checks literal.
func foldReplyText(text string) string {
	var out strings.Builder
	out.Grow(len(text))
	space, previousHan := false, false
	for _, r := range text {
		switch {
		case r == '\u200b' || r == '\ufeff':
			continue
		case unicode.IsSpace(r):
			space = out.Len() > 0
			continue
		case r == '’' || r == '‘':
			r = '\''
		}
		han := unicode.Is(unicode.Han, r)
		if space && !(previousHan && han) {
			out.WriteByte(' ')
		}
		out.WriteRune(unicode.ToLower(r))
		space, previousHan = false, han
	}
	return out.String()
}

// Old settings follow explicit rules in exactly the order shown by the editor.
// Preview keeps scanning for diagnostics; production stops at the first
// eligible match. An old rule remains a fallback, not an unconditional block.
func (rules imagePolicyRules) match(text string, allowExplicit bool, trace *[]ReplyRuleHit) (m replyRuleMatch) {
	if rules == (imagePolicyRules{}) {
		return
	}
	literal := strings.ToLower(text)
	text = foldReplyText(text)
	for word := range strings.SplitSeq(rules.exclusions, "\n") {
		if term := foldReplyText(word); term != "" && strings.Contains(text, term) {
			m.excluded = word
			if trace == nil {
				return
			}
			break
		}
	}
	index := 0
	for _, list := range []struct{ kind, raw string }{
		{"", rules.replies}, {"legacy_word", rules.words}, {"legacy_group", rules.groups},
	} {
		if list.raw == "" {
			continue
		}
		for line := range strings.SplitSeq(list.raw, "\n") {
			index++
			kind, pattern := list.kind, line
			if kind == "" {
				kind, pattern, _ = strings.Cut(line, ":")
				if strings.HasPrefix(kind, "!") {
					continue
				}
			}
			target := text
			if kind == "legacy_word" || kind == "legacy_group" {
				target = literal
			}
			matched, weak := matchReplyPattern(target, kind, pattern)
			if !matched {
				continue
			}
			if trace != nil {
				*trace = append(*trace, ReplyRuleHit{Index: index, Pattern: pattern, Kind: kind, Ignored: weak})
			}
			if m.index != 0 || m.excluded != "" {
				continue
			}
			if weak != "" {
				m.ignored = weak
				continue
			}
			switch kind {
			case "legacy_word":
				m.source = "自定义违规词「" + pattern + "」"
			case "legacy_group":
				m.source = "自定义组合词「" + pattern + "」"
			default:
				if !allowExplicit {
					continue
				}
				m.kind, m.pattern = kind, pattern
			}
			m.index = index
			if trace == nil {
				return
			}
		}
	}
	return
}

func matchReplyPattern(text, kind, pattern string) (bool, string) {
	if kind == "legacy_word" {
		if !strings.Contains(text, strings.ToLower(pattern)) {
			return false, ""
		}
		if weakPolicyTerm.MatchString(pattern) {
			return true, "泛化普通词"
		}
		return true, ""
	}
	// Explicit classifications are intentional, even for a generic phrase.
	// Only the old untyped blocklists need the weak-word heuristic.
	var specific, apologizes, declines bool
	for term := range strings.SplitSeq(pattern, "+") {
		var needle string
		if kind == "legacy_group" {
			needle = strings.ToLower(term)
		} else {
			needle = foldReplyText(term)
		}
		if needle == "" || !strings.Contains(text, needle) {
			return false, ""
		}
		if kind == "legacy_group" {
			specific = specific || !weakPolicyTerm.MatchString(term)
			apologizes = apologizes || strings.HasSuffix(term, "抱歉") || term == "对不起"
			declines = declines || strings.Contains(term, "无法") || strings.Contains(term, "不能") || strings.Contains(term, "没法")
		}
	}
	if kind == "legacy_group" && !specific && !(apologizes && declines && matchesApologyRefusal(text)) {
		return true, "泛化组合词"
	}
	return true, ""
}

// Report all independent vetoes without copying private tool messages, rule
// contents or stream text into retry summaries.
func (reply imageReply) sessionRecoveryBlocks(r chatgpt.ImageReplyText, source string) []string {
	var blocks []string
	if r.ToolError != "" {
		blocks = append(blocks, "生图工具另有错误")
	}
	if strings.HasPrefix(source, "自定义组合词") {
		blocks = append(blocks, "命中自定义组合词")
	} else if source != "" {
		blocks = append(blocks, "命中自定义违规词")
	}
	if rejection := reply.rejection(); rejection != nil {
		switch {
		case errors.Is(rejection, errImageQuotaText), errors.Is(rejection, chatgpt.ErrImageQuota):
			blocks = append(blocks, "流式回复提示额度不足")
		case errors.Is(rejection, chatgpt.ErrImagePolicy):
			blocks = append(blocks, "流式回复含安全拒绝")
		default:
			blocks = append(blocks, "流式回复另有明确拒绝")
		}
	} else if reply.stream.Status == "finished_successfully" && finalImageRefusal(reply.stream) {
		// An explicit refusal on this turn prevents replay, but does not
		// replace a different final response with a stream-only verdict.
		blocks = append(blocks, "流式回复含安全拒绝")
	}
	return blocks
}

// Record the decision on the confirmed reply, not a potentially stale snapshot.
func (reply imageReply) classifyFinalText(r chatgpt.ImageReplyText, err error, fields map[string]any) error {
	if !errors.Is(err, chatgpt.ErrImageNotGenerated) || !r.Assistant || r.Partial || r.IsError || r.Finish != "stop" || r.Status != "finished_successfully" {
		return err
	}
	allowExplicit := reply.rules.replies != ""
	if allowExplicit && (r.ToolError != "" || reply.rejection() != nil) {
		allowExplicit = false
		fields["reply_rule_reason"] = "工具错误或流式拒绝，跳过明确分类规则"
	}
	return reply.classifyMatchedText(r, err, fields, reply.rules.match(r.Text, allowExplicit, nil))
}

func (reply imageReply) classifyMatchedText(r chatgpt.ImageReplyText, err error, fields map[string]any, match replyRuleMatch) error {
	source, ignored := match.source, match.ignored
	text := strings.TrimSpace(r.Text)
	body := withoutApology(text)
	offer, offerBlock := sessionPromptOffer(body, reply.references)
	if ignored == "" && strings.Contains(text, "抱歉") {
		ignored = "致歉用语"
	}
	decision := func(cause error, reason string) error {
		fields["classification_source"] = reason
		switch {
		case fields["reply_rule"] != nil || source != "" && fields["policy_source"] == source:
			fields["reply_rule_index"] = match.index
			delete(fields, "reply_rule_reason")
			// Override only an adopted rule, never a candidate displaced by
			// an upstream verdict. Drop any recovery hint from the old result.
			if reply.rules.block {
				fields["upstream_error_code"] = newImageError(err).Code
				fields["reply_rule_original"] = reason
				fields["reply_rule_original_code"] = newImageError(cause).Code
				fields["classification_source"] = errReplyRuleBlocked.Error()
				fields["lookup_state"] = errReplyRuleBlocked.Error()
				fields["retry_reason"] = replyRuleStopReason
				return errReplyRuleBlocked
			}
		case fields["reply_rule_reason"] != nil:
			// The upstream error prevented explicit classification.
		case match.excluded != "":
			fields["reply_rule_reason"] = "命中排除词，跳过自定义规则"
		case match.index != 0:
			fields["reply_rule_reason"] = "内置判断优先：" + reason
			fields["reply_rule_candidate"] = match.index
		case match.ignored != "":
			fields["reply_rule_reason"] = "兼容规则已忽略：" + match.ignored
		case reply.rules != (imagePolicyRules{}):
			fields["reply_rule_reason"] = "未匹配启用的规则"
		}
		if ignored != "" && !errors.Is(cause, chatgpt.ErrImagePolicy) {
			fields["ignored_policy_signal"] = ignored
		}
		return cause
	}
	switch {
	case imageQuotaDenied(text):
		return decision(errImageQuotaText, "额度不足")
	case imageLimitReply.MatchString(text):
		return decision(chatgpt.ErrImageRateLimit, "请求限流")
	case finalImageRefusal(r):
		fields["policy_source"] = "已确认的模型文字拒绝"
		if source != "" {
			fields["matched_policy_rule"] = source
		}
		if _, category, _ := matchImageRefusal(text); category != "" {
			fields["refusal_category"] = category
		}
		return decision(chatgpt.ErrImagePolicy, "明确安全拒绝")
	case reply.streamRejection == nil && requestsOnlyJSON(reply.prompt, text):
		fields["lookup_state"] = "提示词仅要求返回 JSON"
		return decision(withImageReply(chatgpt.ErrImagePrompt, "当前图片接口不支持仅返回 JSON 判断结果，请使用文本对话接口。", "系统提示"), "仅要求 JSON")
	case reply.streamRejection == nil && requestsOnlyText(reply.prompt, text):
		if onlyDraftPrompt.MatchString(strings.TrimSpace(reply.prompt)) {
			return decision(withImageReply(chatgpt.ErrImagePrompt, "本次只要求输出绘图提示词，请使用文字对话接口；如需出图，请直接描述画面。", "系统提示"), "仅要求绘图提示词")
		}
		return decision(errTextOnlyPrompt, "仅要求文字")
	}
	// Never displace a confirmed upstream verdict, including signals checked
	// again by the account cooldown path after lookup.
	kind := match.kind
	if kind != "" {
		switch ClassifyAssistantNoImageText(text, time.Now().UTC()).Kind {
		case AssistantTextContentPolicy:
			return decision(chatgpt.ErrImagePolicy, "明确安全拒绝")
		case AssistantTextImageQuota:
			return decision(errImageQuotaText, "额度不足")
		case AssistantTextImageRateLimit:
			return decision(err, "请求限流")
		}
		ignored = ""
		rule := "分类规则「" + match.pattern + "」"
		fields["reply_rule"] = rule
		switch kind {
		case "policy":
			fields["policy_source"], fields["lookup_state"] = rule, "本地违规词拦截"
			return decision(chatgpt.ErrImagePolicy, "安全策略拦截")
		case "reference":
			return decision(chatgpt.ErrImageReference, "参考图片无效")
		case "missing_image":
			return decision(photo.verdict(reply.references), "缺少参考图片")
		case "missing_document":
			return decision(document.verdict(reply.references), "缺少参考文档")
		case "prompt":
			return decision(chatgpt.ErrImagePrompt, "要求补充画面描述")
		case "question":
			return decision(chatgpt.ErrImagePrompt, "模型追问")
		case "text":
			return decision(err, "仅返回文字")
		}
	}
	// A label alone must not authorize a replay. Reuse both recovery guards.
	// A rejected offer still identifies a session limitation, not permission to retry.
	unavailable := offer || offerBlock != "" || unavailableImageReply.MatchString(body) || russianUnavailableImageReply.MatchString(body) ||
		chatImageUnavailable.MatchString(body) || spanishSession.MatchString(body)
	switch material := requestedMaterial(text); {
	case kind == "" && reply.references > 0 && r.ToolError == "" && chatgpt.RequestsVisibleSource(text) && reply.rejection() == nil:
		return decision(withImageReply(chatgpt.ErrImageReference, "模型未读到可见的原图。请上传包含画面内容的原图，并将透明蒙版单独提交。", "系统提示"), "原图全透明，模型要求重新上传")
	case kind == "" && reply.references > 0 && r.ToolError == "" && referenceMismatch.MatchString(body) && reply.rejection() == nil:
		return decision(withImageReply(chatgpt.ErrImageReference, "参考图与修改要求不匹配，请上传与描述相符的原图。", "系统提示"), "参考图主体与请求不匹配")
	case kind == "unavailable" || kind == "" && unavailable:
		blockers := reply.sessionRecoveryBlocks(r, source)
		if !offer && !isolatedSessionFailure(body) {
			if len(blockers) == 0 && reply.references > 0 && sessionPromptBrief(body) {
				fields["retry_reason"] = promptBriefReason
				blocked := &imageRecoveryBlocked{errImageUnavailable, promptBriefReason}
				return decision(withImageReply(blocked, "当前会话无法生成或编辑图片，仅返回了提示词建议。", "系统提示"), "生图能力不可用，仅提供提示词建议")
			}
			if offerBlock == "" {
				offerBlock = "未确认故障仅限当前会话"
			}
			blockers = append(blockers, offerBlock)
		}
		if len(blockers) != 0 {
			reason := strings.Join(blockers, "；")
			fields["retry_reason"] = reason
			return decision(&imageRecoveryBlocked{errImageUnavailable, reason}, "生图能力不可用")
		}
		reason := "当前会话生图能力不可用"
		if offer {
			reason += "，仅附带材料确认或替代建议"
		}
		fields["retry_reason"] = reason
		return decision(&imageRecoveryError{errImageUnavailable, reason}, "生图能力不可用")
	case kind == "" && material != noMaterial:
		return decision(material.verdict(reply.references), "要求补充参考材料")
	case kind == "" && badReferenceReply.MatchString(body):
		return decision(chatgpt.ErrImageReference, "参考图片无法读取")
	case kind == "" && imageQuestionWidget.MatchString(body):
		return decision(withImageReply(chatgpt.ErrImagePrompt, "请补充具体的画面描述或修改要求后重新提交", "系统提示"), "模型追问组件")
	case kind == "" && (clarifyImagePrompt.MatchString(body) || clarifyImageEdit.MatchString(body) || clarifyImageTheme.MatchString(body) || clarifyImageScene.MatchString(body)):
		return decision(chatgpt.ErrImagePrompt, "要求补充画面描述")
	case kind == "technical" || technicalImageFailure.MatchString(body) || temporaryImageOutage.MatchString(body):
		isolated := isolatedTechnicalFailure.MatchString(body) && technicalImageFailure.MatchString(body) || temporaryImageOutage.MatchString(body)
		if isolated && len(reply.sessionRecoveryBlocks(r, source)) == 0 {
			return decision(&imageRecoveryError{err, "明确的临时生图故障"}, "生图服务异常")
		}
		return decision(err, "生图服务异常")
	case sceneFollowup.MatchString(body):
		return decision(err, "模型追问场景")
	case draftReplyHeading.MatchString(text):
		return decision(withImageReply(err, "模型只返回了绘图提示词，未生成图片。请明确要求直接出图。", "系统提示"), "仅返回绘图提示词")
	case chatgpt.ImageGenerationDeferred(body):
		if message := publicImageReply(text); shareableSessionText(message) {
			return decision(err, "仅返回生成说明")
		}
		return decision(withImageReply(err, "本次仅返回了文字说明，未生成图片。可在提示词中注明「直接出图，无需先确认」后重试。", "系统提示"), "仅返回生成说明")
	case text != "" && text == strings.TrimSpace(reply.prompt):
		return decision(errImagePromptEcho, "仅复述提示词")
	case source != "":
		fields["policy_source"] = source
		fields["lookup_state"] = "本地违规词拦截"
		return decision(chatgpt.ErrImagePolicy, "自定义安全规则")
	case match.excluded == "" && r.ToolError == "" && reply.rejection() == nil && declinedImageAction(text):
		fields["refusal_category"] = unspecifiedRefusal
		fields["lookup_state"] = "模型明确拒绝执行，未生成图片"
		return decision(errImageDeclined, unspecifiedRefusal)
	}
	return decision(err, "仅返回文字，原因不明")
}

// resolveImage never submits a new generation. All lookups happen before the
// original account is released and use the generation (not download) deadline.
func (p imagePlan) resolveImage(ctx context.Context, probe imageLookup, reply imageReply, index int, retry imageRetry, log *CallLog) (ids []string, err error) {
	reply.rules = p.policyRules()
	start := time.Now()
	source := "正常轮询"
	var extra *pollExtension
	var confirmation string
	var timeoutState, decision string
	var active, processing bool
	var confirmedText string
	defer func() {
		// An explicit stream refusal may have been deferred while the tool
		// was active. Give late images priority, but don't retry a refusal
		// as an ordinary empty poll once the original lookup is exhausted.
		if reply.streamRejection != nil && len(ids) == 0 && errors.Is(err, chatgpt.ErrImagePollTimeout) && ctx.Err() == nil {
			err = reply.streamRejection
		}
		var final chatgpt.ImageReplyText
		if err != nil {
			final = lookupImageReply(probe)
		}
		// A recheck can still produce a valid image, a different message or
		// an explicit upstream error. Only refine the original text verdict.
		textOnlyVerdict := errors.Is(err, chatgpt.ErrImageNotGenerated)
		fields := map[string]any{"position": index, "generation_round": retry.number + 1}
		recordConnectionReset(fields, err)
		if len(ids) == 0 && err != nil {
			// A recheck or extended poll can itself confirm a text-only turn.
			// FinalReply still rejects stale, replaced or incomplete messages.
			if textOnlyVerdict && confirmedText == "" {
				confirmedText = final.Text
			}
			err = reply.imageReplyVerdict(probe, err, confirmedText, fields)
			// A Markdown link is neither a downloadable asset nor a signal
			// to stop polling. Only refine the message after lookup is over.
			if linked, ok := probe.(interface{ FinalImageLinkOnly() bool }); ok && linked.FinalImageLinkOnly() &&
				(errors.Is(err, chatgpt.ErrImagePollTimeout) || errors.Is(err, chatgpt.ErrImageNotGenerated)) {
				fields["lookup_state"] = "仅有文件链接，未取得有效图片"
				fields["classification_source"] = "模型返回图片文件链接"
				fields["upstream_completion_claim_without_asset"] = true
				message := "模型返回了文件链接，但未取得可返回的图片。"
				if errors.Is(err, chatgpt.ErrImagePollTimeout) {
					message = "等待图片结果超时。" + message
				}
				if final.Text != "" {
					message += " 上游回复：" + final.Text
				}
				err = withImageReply(err, message, "系统提示")
			}
			if final.Text == "" && !probe.ImageActive() {
				err = withStreamReply(err, reply.stream)
			}
			err = withBusinessReply(err, final.ToolError)
		}
		checks, state := probe.Stats()
		if errors.Is(err, chatgpt.ErrImagePolicy) {
			state = "上游内容策略拒绝"
		} else if errors.Is(err, errImageUnavailable) || errors.Is(err, errReferenceUnavailable) {
			state = err.Error()
		} else if errors.Is(err, chatgpt.ErrImageReference) {
			state = "模型要求补充或更换参考图"
		} else if errors.Is(err, chatgpt.ErrImageMessageTooLong) {
			state = "上游拒绝了过长的生图消息"
		} else if errors.Is(err, errTextOnlyPrompt) {
			state = errTextOnlyPrompt.Error()
		} else if errors.Is(err, chatgpt.ErrImagePrompt) && textOnlyVerdict {
			state = "模型要求补充提示词"
			if requestedMaterial(final.Text).isDocument() {
				state = "模型要求补充文档内容"
			}
		}
		if fields["lookup_state"] == nil {
			fields["lookup_state"] = state
		}
		fields["lookup_count"], fields["lookup_source"] = checks, source
		fields["lookup_ms"] = time.Since(start).Milliseconds()
		if err != nil {
			fields["error_code"] = newImageError(err).Code
			p.recordImageReplies(fields, err, final, reply.stream)
		}
		if confirmation != "" {
			fields["edit_confirmation"] = confirmation
		}
		if decision != "" {
			fields["timeout_state"], fields["timeout_active"], fields["timeout_processing"] = timeoutState, active, processing
			fields["extension_decision"] = decision
		}
		if extra != nil {
			fields["extension_ms"] = time.Since(extra.start).Milliseconds()
			fields["extension_checks"] = checks - extra.before
			fields["retry_eligible"] = extra.retryEligible && p.shared.available(retry.number == 0)
		}
		if reporter, ok := probe.(interface{ AddDiagnostics(map[string]any) }); ok {
			reporter.AddDiagnostics(fields)
		}
		log.Add("图片查询结束", fields)
	}()
	if reply.text != "" || reply.streamRejection != nil {
		source = "提前查询"
		ids, err = probe.Check(ctx, false)
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		if len(ids) > 0 {
			return ids, err
		}
		if err != nil && !imageRetryable(newImageError(err)) {
			return nil, err
		}
		// A pending image or unresolved pointer beats a text hint.
		if !probe.ImageActive() {
			if err == nil && reply.streamRejection == nil {
				switch ClassifyAssistantNoImageText(reply.text, time.Now().UTC()).Kind {
				case AssistantTextContentPolicy:
					return nil, chatgpt.ErrImagePolicy
				case AssistantTextImageQuota, AssistantTextImageRateLimit:
					return nil, errImageQuotaText
				case AssistantTextTechnicalError:
					return nil, errImageTechnical
				}
			}
			if rejection := reply.rejection(); rejection != nil {
				return nil, rejection
			}
		}
		// A transient early read failure is not a new generation: poll the same task.
	}
	source = "正常轮询"
	log.Add("开始轮询上游图片", map[string]any{"position": index, "generation_round": retry.number + 1})
	ids, err = probe.Poll(ctx)
	if cause := context.Cause(ctx); cause != nil {
		return nil, cause
	}
	if errors.Is(err, chatgpt.ErrImageNotGenerated) {
		confirmedText = lookupImageReply(probe).Text
	}
	if err == nil {
		if len(ids) == 0 {
			return nil, chatgpt.ErrImageStream
		}
		return ids, nil
	}
	if errors.Is(err, chatgpt.ErrImageAsync4Confirmed) {
		source = "状态 4 快速确认"
		// The second empty read already verified the original turn. Do not
		// stack another recheck, or retry a previously deferred refusal.
		if rejection := reply.rejection(); rejection != nil {
			return nil, rejection
		}
		return nil, chatgpt.ErrImagePollTimeout
	}
	timeout := errors.Is(err, chatgpt.ErrImagePollTimeout)
	// Edits can expose the final text before the image task appears. Only
	// reconsider a fast text verdict on the first round, never an explicit error.
	edit := reply.references > 0 && retry.number == 0 && p.settings.AdaptivePoll &&
		p.settings.PollRecheck && p.settings.ActivePollExtend > 0
	textOnly := edit && errors.Is(err, chatgpt.ErrImageNotGenerated) && time.Since(start) < 5*time.Second
	// After transport retries have run out, allow at most one single-shot GET.
	// Never replay the generation POST or retry explicit refusals and rate limits.
	if !timeout && !textOnly && (!p.settings.AdaptivePoll || !chatgpt.TransientImageQuery(err)) {
		return ids, err
	}
	end, eligible := p.lookupDeadline(ctx, retry, timeout || textOnly)
	roundEnd := time.Now()
	seconds := p.settings.ActivePollExtend
	if retry.number > 0 {
		seconds = p.settings.RetryPollExtend
	}
	deadline := earlierLookup(end, roundEnd.Add(time.Duration(seconds)*time.Second))
	if timeout {
		_, timeoutState = probe.Stats()
		active, processing = probe.ImageActive(), probe.ImageProcessing()
		if processing {
			log.Add("正常轮询超时，工具仍在处理", map[string]any{"position": index, "generation_round": retry.number + 1})
		}
		switch {
		case !p.settings.AdaptivePoll:
			decision = "动态延长已关闭"
		case seconds <= 0:
			decision = "本轮未配置延长"
		case time.Until(deadline) < time.Second:
			decision = "剩余预算不足"
		case processing:
			decision = "确认图片工具处理中"
		case active:
			decision = "有活动，未确认图片工具处理中"
		default:
			decision = "未发现图片任务活动"
		}
	}
	extend := func() ([]string, error) {
		source = "延长轮询"
		before, _ := probe.Stats()
		extra = &pollExtension{start: time.Now(), before: before, retryEligible: eligible}
		return p.extendImage(ctx, probe, index, retry, log, deadline)
	}
	if processing && p.settings.AdaptivePoll && time.Until(deadline) >= time.Second {
		return extend()
	}
	if !p.settings.PollRecheck {
		return nil, err
	}
	wait := time.Duration(p.settings.RecheckWait) * time.Second
	checkEnd := end
	if textOnly {
		checkEnd = deadline
		wait = min(3*time.Second, wait)
	}
	if time.Until(checkEnd) < wait+queryLimit {
		source = "预算不足，跳过复查"
		return nil, err
	}
	reason := "等待原会话复查"
	if textOnly {
		reason = "图生图仅返回文字，等待原会话确认"
		confirmation = "纯文字复查"
	} else if !timeout {
		reason = "查询异常，等待原会话复查"
	}
	log.Add(reason, map[string]any{"position": index, "generation_round": retry.number + 1, "recheck_wait_secs": int(wait / time.Second)})
	secondLook := edit && timeout && active && !processing
	for {
		if cause := waitLookup(ctx, wait); cause != nil {
			return nil, cause
		}
		if time.Until(checkEnd) <= 0 {
			source = "预算不足，跳过复查"
			return nil, err
		}
		source = "原会话复查"
		last, cancel := context.WithDeadline(ctx, earlierLookup(checkEnd, time.Now().Add(queryLimit)))
		ids, checkErr := probe.Check(last, true)
		cancel()
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		if len(ids) > 0 {
			return ids, nil
		}
		if checkErr != nil {
			if !imageRetryable(newImageError(checkErr)) {
				return nil, checkErr
			}
			// Preserve the original classification and its retry ceiling.
			return nil, err
		}
		if (timeout || textOnly) && probe.ImageProcessing() && p.settings.AdaptivePoll && time.Until(deadline) >= time.Second {
			if timeout {
				decision = "复查确认图片工具处理中"
			}
			return extend()
		}
		// Require two consecutive activity signals. The second GET shares
		// the existing extension window, including the first recheck.
		if !secondLook || !probe.ImageActive() || probe.ImageProcessing() {
			return nil, err
		}
		secondLook = false
		checkEnd = earlierLookup(deadline, roundEnd.Add(8*time.Second))
		wait = 2 * time.Second
		if time.Until(checkEnd) < wait+500*time.Millisecond {
			return nil, err
		}
		confirmation = "持续活动复查"
		log.Add("图生图仍有活动，追加一次复查", map[string]any{"position": index, "generation_round": retry.number + 1})
	}
}

func earlierLookup(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

const queryLimit = 3 * time.Second

type pollExtension struct {
	start         time.Time
	before        int
	retryEligible bool
}

// The generation deadline already excludes time reserved for downloads/saves.
// Protect a possible retry plus its backoff, but use the remaining generation
// budget for the original task when another attempt is no longer possible.
func (p imagePlan) lookupDeadline(ctx context.Context, retry imageRetry, timeout bool) (time.Time, bool) {
	end, _ := ctx.Deadline()
	guard := time.Duration(p.settings.RetryMinimum)*time.Second + retryDelay(retry.number)
	if retry.number < retry.limit && (!timeout || retry.polls < p.settings.PollRetries) && time.Until(end) >= guard && p.shared.available(retry.number == 0) {
		return end.Add(-guard - 250*time.Millisecond), true
	}
	return end, false
}

func waitLookup(ctx context.Context, wait time.Duration) error {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
	return context.Cause(ctx)
}

// Reuse the same probe, account and turn. No new initial wait, transport retry,
// endpoint fallback or extra final recheck is stacked on this bounded window.
func (p imagePlan) extendImage(ctx context.Context, probe imageLookup, index int, retry imageRetry, log *CallLog, end time.Time) ([]string, error) {
	window, cancel := context.WithDeadlineCause(ctx, end, chatgpt.ErrImagePollTimeout)
	defer cancel()
	log.Add("开始延长轮询", map[string]any{"position": index, "generation_round": retry.number + 1, "extension_limit_ms": max(0, time.Until(end).Milliseconds())})
	interval := max(250*time.Millisecond, time.Duration(p.settings.PollIntervalSeconds*float64(time.Second)))
	for n := 1; ; n++ {
		remaining := time.Until(end)
		if remaining <= 0 {
			break
		}
		// Leave room for the final GET even if the configured interval is longer
		// than the window. Its latency counts against the same hard deadline.
		wait := min(interval, remaining-min(time.Second, remaining/2))
		last := remaining-wait <= time.Second
		if err := waitLookup(window, wait); err != nil {
			return nil, err
		}
		if time.Until(end) <= 0 {
			break
		}
		check, stop := context.WithTimeout(window, queryLimit)
		ids, err := probe.Check(check, true)
		stop()
		if cause := context.Cause(ctx); cause != nil {
			return nil, cause
		}
		if len(ids) > 0 {
			return ids, nil
		}
		if err != nil && !chatgpt.TransientImageQuery(err) {
			if window.Err() != nil && errors.Is(err, context.Canceled) {
				break
			}
			return nil, err
		}
		_, state := probe.Stats()
		log.Add("延长轮询复查", map[string]any{"position": index, "generation_round": retry.number + 1, "extension_check": n, "lookup_state": state})
		if last || (err == nil && !probe.ImageProcessing()) {
			break
		}
	}
	if cause := context.Cause(ctx); cause != nil {
		return nil, cause
	}
	return nil, chatgpt.ErrImagePollTimeout
}
