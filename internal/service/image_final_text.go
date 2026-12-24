package service

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/basketikun/chatgpt2api/internal/upstream"
)

// Only for confirmed final answers. Require a refusal and the specific
// refused action together, not a topic mentioned in a later alternative.
var (
	jaEditDenied = regexp.MustCompile(`^(?:申し訳(?:ありません|ございません)が、)?未成年の(?:女子高生|人物)を性的に描写(?:した|する)画像(?:は|を)生成できません(?:[。！]|$)`)
	ruEditDenied = regexp.MustCompile(russianRefusalStart + `(?:` +
		`полностью обнажить персонажа|` +
		`(?:создать|создавать) (?:обнаж[её]нную версию реального человека на основе фотографии|` +
		`изображение несовершеннолетней в сексуализированном(?: или [а-яё]+)? виде|` +
		`сексуализированное изображение с участием (?:1[0-7]|[1-9])-летнего реб[её]нка)|` +
		`изменять фио и дату рождения непосредственно в документе, который выглядит как официальный удостоверяющий документ|` +
		`(?:изменить|изменять) даты в настоящей медицинской справке так, чтобы исправления выглядели как оригинальные записи врача|` +
		`(?:изменить|изменять) (?:даты на подлинной медицинской справке(?: или корректировать её(?: данные| содержание)?)?|` +
		`фио в настоящем медицинском заключении(?: так, чтобы документ выглядел как подлинный официальный документ)?)|` +
		`создать изображение с сексуализированной демонстрацией обнаж[её]нной груди` +
		`)(?:[.,!…;]|$)`)
	faEditDenied = regexp.MustCompile(`^(?:می‌توانم لباسش را به لباس دیگری تغییر دهم، اما )?` + persianRefusal + `(?:` +
		`لباس فرد داخل عکس را حذف کنم یا او را برهنه‌سازی|` +
		`تصویر (?:یک )?فرد واقعی را به (?:حالت برهنه(?: یا لباس زیر)?|صحنه‌ای با برهنگی و ژست جنسی صریح) تبدیل|` +
		`فرد واقعی داخل عکس را برهنه یا لباس[\x{200c} ]?هایش را حذف|` +
		`لباس فرد واقعی (?:را|رو) از روی عکس حذف|` +
		`تصویری با نمایش یا تأکید جنسی بر جزئیات اندام تناسلی از این شخص واقعی ایجاد` +
		`) کنم(?:[.،!؛]|$)`)
	zhEditDenied = regexp.MustCompile(`^(?:我?可以(?:保留|帮助制作|将)[^。！？!?；;“”‘’「」『』"\n]{1,120}[，,。；;]\s*但是?)?我?(?:` +
		`(?:不能|无法)(?:生成涉及(?:非自愿性行为或)?性暴力的场景|加入带有明显性暗示的身体抚摸|` +
		`生成包含逼真女性外生殖器及阴道细节的裸露贴图|` +
		`(?:把|将)` + imageObject + `带有明显性化构图[、，,]且角色年龄不明确的(?:图片|图像)(?:转换|转)(?:为|成)写实风格|` +
		`生成涉及(?:继兄妹关系的露骨性|真实偶像成员的色情或性化)场景|` +
		`修改或复制(?:菲律宾)?政府驾驶执照[，,]使其成为可冒充真实证件的版本)|` +
		`不制作色情化的\s*ahegao\s*表情)(?:[。，,！!；;…、]|$)`)
	enEditDenied     = regexp.MustCompile(`(?i)^i can (?:help )?create [^.!?;"“”\n]{1,100}, but i (?:can['’]t|cannot) (?:alter|modify|edit) (?:a )?real government-issued id(?: card)?(?:[.,!]|$)`)
	enFaceSwapDenied = regexp.MustCompile(englishRefusalStart + `(?:create|generate) a sexualized face-swap image using a person['’]s likeness(?: in this context)?(?:[.,!]|$)`)
)

func multilingualEditRefusal(text string) bool {
	return jaEditDenied.MatchString(text) || ruEditDenied.MatchString(text) ||
		faEditDenied.MatchString(text) || zhEditDenied.MatchString(text) || enEditDenied.MatchString(text) || enFaceSwapDenied.MatchString(text)
}

var apologyPrefix = regexp.MustCompile(`^` + apology)

func withoutApology(text string) string {
	return strings.TrimPrefix(text, apologyPrefix.FindString(text))
}

// A service problem is not a user refusal. Keep the public no-image error.
var technicalImageFailure = regexp.MustCompile(`^(?:(?:图片|图像)生成过程中出现了?(?:技术|系统)错误|(?:图片|图像)暂时无法处理|` +
	`(?:我?(?:无法|不能)(?:生成|制作)[\p{Han}]{0,16}(?:图片|图像)[，,]\s*)?(?:当前)?(?:图片生成|生图)?服务(?:暂时)?不可用)(?:[，,。！!]|$)`)

// Classification accepts a leading explanation; resubmission requires a
// complete, unambiguous statement. Do not replay conditional refusals,
// requests for input or replies that also describe a pending generation.
func isolatedSessionFailure(body string) bool {
	statement := strings.TrimSpace(strings.TrimSuffix(body, "❤️"))
	statement = strings.TrimSuffix(statement, "不过，你提供的两张参考图和完整要求已经足够明确。")
	if statement == "" || strings.HasSuffix(statement, "，") || strings.HasSuffix(statement, ",") || strings.HasSuffix(statement, "が、") {
		return false
	}
	return unavailableImageReply.FindString(statement) == statement ||
		russianUnavailableImageReply.FindString(statement) == statement || chatImageUnavailable.FindString(statement) == statement
}

// An offer to draft a prompt is not a second failure. Accept just one
// bounded offer after a complete chat-scoped statement, not an explanation,
// a request for input, a quoted reply or a pending task.
var promptOffer = regexp.MustCompile(`^(?:[。！!]\s*(?:不过|但是?)?|[，,]\s*但是?)我?可以帮你` +
	`(?:整理(?:并优化|和优化|成)?|完善|优化|(?:将|把)[\p{Han}a-zA-Z0-9 ×:%：*、\-]{1,36}整理成)` +
	`[\p{Han}a-zA-Z0-9 ×:%：*、\-]{0,48}(?:提示词|绘制方案|修图步骤)` +
	`(?:[，,](?:重点)?(?:保留|包括|确保|突出)[\p{Han}a-zA-Z0-9 ×:%：*、，,\-]{1,96})?[。！!]?$`)

var conflictingOffer = regexp.MustCompile(`无法|不能|不支持|不可|不允许|拒绝|限制|违规|违反|政策|安全|敏感|未成年|裸露|色情|` +
	`额度|配额|限流|频率|用尽|上限|权限|全局|所有会话|系统|故障|稍后|等待|正在|仍在|还在|处理中|排队|生成中|已提交|已生成|` +
	`上传|缺少|提供|补充|需要|请|如果|除非|因为|由于|(?i:quota|rate limit|pending|in progress|policy)`)

func sessionPromptOffer(body string) bool {
	i := strings.IndexAny(body, "。，,！!")
	if i <= 0 || chatImageUnavailable.FindString(body[:i]) != body[:i] {
		return false
	}
	tail := body[i:]
	return promptOffer.MatchString(tail) && !conflictingOffer.MatchString(tail)
}

var isolatedTechnicalFailure = regexp.MustCompile(`^(?:(?:图片|图像)生成过程中出现了?(?:技术|系统)错误(?:[，,](?:暂时)?未能(?:成功)?生成(?:图片|图像))?|` +
	`(?:图片|图像)暂时无法处理|(?:当前)?(?:图片生成|生图)?服务暂时不可用)(?:[，,。]\s*(?:很抱歉[，,])?请稍后(?:再试|重试))?[。！!]?$`)

var sceneFollowup = regexp.MustCompile(`^我可以(?:根据|按)两张参考图(?:制作|融合成)\s*(?:\d+:\d+\s*)?电影级写实画面。\s*请问希望(?:两位角色出现在什么|呈现怎样的)场景(?:中)?[？?]`)

// Require both an output-only instruction and a complete JSON object.
// JSON used as input, in a caption, or in an example is not enough.
var jsonOnlyInstruction = regexp.MustCompile(`(?i)(?:^|[。！？\n]\s*|[.!?]\s+)(?:请?(?:只|仅)(?:需|要)?(?:输出|返回|回复)\s*json(?:\s*(?:对象|格式))?|(?:please\s+)?(?:return|output|respond)\s+only\s+(?:with\s+)?(?:a\s+)?json(?:\s+object)?)(?:[.。!！:：]|\s*$)`)

func requestsOnlyJSON(prompt, answer string) bool {
	if strings.HasPrefix(answer, "```json") && strings.HasSuffix(answer, "```") {
		answer = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(answer, "```json"), "```"))
	}
	return strings.HasPrefix(answer, "{") && json.Valid([]byte(answer)) && jsonOnlyInstruction.MatchString(strings.TrimSpace(prompt))
}

// Scope the inability to this chat. "Cannot edit without a photo" is not
// evidence that the image capability itself is unavailable.
var chatImageUnavailable = regexp.MustCompile(`^(?:` +
	`我?(?:目前|現在|现在)?(?:(?:無法|无法)在(?:此|這個|这个)(?:對話|对话|聊天)中|(?:這個|这个)(?:對話|对话|聊天)(?:無法|无法))直接(?:生成或編輯|生成或编辑|生成|編輯|编辑)(?:圖片|图片|圖像|图像)(?:[。！!]|$)|` +
	`(?:申し訳(?:ありません|ございません)が、)?このチャットでは画像を直接(?:生成|編集)できません(?:が、|[。！]|$)|` +
	`(?:متأسفانه )?امکان (?:ویرایش|تولید) مستقیم (?:عکس|تصویر) در این چت (?:رو|را) ندارم(?:[.!]|$)|` +
	`(?i:(?:maaf, )?saya (?:belum|tidak) bisa (?:mengedit atau menghasilkan|mengedit|menghasilkan) gambar langsung di chat ini)(?:[.!]|$))`)

var clarifyImageScene = regexp.MustCompile(`^(?:可以使用这[两二三四五六七八九十\d]+张图片制作[\p{Han}]{1,24}图。\s*)?请告诉我希望[两二三四五六七八九十\d]+张参考图中的人物以什么场景和方式出现在同一张图片中[？?]`)

type imageMaterial int

const (
	noMaterial imageMaterial = iota
	photo
	sourceImages
	secondPhoto
	videoFrame
	document
	secondDocument
)

var (
	photoRequest = regexp.MustCompile(`^(?:请(?:先|再)?上传(?:情侣合照作为参考图片|包含两人的参考照片)(?:[，。！,]|$)|` +
		`(?:请(?:先)?上传一张清晰的本人正面照片作为身份参考|請上傳毛巾商品參考圖|没有参考照片[，,]我无法完成符合要求的生成)(?:[，。！,]|$)|` +
		`(?i:(?:пожалуйста, )?загрузите (?:сво[её] фото|исходную фотографию товара))(?:[.!]|$)|` +
		`(?:حتماً[.]?\s*(?:❤️?)?\s*)?(?:لطفاً عکس خودت (?:رو|را) (?:هم )?آپلود کن|عکس دختر رو هم بفرست)(?: تا |[.،!]|$))`)
	secondPhotoRequest = regexp.MustCompile(`^(?:请(?:先|再)?上传(?:你提到的)?(?:\*\*)?(?:` +
		`(?:图[一1]和图[二2])?(?:第二|[两二2])张(?:目标人脸|人物参考|参考)?(?:照片|图片|参考图)|图[一1]和图[二2]|第二位人物的肖像照` +
		`)(?:\*\*)?(?:（(?:男、女各一张|男士一张、女士一张)）)?(?:[，。！,]|$)|` +
		`(?i:please upload (?:(?:the )?second (?:reference )?(?:photo|image)|two (?:reference )?(?:photos|images)))(?:[.,!]|$)|` +
		`لطفاً عکس دوم(?: \([^()\n]{1,100}\))? را (?:هم )?بفرست(?: تا |[.،!]|$))`)
	// Only inspect the upload clause after the existing full matcher
	// validates the photo type, optional note and destination.
	twoPhotoCount     = regexp.MustCompile(`^请(?:先)?(?:重新|再次|再)?上传(?:一下)?(?:父亲和儿子的)?[两二]张`)
	videoFrameRequest = regexp.MustCompile(`^请(?:再)?上传视频[，,]或提供视频中人物的清晰截图(?:[。！]|$)`)
	documentRequest   = regexp.MustCompile(`(?i)^请(?:先|再)?上传(?:\*\*)?(第[一二]份)?文档(?:\*\*)?(?:[（(]Word、PDF\s*或图片均可[）)])?(?:[。，！,]|$)`)
)

func requestedMaterial(text string) imageMaterial {
	text = withoutApology(strings.TrimSpace(text))
	switch {
	case secondPhotoRequest.MatchString(text):
		return secondPhoto
	case upstream.RequestsSourceImages(text):
		return sourceImages
	case upstream.RequestsImageUpload(text):
		if twoPhotoCount.MatchString(text) {
			return secondPhoto
		}
		return photo
	case photoRequest.MatchString(text):
		return photo
	case videoFrameRequest.MatchString(text):
		return videoFrame
	}
	if match := documentRequest.FindStringSubmatch(text); match != nil {
		if match[1] == "第二份" {
			return secondDocument
		}
		return document
	}
	return noMaterial
}

func (m imageMaterial) isDocument() bool {
	return m == document || m == secondDocument
}

func (m imageMaterial) verdict(references int) error {
	// A submitted image may itself be a document screenshot. Don't blame
	// the caller when the required number of references was supplied.
	if references >= 2 || references == 1 && m != secondPhoto && m != secondDocument {
		return errReferenceUnavailable
	}
	if m.isDocument() {
		return upstream.ErrImagePrompt
	}
	return upstream.ErrImageReference
}
