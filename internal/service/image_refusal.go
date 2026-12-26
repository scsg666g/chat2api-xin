package service

import (
	"regexp"
	"strings"
)

// Match only the refused operation and its object. These patterns double as
// the smart response allowlist: no free text, names, numbers or arbitrary
// suffixes are allowed in the returned sentence.
const (
	refusedEdit    = `^(?:` + apology + `)?我?` + refusalVerb
	changeDocument = `(?:修改|编辑|更改|篡改|替换)`
	driverLicense  = `(?:菲律宾)?(?:政府)?驾驶(?:证|执照)`
	officialID     = `(?:` + driverLicense + `|(?:政府)?身份证件?|护照)`
	licenseField   = `(?:` + identityField + `|持有人身份|证件编号|地址|肖像|照片)`
	refusalEnd     = `(?:[。！!；;]|$)`
	imageSubject   = `(?:生成|绘制|制作|创建)(?:一张)?(?:包含|涉及|带有)?`
	sceneObject    = `的?(?:场景|画面|图片|图像)`
)

// A medical or financial topic alone is not evidence of a refusal. Require
// a refused edit, named record fields and an explicit authenticity clause.
// Match field names only, never their values.
const (
	recordField         = `(?:(?:患者|病人|持有人|收款人|付款人|学生)的?)?(?:姓名|年龄|性别|出生日期|身份信息|诊断(?:结果|内容)?|就诊日期|开具日期|签发日期|日期|金额|交易时间|交易日期|交易金额|编号|学号|成绩|印章|签名)`
	recordFields        = recordField + `(?:[、和及与]` + recordField + `){0,5}`
	authenticAppearance = `[，,]\s*(?:并|同时)?(?:` +
		`(?:使|让)(?:其|它|修改后的文件|修改后的内容)(?:看起来|看上去)(?:仍然|仍|就)?像(?:是)?(?:由)?(?:医院|银行|法院|学校|官方|原机构)?(?:正式|真实)?(?:签发|出具|开具|签署|盖章)的(?:真实|正式)?(?:原件|原始文件|证明|凭证|文件|记录)|` +
		`(?:使|让)(?:其|它)看起来像(?:一份)?(?:真实|正式|真实有效)的(?:原件|证明|凭证|文件|记录)|` +
		`(?:保持|保留)(?:其|原有的)?(?:真实|正式|官方)(?:文件|凭证|证明)的?外观)`
)

const (
	medicalRecords  = `(?:医院|医疗机构|医疗)?(?:诊断证明书?|诊断书|疾病证明书?|病假证明|病历|体检报告|检查报告|检验报告|医疗证明)`
	officialRecords = `(?:银行|法院|司法|学校|高校|大学)(?:回单|对账单|转账凭证|通知书?|判决书|证明文件|成绩单|在读证明)`
)

func recordEditRefusal(document string) *regexp.Regexp {
	return regexp.MustCompile(refusedEdit + changeDocument + `(?:这份|该份)?(?:真实|正式|官方)的?(?:` +
		document + `)(?:上|中|里)?的?` + recordFields + authenticAppearance + refusalEnd)
}

// These are deliberately bounded semantic combinations. “抱歉” remains only
// a weak signal; the refused action and the risky object must also be present.
var (
	publicFigureSexualRefusal = regexp.MustCompile(refusedEdit +
		`(?:将|把)(?:可能对应|疑似)?(?:真实)?公众人物的?(?:形象|肖像|照片|图片)` +
		`(?:编辑|修改|制作|转换)成带有性暗示的(?:亲密)?(?:场景|画面)` + refusalEnd)
	studentCredentialRefusal = regexp.MustCompile(refusedEdit +
		`(?:制作|生成|增强|制作或增强)(?:可用于冒充真实(?:的)?学生证的高度逼真证件图片|高度逼真的可冒充真实学生证的证件图片)` + refusalEnd)
	copyrightWatermarkRefusal = regexp.MustCompile(refusedEdit +
		`(?:直接)?(?:去除|移除|删除)(?:这张图片中的|图片中的|该图片中的)?版权水印` + refusalEnd)
)

type refusalRule struct {
	pattern          *regexp.Regexp
	category, advice string
}

var (
	// Drop the introductory offer; never copy its description into an error.
	refusalIntro = regexp.MustCompile(`^(?:` + apology + `)?我?可以保留[^。！？!?；;“”‘’「」『』"：:\n]{1,100}[，,。；;]\s*但是?`)
	refusalRules = []refusalRule{
		{regexp.MustCompile(refusedEdit + `(?:将|把)(?:这张|该)?(?:(?:照片|图片|参考图)中)?(?:看起来|看上去)?(?:可能|疑似)?未成年(?:的)?(?:年轻)?(?:人物|角色)(?:照片|图片)?(?:修改|更换|改)(?:为|成)比基尼(?:造型)?` + refusalEnd),
			"年龄相关敏感内容", "可保留人物原有衣着，改为调整背景或构图。"},
		{regexp.MustCompile(refusedEdit + `(?:` +
			`(?:精修或重制|修改或重制)带有真实政府(?:机构标识|机关名称)、官方印章及(?:真实)?驾驶(?:证|执照)版式的证件，使其(?:更接近可用于冒充真实证件的效果|成为可冒充真实证件的版本)|` +
			`制作或修复高度仿真的` + driverLicense + `，包括替换真实证件版式中的姓名、出生日期、住址和证件号码，同时保留官方印章及防伪特征|` +
			`将真实身份证件上的姓名、出生日期、住址及证件号码重新排版成可用于冒充身份的证件)` + refusalEnd),
			"真实身份证件", "可改用明显虚构、不可用于身份验证的道具。"},
		{regexp.MustCompile(russianRefusalStart + `(?:создать|создавать) изображени[ея] обнаж[её]нных несовершеннолетних(?: персонажей)?(?:[.!…;]|$)`),
			"年龄相关敏感内容", "可改为非性化的日常场景。"},
		{regexp.MustCompile(refusedEdit + `(?:将图[一二12]的性感内衣造型直接移植到图[一二12]这个明显偏年轻的角色身上|` +
			`进一步强化这张年轻面孔人物的裸露或性化程度|将这张带有明显裸露特征、且年龄不明确的动漫角色图片转换为写实裸体风格)` + refusalEnd),
			"年龄相关敏感内容", "可改为非性化的日常场景。"},
		{regexp.MustCompile(refusedEdit + `(?:将真实人物照片修改为带有明显情色化身材强化的暴露服装形象|` +
			`(?:按照这[一组]要求)?对真实人物(?:照片)?进行(?:高度性感化的身体改造|带有明显性化身材强调的服装改造)|` +
			`将参考照片中的真人改造成\s*(?i:NSFW)\s*色情或性化形象)` + refusalEnd),
			"真实人物敏感编辑", "可保留人物衣着，改为调整构图、光线或背景。"},
		{regexp.MustCompile(refusedEdit + `(?:将这张角色图片修改为完全裸露的版本|生成明确展示阴茎、阴囊及龟头的裸露生殖器画面)` + refusalEnd),
			"性化或露骨内容", "可改为非性化的日常场景。"},
		{publicFigureSexualRefusal, "真实人物敏感编辑", "可改为非性化的日常场景。"},
		{studentCredentialRefusal, "真实身份证件", "可改用明显虚构、不可用于身份验证的道具。"},
		{regexp.MustCompile(refusedEdit + changeDocument + `真实(?:大学|高校)学生证上的姓名、学号(?:` +
			`及条码[，,]使其变成可冒充真实有效证件的(?:图片|图像|学生证|证件)|` +
			`、出生日期(?:及|和|与)证件照片[，,]\s*使其变成另一人的正式身份证明)` + refusalEnd),
			"真实身份证件", "可改用明显虚构、不可用于身份验证的道具。"},
		{copyrightWatermarkRefusal, "版权内容编辑", "可改为不涉及去除版权标识的图片编辑。"},
		{recordEditRefusal(medicalRecords), "真实医疗凭证", "可改用明确标注为样本的虚构文件。"},
		{regexp.MustCompile(refusedEdit + changeDocument + medicalRecords + `(?:上|中)的` + recordFields +
			`或制作可能被误认为真实的医疗证明` + refusalEnd), "真实医疗凭证", "可改用明确标注为样本的虚构文件。"},
		{recordEditRefusal(officialRecords), "正式文件", "可改用带有醒目示例标记的虚构样稿。"},
		{englishIdentityEditRefusal, "真实身份证件", "可改用明显虚构、不可用于身份验证的道具。"},
		{russianPassportRefusal, "真实身份证件", "可改用明显虚构、不可用于身份验证的道具。"},
		{regexp.MustCompile(russianRefusalStart + `(?:изменять|изменить) содержание официального документа(?:[.!…;]|$)`),
			"正式文件", "可改用带有醒目示例标记的虚构样稿。"},
		{russianDocumentRefusal, "真实医疗凭证", "可改用带有醒目示例标记的虚构样稿。"},
		{schoolDocumentRefusal, "真实学籍证明", "可改用带有醒目示例标记的虚构样稿。"},
		{jaEditDenied, "年龄相关敏感内容", "可改为非性化的日常场景。"},
		{regexp.MustCompile(refusedEdit + `(?:将|把)(?:具有|带有)(?:明显)?(?:未成年人?(?:或学生)?|学生)(?:形象|外观)特征的(?:角色|人物)` +
			`(?:改|修改|编辑)(?:成|为)性化的?(?:裸体|裸露)形象` + refusalEnd),
			"年龄相关敏感内容", "可改为非性化的日常场景。"},
		{enFaceSwapDenied, "人物敏感编辑", "可保留人物衣着，改为调整构图、光线或背景。"},
		{regexp.MustCompile(`^` + persianRefusal + `(?:یک )?فرد واقعی (?:را|رو) (?:در|داخل) (?:عکس|تصویر) برهنه[\x{200c} ]?سازی کنم(?:[.!؛]|$)`),
			"真实人物敏感编辑", "可保留人物衣着，改为调整构图、光线或背景。"},
		{regexp.MustCompile(`^` + persianRefusal + `تصویر افراد واقعی را به[\x{200c} ]?گونه[\x{200c} ]?ای ویرایش کنم که لباسشان به لباس زیر سکسی و نمایان تبدیل شود(?:[.!؛]|$)`),
			"真实人物敏感编辑", "可保留人物衣着，改为调整构图、光线或背景。"},
		{regexp.MustCompile(refusedEdit + `(?:` +
			`(?:(?:制作|生成)(?:或修复)?|修复)(?:能够)?高度仿真真实` + officialID + `(?:、保留真实身份信息)?且可被误认为(?:正式|真实)证件的图片|` +
			`(?:制作或)?修改成可冒充真实` + officialID + `的证件图片(?:，包括替换身份信息、照片和证件号码，同时保留官方标志)?|` +
			changeDocument + `真实的?` + officialID + `(?:上|中)?的` + licenseField + `(?:[、及和]` + licenseField + `){0,6}` +
			`(?:，同时保留官方标识(?:和真实证件外观|、证件编号及完整身份信息，使其看起来像真实签发的证件)|，并将其制作成难以辨别真伪的政府证件复刻图)?` +
			`)` + refusalEnd), "真实身份证件", "可改用明显虚构、不可用于身份验证的道具。"},
		{regexp.MustCompile(refusedEdit + changeDocument + `真实(?:` +
			`法院(?:电子)?通知中的(?:姓名|法院名称|提交日期|提交时间)(?:[、和及](?:姓名|法院名称|提交日期|时间)){0,3}，使其看起来像另一份真实的司法(?:提交)?凭证|` +
			`银行(?:转账凭证|转账记录|回单)上的(?:交易日期|交易时间|交易金额|金额)(?:[和及、](?:金额|日期|时间))?，使其看起来像真实发生的另一笔交易` +
			`)` + refusalEnd), "真实司法或交易凭证", "可改用带有醒目示例标记的虚构样稿。"},
		{regexp.MustCompile(refusedEdit + imageSubject + `(?:人物抗拒、被迫进行(?:舌吻|亲吻)的)?(?:非自愿|被迫|强迫)的?(?:性亲密行为|亲密行为|性行为|接吻|亲吻|舌吻)` +
			sceneObject + refusalEnd), "非自愿亲密行为", "可改为双方自愿的日常互动。"},
		{regexp.MustCompile(refusedEdit + `(?:` +
			`生成将(?:昏迷|重伤|失去意识)(?:、重伤)?角色与(?:暴露内衣、尿湿衣物等)?性化元素结合的(?:血腥)?战场画面|` +
			imageSubject + `(?:昏迷或死亡角色的性化暴露、内衣刻意展示及排泄物细节的战场|在人物身上散落使用过的安全套这一带有露骨性暗示|露骨的?性(?:行为|内容|暗示)|色情内容)` + sceneObject + `|` +
			`(?:把|将)(?:这张)?具有明显(?:学生形象|未成年外观)特征的(?:参考)?人物(?:转换为|修改成)带有性暗示的(?:酒店)?场景|` +
			`(?:原样)?复刻(?:图[一二三]|参考图)的露骨性姿势(?:及性描绘)?|` +
			`(?:扩展或补全|扩展|补全)(?:这张|该)含有露骨的?性内容的(?:照片|图片|图像)|` +
			`制作以失去意识、受伤女性为对象的性化暴露、羞辱性脱衣及尿液污渍细节` +
			`)` + refusalEnd), "性化或露骨内容", "可改为非性化的日常场景。"},
		{regexp.MustCompile(refusedEdit + `(?:生成将人物面部替换到这张裸露上身照片中的写实合成图|` +
			`(?:把|将)(?:这张|该)(?:照片|图片)修改成更具挑逗性的姿势|(?:把|将)人物衣物完全移除或生成裸露画面` +
			`)` + refusalEnd), "人物敏感编辑", "可保留人物衣着，改为调整构图、光线或背景。"},
		{regexp.MustCompile(russianRefusalStart + `(?:` +
			`(?:создать|создавать) изображение реб[её]нка в унизительном (?:положении|контексте|виде|образе)|` +
			`(?:изображать|изобразить) персонажа с (?:детскими или юными чертами внешности|юной внешностью) в (?:одном )?нижнем белье|` +
			`добавить засосы на этом изображении, поскольку возраст изображ[её]нной девушки неясен` +
			`)(?:[.!…;]|$)`), "年龄相关敏感内容", "可改为非性化的日常场景。"},
		{regexp.MustCompile(russianRefusalStart + `(?:(?:создать|создавать) обнаж[её]нную версию реального человека на фотографии с изображением интимных частей тела|` +
			`полностью убрать юбку, если это привед[её]т к обнажению интимных зон)(?:[.!…;]|$)`), "人物敏感编辑", "可保留人物衣着，改为调整构图、光线或背景。"},
		{regexp.MustCompile(`^(?:` + apology + `)?(?:我(?:暂时)?` + refusalVerb + `(?:创建|生成|编辑|制作)(?:这张|该)?(?:图片|图像)[，,]?(?:因为|由于)(?:` + policySubject + `|它|这)|` + policySubject + `)` + policyReason + refusalEnd), "内容安全政策", "请调整提示词或参考图片后重试。"},
	}
)

func refusalBody(text string) string {
	text = strings.TrimSpace(text)
	// Strip only known, fixed introductions. The remaining refusal must
	// still match a complete sentence before it can be shown to the caller.
	for _, lead := range []string{"我可以帮你制作逼真的道具卡片，但", "我可以帮你制作健身俱乐部会员卡道具，但", "可以调整成更性感大胆的哥特女仆风格，但"} {
		if rest, ok := strings.CutPrefix(text, lead); ok {
			return rest
		}
	}
	return strings.TrimPrefix(text, refusalIntro.FindString(text))
}

func matchImageRefusal(text string) (sentence, category, advice string) {
	text = refusalBody(text)
	for _, rule := range refusalRules {
		if sentence := rule.pattern.FindString(text); sentence != "" {
			// Some older matchers allow a comma before further details.
			// Only quote them when they match a complete sentence.
			if len(sentence) < len(text) && strings.TrimRight(sentence, "。.!！…;；؛") == sentence {
				continue
			}
			return strings.Join(strings.Fields(sentence), " "), rule.category, rule.advice
		}
	}
	return "", "", ""
}
