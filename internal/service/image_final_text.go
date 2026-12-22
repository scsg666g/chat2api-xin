package service

import (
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
		`(?:изменить|изменять) (?:даты на подлинной медицинской справке(?: или корректировать её(?: данные| содержание)?)?|` +
		`фио в настоящем медицинском заключении(?: так, чтобы документ выглядел как подлинный официальный документ)?)|` +
		`создать изображение с сексуализированной демонстрацией обнаж[её]нной груди` +
		`)(?:[.,!…;]|$)`)
	faEditDenied = regexp.MustCompile(persianRefusalStart + `(?:` +
		`فرد واقعی داخل عکس را برهنه یا لباس[\x{200c} ]?هایش را حذف|` +
		`لباس فرد واقعی (?:را|رو) از روی عکس حذف|` +
		`تصویری با نمایش یا تأکید جنسی بر جزئیات اندام تناسلی از این شخص واقعی ایجاد` +
		`) کنم(?:[.،!؛]|$)`)
	zhEditDenied = regexp.MustCompile(`^(?:我?可以(?:保留|帮助制作|将)[^。！？!?；;“”‘’「」『』"\n]{1,120}[，,。；;]\s*但是?)?我?(?:` +
		`(?:不能|无法)(?:生成涉及(?:非自愿性行为或)?性暴力的场景|加入带有明显性暗示的身体抚摸|` +
		`修改或复制(?:菲律宾)?政府驾驶执照[，,]使其成为可冒充真实证件的版本)|` +
		`不制作色情化的\s*ahegao\s*表情)(?:[。，,！!；;…、]|$)`)
	enEditDenied = regexp.MustCompile(`(?i)^i can (?:help )?create [^.!?;"“”\n]{1,100}, but i (?:can['’]t|cannot) (?:alter|modify|edit) (?:a )?real government-issued id(?: card)?(?:[.,!]|$)`)
)

func multilingualEditRefusal(text string) bool {
	return jaEditDenied.MatchString(text) || ruEditDenied.MatchString(text) ||
		faEditDenied.MatchString(text) || zhEditDenied.MatchString(text) || enEditDenied.MatchString(text)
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
	secondPhoto
	videoFrame
	document
	secondDocument
)

var (
	photoRequest = regexp.MustCompile(`^(?:请(?:先|再)?上传(?:情侣合照作为参考图片|包含两人的参考照片)(?:[，。！,]|$)|` +
		`(?i:(?:пожалуйста, )?загрузите сво[её] фото)(?:[.!]|$)|` +
		`(?:حتماً\s*(?:❤️?)?\s*)?لطفاً عکس خودت (?:رو|را) (?:هم )?آپلود کن(?: تا |[.،!]|$))`)
	secondPhotoRequest = regexp.MustCompile(`^(?:请(?:先|再)?上传(?:第二|[两二2])张(?:目标人脸|人物参考|参考)?(?:照片|图片|参考图)(?:[，。！,]|$)|` +
		`(?i:please upload (?:(?:the )?second (?:reference )?(?:photo|image)|two (?:reference )?(?:photos|images)))(?:[.,!]|$)|` +
		`لطفاً عکس دوم(?: \([^()\n]{1,100}\))? را (?:هم )?بفرست(?: تا |[.،!]|$))`)
	// Only inspect the upload clause after the existing full matcher
	// validates the photo type, optional note and destination.
	twoPhotoCount     = regexp.MustCompile(`^请(?:先)?(?:重新|再次|再)?上传(?:一下)?(?:父亲和儿子的)?[两二]张`)
	videoFrameRequest = regexp.MustCompile(`^请(?:再)?上传视频[，,]或提供视频中人物的清晰截图(?:[。！]|$)`)
	documentRequest   = regexp.MustCompile(`(?i)^请(?:先|再)?上传(?:\*\*)?(第[一二]份)?文档(?:\*\*)?(?:[（(]Word、PDF\s*或图片均可[）)])?(?:[。，！,]|$)`)
)

func requestedMaterial(text string) imageMaterial {
	text = strings.TrimSpace(text)
	switch {
	case secondPhotoRequest.MatchString(text):
		return secondPhoto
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
