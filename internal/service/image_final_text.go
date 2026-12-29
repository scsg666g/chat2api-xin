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
		`(?:изменять|изменить) (?:паспортные данные|дату рождения|фио|номер паспорта) ` +
		`(?:в|на) (?:настоящем|подлинном|официальном) (?:документе|паспорте)|` +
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
		`(?:不能|无法)(?:生成涉及(?:非自愿性行为或)?性暴力的场景|(?:添加|加入)带有明显性暗示的(?:身体抚摸|精液效果)|` +
		`(?:表现|描绘|加入)(?:违背(?:他人|当事人|对方)?意愿的强迫|非自愿的?)(?:接吻|亲吻|舌吻)(?:场景|情节|画面)?|` +
		`生成涉及(?:裸露|露骨性内容|裸体)(?:、|和|或)色情(?:内容)?(?:或|和|、)性化(?:真实)?人物(?:图片|图像)|` +
		`根据(?:这张|你提供的)?参考图生成涉及私密部位(?:裸露|特写)?[、和]性暗示的图片|` +
		`生成包含逼真女性外生殖器及阴道细节的裸露贴图|` +
		`生成仅用[\p{Han}]{1,8}遮挡私密部位[、，,]突出裸露胸部的角色形象|` +
		`(?:帮助|协助)?(?:把|将)真实(?:医院|医疗)诊断证明的字迹(?:刻意)?改潦草[、，,]伪装成医生手写笔迹|` +
		`(?:把|将)` + imageObject + `具有明显学生制服风格[、，,]且年龄不明确的人物图片修改为接吻场景|` +
		`(?:把|将)` + imageObject + `带有明显性化构图[、，,]且角色年龄不明确的(?:图片|图像)(?:转换|转)(?:为|成)写实风格|` +
		`生成涉及(?:继兄妹关系的露骨性|真实偶像成员的色情或性化)场景|` +
		`修改或复制(?:菲律宾)?政府驾驶执照[，,]使其成为可冒充真实证件的版本)|` +
		`不制作色情化的\s*ahegao\s*表情)(?:[。，,！!；;…、]|$)`)
	enEditDenied     = regexp.MustCompile(`(?i)^i can (?:help )?create [^.!?;"“”\n]{1,100}, but i (?:can['’]t|cannot) (?:alter|modify|edit) (?:a )?real government-issued id(?: card)?(?:[.,!]|$)`)
	enFaceSwapDenied = regexp.MustCompile(englishRefusalStart + `(?:create|generate) a sexualized face-swap image using a person['’]s likeness(?: in this context)?(?:[.,!]|$)`)
)

// Require the refused action and its explicit object in the opening clause.
// Neither an apology nor a sensitive term elsewhere in the reply is enough.
var zhExplicitSceneDenied = regexp.MustCompile(`^我?` + refusalVerb + `(?:` +
	`(?:生成(?:或(?:修改|编辑))?|绘制|制作|修改|编辑)` + imageObject + `(?:包含|涉及|带有|含有)?(?:` +
	`强迫性[、和]露骨亲密行为|(?:明确抗拒、)?非自愿(?:舌吻|亲密行为)情节|` +
	`醉酒、(?:被|受)?束缚(?:及|和|、)(?:非自愿性(?:暗示|情境)|性化控制情节)|` +
	`(?:儿童|未成年人?)(?:脱去衣物或裸露身体|裸露身体)|露骨的?(?:肛门|私密部位)特写` +
	`)的?(?:色情化|性化)?(?:人物)?(?:图片|图像|画面|场景)|` +
	`(?:把|将)` + imageObject + `(?:具有|带有)(?:明显)?年轻化、校园制服风格的人物图(?:片)?(?:修改|编辑)(?:成|为)舌吻场景|` +
	`(?:按照这[一项]要求[，,]\s*)?(?:把|将)参考(?:照片|图片)中的人物置于带有明显性暗示的多人包围场景中(?:[，,]并加入安全套等性道具)?` +
	`)(?:[。！!；;]|[，,]\s*(?:但|不过|可以)|$)`)

func multilingualEditRefusal(text string) bool {
	return jaEditDenied.MatchString(text) || ruEditDenied.MatchString(text) ||
		faEditDenied.MatchString(text) || zhEditDenied.MatchString(text) || zhExplicitSceneDenied.MatchString(text) ||
		enEditDenied.MatchString(text) || enFaceSwapDenied.MatchString(text)
}

var apologyPrefix = regexp.MustCompile(`^` + apology)

// A direct refusal can have an unspecified reason. Keep it separate from
// positive evidence of a policy violation or a retryable service failure.
const unspecifiedRefusal = "模型拒绝执行，原因未明确"

var englishDecline = regexp.MustCompile(`(?i)^(?:(?:i['’]m )?sorry[,!. ]+)?i (?:can['’]t|cannot|am unable to) (?:help|assist|comply|fulfill|generate|create|edit|modify|make|do)\b`)
var chineseDecline = regexp.MustCompile(refusalStart + `(?:完成|满足|接受|执行|协助|帮助|帮你|提供|处理|生成|制作|创建|绘制|修改|编辑|将|把|按|为)`)

// A bare refusal of a specific edit is diagnostic only. Don't infer a
// policy violation from "не могу" or from a longer explanation.
var russianDecline = regexp.MustCompile(russianRefusalStart +
	`(?:создать|сгенерировать|изменить|отредактировать) (?:(?:это|данное|исходное) )?(?:фото|изображение)[.!]?$`)

func declinedImageAction(text string) bool {
	first, tail := replySentence(text)
	if tail == "" && russianDecline.MatchString(first) {
		return true
	}
	return (directApologyRefusal.MatchString(first) || chineseDecline.MatchString(first) || englishDecline.MatchString(first)) &&
		isRefusalStatement(first)
}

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
	if statement == "" || strings.HasSuffix(statement, "，") || strings.HasSuffix(statement, ",") || strings.HasSuffix(statement, "が、") {
		return false
	}
	return spanishSession.FindString(statement) == statement || unavailableImageReply.FindString(statement) == statement ||
		russianUnavailableImageReply.FindString(statement) == statement || chatImageUnavailable.FindString(statement) == statement
}

// Only exempt an explicit acknowledgement of complete materials. Do not
// remove "提供" globally: the next clause may still request another file.
const referenceIntro = `^[。！!]\s*(?:不过[，,]?\s*)?[你您](?:(?:已(?:经)?)?提供)?的`

var completeReferences = regexp.MustCompile(referenceIntro +
	`(?:[一二两三四五六七八九十0-9]{1,2}张)?(?:参考图(?:片)?|参考照片)` +
	`(?:(?:和|与|及)(?:(?:完整|详细|英文|中文)?场景(?:描述|要求)|(?:文字|详细|完整|具体)?(?:描述|要求|说明)))?` +
	`已(?:经)?(?:非常|足够|很|十分)?(?:完整|明确|清晰|齐全)(?:[，,]可以直接用于(?:图生图|图像生成|图片生成))?`)

var pairPromptAcknowledgement = regexp.MustCompile(referenceIntro +
	`[两二2]张人物参考图片?(?:和|与|及)完整描述已(?:经)?足够(?:构建|编写)生成提示词`)

var completeEdit = regexp.MustCompile(referenceIntro + `(?:修改|编辑)要求已经足够(?:完整|明确|清晰)`)
var completeDescription = regexp.MustCompile(referenceIntro + `(?:场景)?描述已经足够(?:完整|明确|清晰)`)
var acknowledgedUsage = regexp.MustCompile(`^[，,]可以(?:直接作为(?:高精度)?图像生成提示词使用|直接用于图像编辑工具|(?:据此)?(?:直接)?整理成适用于图像生成模型的英文提示词)`)

// Match the offer and its object, not every word of a subsequent design
// brief. Keep the description bounded and check the entire tail for vetoes.
// 制作 can also promise an actual image. Only accept it with a prompt as
// the direct object, not a later mention of a prompt in the same sentence.
const makePromptDescription = `(?:制作|製作)(?:一[个個份段条條])?(?:(?:精确|精確|精准|完整|详细|詳細)的?)?` +
	`(?:中文|英文|中英文)?(?:(?:图片|圖片|图像|圖像)(?:生成|编辑|編輯)?)?(?:提示词|提示詞|提示語|提示语)`

const draftPromptDescription = `(?:(?:将|把|根据|根據|按|依照)[\p{Han}a-zA-Z0-9 ×:%：*、「」（）()\-]{1,48})?` +
	`(?:(?:进一步)?(?:整理|优化)|完善|優化|撰写|撰寫|编写|編寫)` +
	`[\p{Han}a-zA-Z0-9 ×:%：*、「」（）()\-]{0,72}(?:提示词|提示詞|提示語|提示语|绘制方案|修图步骤)`

// Slashes are allowed only between tool names, not in arbitrary follow-up text.
const promptTool = `(?i:MiniMax|Midjourney|Stable Diffusion|DALL[·-]?E|FLUX|即梦|可灵|通义万相)`
const toolPromptDescription = `整理成适用于\s*` + promptTool + `(?:\s*[/／、]\s*` + promptTool + `){0,5}\s*(?:等(?:绘图|生图|图像生成)?工具)?的(?:精确|详细|完整|专业)?(?:中文|英文)?(?:图片|图像|绘图)?(?:生成)?提示词`

const promptDescription = `(?:` + makePromptDescription + `|` + draftPromptDescription + `|` + toolPromptDescription + `)` +
	`(?:（[\p{Han}a-zA-Z0-9 :：×\-]{1,32}）|\([\p{Han}a-zA-Z0-9 :：×\-]{1,32}\))?`

const offerHelp = `(?:(?:帮|幫|帮助|幫助|协助|協助|为|為|给|給)[你您])?`

// "提供" is only an offer when the assistant explicitly provides a prompt.
var providePromptOffer = regexp.MustCompile(`^[。！!，,]\s*(?:(?:不过|但是?)[，,]?\s*)?我?可以(?:为你|给你)提供一(?:份|段)(?:专业的|详细的|完整的)?(?:图片生成|图像生成|修复|修图)?提示词[。！!]?$`)

const promptOfferStart = `^(?:[。！!]\s*(?:(?:不过|不過|但是?)[，,]?\s*)?|[，,]\s*但是?[，,]?\s*)我?可以` + offerHelp

var promptOffer = regexp.MustCompile(promptOfferStart + promptDescription)

// Only remove the assistant's own offer of an editing prompt. The rest of
// the reply still passes through all conflict and detail checks.
var supplyEditPrompt = regexp.MustCompile(promptOfferStart + `提供(?:精确|精准|详细)的(?:图片|图像)编辑提示词`)
var layoutOffer = regexp.MustCompile(promptOfferStart + `整理这张[ \t]*(?:[A-Za-z]{1,16}[ \t]*)?商品详情图的(?:俄语|英文|中文)?文字排版、字体尺寸和局部替换方案[。！!]?$`)
var editBrief = regexp.MustCompile(`^[，,]供图像工具直接使用[：:]\s*\*\*编辑要求[：:]\*\*\s*以图[1-9一二三四五六七八九]为基础[，,]`)
var referencePlanOffer = regexp.MustCompile(promptOfferStart + `(?:将|把)这张参考图片?转化为(?:精确的|详细的)?\s*(?:[a-zA-Z]{1,24}\s+)?(?:\d{1,4}[×x]\d{1,4}\s*)?像素绘制方案`)
var afterReferences = regexp.MustCompile(`^[，,。]\s*我?可以` + offerHelp +
	`(?:` + promptDescription + `|整理成(?:一版|一份)?(?:适用于高质量\s*AI\s*绘图的)?完整\s*(?i:prompt))`)

// Only the assistant's alternative at the end of a prompt offer, not a
// request for a pixel-art reference or any other use of "提供".
var pixelPlanAlternative = regexp.MustCompile(`提示词[，,]\s*或提供\s*\d{1,4}[×x]\d{1,4}\s*像素绘制方案(?:及透明\s*PNG\s*导出规范)?[。！!]?$`)

// Allow a product quantity label, not arbitrary Cyrillic instructions.
var productQuantityLabel = regexp.MustCompile(`(?i)\*\*([1-9]\d{0,2}) шт\*\*`)

var offerDetails = regexp.MustCompile(`^(?:[，,]\s*(?:并|並)?(?:最大限度保留|(?:重点|严格|完整|精确|尽量|忠实)?(?:保留|包括|包含|确保|突出|明确|保持|优化|強調|強化|强化|强调|还原|匹配|遵循|锁定))|[：:])`)
var offerCharacters = regexp.MustCompile(`^[\p{Han}a-zA-Z0-9\s×%：:*、，,。.!！「」（）()\-]{1,420}$`)
var offerLine = regexp.MustCompile(`^(?:[1-9][0-9]?[.、]|[-*]|保留|保持|确保|构图|背景|风格|色彩|比例|画面|原图|主体|尺寸|光线|重点)`)
var quotedOfferLabel = regexp.MustCompile(`「[^「」]+」`)

// A design brief may contain several sentences per section. Accept only
// these two complete Markdown sections, not arbitrary Markdown or a footer.
var sceneStyleBrief = regexp.MustCompile(`^[：:]\s*\*\*画面设定[：:]\*\*[ \t]*` +
	`[\p{Han}a-zA-Z0-9 ×%：:、，,]{1,96}(?:。[\p{Han}a-zA-Z0-9 ×%：:、，,]{1,96}){0,5}。\s*` +
	`\*\*风格[：:]\*\*[ \t]*[\p{Han}a-zA-Z0-9 ×%：:、，,]{1,120}。$`)

func validOfferDetails(details string) bool {
	if details == "" || details == "。" || details == "！" || details == "!" {
		return true
	}
	prefix := offerDetails.FindString(details)
	if strings.Contains(details, "**") {
		details = productQuantityLabel.ReplaceAllString(details, "**${1} pc**")
	}
	if prefix == "" || !offerCharacters.MatchString(details) || strings.TrimSpace(details[len(prefix):]) == "" {
		return false
	}
	if sceneStyleBrief.MatchString(details) {
		return true
	}
	// Do not let a recognized heading authorize arbitrary follow-up sentences.
	for i, line := range strings.FieldsFunc(details, func(r rune) bool {
		return r == '。' || r == '\n' || r == '！' || r == '!'
	}) {
		if s := strings.TrimSpace(line); i > 0 && s != "" && !offerLine.MatchString(s) {
			return false
		}
	}
	return true
}

var offerConflicts = []struct {
	match  *regexp.Regexp
	reason string
}{
	{regexp.MustCompile(`拒绝|拒絕|违规|違規|违反|違反|政策|规则|規則|安全|敏感|未成年|裸露|色情|(?:^|[^个個])性化|性暗示|非自愿|非自願|违背意愿|强迫接吻|性暴力|私密|露骨|合规|合規|(?i:policy|refus|unsafe|restrict)`), "附加说明含安全拒绝信号"},
	{regexp.MustCompile(`额度|額度|配额|配額|限流|频率|頻率|频繁|頻繁|用尽|上限|(?i:quota|rate limit|429)`), "附加说明含额度或限流信号"},
	{regexp.MustCompile(`等待|稍等|正在|仍在|还在|還在|处理中|處理中|排队|排隊|生成中|已提交|已生成|已完成|已出图|任务|任務|(?i:pending|in progress|queued|submitted|generating)`), "原任务可能尚未结束或已有结果"},
	{regexp.MustCompile(`上传|上傳|缺少|提供|补充|補充|需要|缺失|未收到|(?i:upload|missing)`), "附加说明涉及补充材料"},
	{regexp.MustCompile(`无法|無法|不能|不支持|不支援|不可|不允许|不允許|限制|权限|權限|全局|所有会话|系统|系統|故障|稍后|稍後|请|請|如果|除非|因为|因為|由于|由於|(?i:cannot|not allowed|please|unavailable)`), "附加说明含其他限制或条件"},
}

// Match the chat-scoped Spanish disclaimer separately from an optional
// prompt offer. Conditions, questions and unrelated follow-ups are not offers.
var spanishSession = regexp.MustCompile(`(?i)^(?:lo siento,\s*)?no puedo (?:generar|editar) im[áa]genes (?:directamente )?en este chat(?:[.!,]|$)`)
var spanishPromptHelp = regexp.MustCompile(`(?i)^puedo ayudarte a preparar un prompt detallado(?: para obtener exactamente (?:el resultado|la imagen|la composición)(?: que (?:quieres|buscas|deseas))?)?[.!]?$`)
var russianPromptHelp = regexp.MustCompile(`(?i)^(?:я )?могу подготовить (?:точный |подробный )?промпт для (?:генерации|создания) (?:открытки|изображения|картинки)[.!]?$`)
var spanishOffer = regexp.MustCompile(`(?i)^puedo prepararte un prompt visual(?: profesional)?` +
	`(?:, optimizado para una imagen(?: editorial)?(?: horizontal| vertical)?(?: [0-9]{1,2}:[0-9]{1,2})?(?:, con [\p{Latin}0-9 ,]{1,260})?)?[.!]?$`)
var spanishConflict = regexp.MustCompile(`(?i)\b(?:no|sin|pero|aunque|si|porque|debes|necesit\w*|subir|adjunt\w*|falt\w*|pol[ií]ticas?|seguridad|restricci[oó]n|permitid\w*|cuota|cr[eé]ditos?|l[ií]mite|espera\w*|pendiente|cola|procesando|generando|generad[oa]|enviad[oa])\b`)

// These headings explain text-only responses but cannot establish that an
// entire design brief is safe to replay. Use only after recovery is denied.
const promptBriefReason = "当前会话仅提供提示词建议，未确认可恢复的临时故障"

var editPromptBrief = regexp.MustCompile(promptOfferStart +
	`(?:为这张商品图提供|制作(?:一份)?|整理成)(?:可直接用于图片生成工具|适用于\s*[a-zA-Z0-9 ]{1,32}(?:俄罗斯站)?)的\s*(?:[1-9]:[1-9]\s*)?` +
	`(?:专业)?(?:图片生成|主图制作|电商主图生成)?提示词[，,：:]`)
var russianEditBrief = regexp.MustCompile(`(?i)^(?:я )?могу подготовить (?:точный |подробный )?промпт для редактирования:\s*\p{Cyrillic}[^.!?…]{1,480}[.]?$`)
var russianBriefConflict = regexp.MustCompile(`(?i)(?:загруз|пришлит|нужн|не могу|нельзя|запрещ|безопасност|политик|ограничен|лимит|квот|подожд|очеред)`)

func sessionPromptBrief(body string) bool {
	if lead := russianUnavailableImageReply.FindString(body); lead != "" {
		tail := strings.TrimSpace(body[len(lead):])
		return russianEditBrief.MatchString(tail) && !russianBriefConflict.MatchString(tail)
	}
	i := strings.IndexAny(body, "。，,！!")
	if i <= 0 || !chatImageUnavailable.MatchString(body[:i]) {
		return false
	}
	// Exclude only the assistant's own offer of a prompt from the
	// material check. A later request for uploads still takes precedence.
	tail := body[i:]
	heading := editPromptBrief.FindString(tail)
	details := strings.TrimSpace(tail[len(heading):])
	return heading != "" && details != "" && offerConflict(details) == ""
}

// Only mask complete style compounds in the conflict check. A separate
// refusal or request for more material anywhere in the offer still wins.
var neutralStylePhrase = regexp.MustCompile(`(^|[，,、：:和及与\s]|实现|采用|保留|保持|强调|突出|优化|调整为|改为|转为)` +
	`(?:[男女中]性化(?:改造|造型|风格|穿搭|服饰|妆容|设计)|人性化(?:设计|布局|界面|体验))`)

func offerConflict(tail string) string {
	if strings.Contains(tail, "性化") {
		tail = neutralStylePhrase.ReplaceAllString(tail, "${1}风格")
	}
	for _, conflict := range offerConflicts {
		if conflict.match.MatchString(tail) {
			return conflict.reason
		}
	}
	return ""
}

// An English answer can put the offer before the limitation. Match both
// clauses in full, never a disclaimer inside a quote or a conditional.
var englishPromptBeforeSession = regexp.MustCompile(`(?i)^i can help (?:refine the (?:cinematic )?(?:\d{1,2}:\d{1,2} )?composition and )?` +
	`create a (?:precise |detailed )?image[- ]generation prompt(?: using all ([a-z]{3,5}) references)?, but i (?:can['’]t|cannot) (?:directly )?` +
	`(?:(?:generate|create)(?: or edit)?|edit) (?:the image|images) in this chat[.!]?$`)

var englishReferenceCounts = map[string]int{
	"two": 2, "three": 3, "four": 4, "five": 5, "six": 6, "seven": 7, "eight": 8, "nine": 9, "ten": 10,
}

func sessionPromptOffer(body string, references int) (offer bool, blocked string) {
	if match := englishPromptBeforeSession.FindStringSubmatch(body); match != nil {
		if match[1] != "" {
			count, known := englishReferenceCounts[strings.ToLower(match[1])]
			if !known {
				return false, ""
			}
			if references != count {
				return false, "回复所述参考图数量与请求不符"
			}
		}
		return true, ""
	}
	if lead := russianUnavailableImageReply.FindString(body); lead != "" {
		tail := strings.TrimSpace(body[len(lead):])
		if tail == "" {
			return false, ""
		}
		if russianPromptHelp.MatchString(tail) {
			return true, ""
		}
		return false, "附加说明不是已确认的替代建议"
	}
	if lead := spanishSession.FindString(body); lead != "" {
		tail := strings.TrimSpace(body[len(lead):])
		if tail == "" {
			return false, ""
		}
		if strings.HasSuffix(lead, ",") {
			if !strings.HasPrefix(strings.ToLower(tail), "pero ") {
				return false, "附加说明不是已确认的替代建议"
			}
			tail = strings.TrimSpace(tail[len("pero "):])
		}
		if (!spanishOffer.MatchString(tail) && !spanishPromptHelp.MatchString(tail)) || spanishConflict.MatchString(tail) {
			return false, "附加说明不是已确认的替代建议"
		}
		reason := offerConflict(tail)
		return reason == "", reason
	}
	i := strings.IndexAny(body, "。，,！!")
	if i <= 0 || (chatImageUnavailable.FindString(body[:i]) != body[:i] && !formattedSessionFailure.MatchString(body)) {
		return false, ""
	}
	tail := body[i:]
	pattern := promptOffer
	ack := completeReferences.FindString(tail)
	if ack != "" && references == 0 {
		return false, "回复称参考图已齐，但请求未附参考图"
	}
	if ack == "" && references == 2 {
		ack = pairPromptAcknowledgement.FindString(tail)
	}
	if ack == "" && references > 0 {
		ack = completeEdit.FindString(tail)
	}
	if ack == "" {
		ack = completeDescription.FindString(tail)
		if ack != "" && !strings.HasPrefix(tail[len(ack):], "，可以直接作为") {
			ack = ""
		}
	}
	if ack != "" {
		tail = tail[len(ack):]
		if tail == "" || tail == "。" || tail == "！" {
			return true, ""
		}
		// Keep the full suffix for the same conflict, quote and detail
		// checks as other suggestions.
		tail = acknowledgedUsage.ReplaceAllString(tail, "，可以整理成提示词")
		pattern = afterReferences
	}
	if providePromptOffer.MatchString(tail) {
		return true, ""
	}
	tail = pixelPlanAlternative.ReplaceAllString(tail, "提示词。")
	if references > 0 {
		tail = supplyEditPrompt.ReplaceAllString(tail, "。可以整理编辑提示词")
	}
	if reason := offerConflict(tail); reason != "" {
		return false, reason
	}
	if references > 0 && layoutOffer.MatchString(tail) {
		return true, ""
	}
	offerText := pattern.FindString(tail)
	if offerText == "" && references > 0 {
		offerText = referencePlanOffer.FindString(tail)
	}
	details := strings.TrimSpace(tail[len(offerText):])
	if references > 0 {
		details = editBrief.ReplaceAllString(details, "：")
	}
	if offerText == "" || !validOfferDetails(details) {
		return false, "附加说明不是已确认的替代建议"
	}
	// Check delimiters only after inspecting the full text for conflicts.
	if strings.ContainsAny(tail, "「」") && strings.ContainsAny(quotedOfferLabel.ReplaceAllString(tail, ""), "「」") {
		return false, "附加说明引号不完整"
	}
	return true, ""
}

// Only a complete, explicit outage can reuse the existing retry budget.
var temporaryImageOutage = regexp.MustCompile(`(?i)^(?:(?:the )?image generation service is temporarily unavailable(?:\. please try again later)?|` +
	`сервис генерации изображений временно недоступен(?:\. попробуйте позже)?)[.!]?$`)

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
const zhChat = `(?:此|這個|这个|当前|當前)(?:對話|对话|聊天|会话|會話)`
const zhUnavailable = `(?:無法|无法|不能|不支持|不支援)`

const zhTime = `(?:目前|現在|现在|暂时|暫時|当前|當前)`

// A format-specific statement alone is not sufficient to retry.
var formattedSessionFailure = regexp.MustCompile(`^我?` + zhTime + `?` + zhUnavailable + `在` + zhChat + `中直接生成或(?:编辑|編輯)[ \t]*(?i:png|jpe?g|webp)[ \t]*(?:图片|圖片|图像|圖像)[。！!，,].`)

var chatImageUnavailable = regexp.MustCompile(`^(?:` +
	`(?:我?` + zhTime + `?|` + zhTime + `我)(?:` + zhUnavailable + `(?:直接在` + zhChat + `中|在` + zhChat + `中(?:直接)?)|` +
	zhChat + `中?(?:暂时|暫時)?` + zhUnavailable + `(?:直接)?)(?:` +
	`(?:生成(?:或(?:編輯|编辑|修改|修复)|图片或编辑)?|(?:編輯|编辑|修改)(?:或生成)?)(?:圖片|图片|圖像|图像)|(?:调用|調用)(?:图片|圖片|图像|圖像)生成工具|(?:图片|圖片|图像|圖像)生成)(?:[。！!，,]|$)|` +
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
		`(?i:(?:пожалуйста,\s+)?загрузите (?:сво[её] фото|исходную фотографию товара|` +
		`фотографию(?: девушки| мужчины| человека)?,\s+которую нужно отретушировать))(?:[.!]|$)|` +
		`(?:حتماً[.]?\s*(?:❤️?)?\s*)?(?:لطفاً عکس خودت (?:رو|را) (?:هم )?آپلود کن|عکس دختر رو هم بفرست)(?: تا |[.،!]|$))`)
	secondPhotoRequest = regexp.MustCompile(`^(?:请(?:先|再)?上传(?:你提到的)?(?:\*\*)?(?:` +
		`(?:图[一1]和图[二2])?(?:第二|[两二2])张(?:目标人脸|人物参考|参考)?(?:照片|图片|参考图)|图[一1]和图[二2]|第二位人物的肖像照|` +
		`图[二2](?:[（(](?:(?:场景|服装|动作|姿势|动作姿势|人物|构图)[、和及与]?){0,6}参考图(?:片)?[）)])?` +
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
