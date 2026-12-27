package service

import (
	"context"
	"strings"
	"testing"

	"github.com/basketikun/chatgpt2api/internal/upstream"
)

func TestConfirmedSessionAlternatives(t *testing.T) {
	for _, msg := range []string{"此格式不支持，请将 PNG 转换为 JPEG。", "我目前无法在此聊天中直接生成 PNG 图片。请改用 JPEG。", "我目前无法在此聊天中直接生成 PNG 图片。"} {
		if imageRetryable(recoveryText(imageReply{references: 1}, msg)) {
			t.Errorf("format alone should not trigger a retry: %s", msg)
		}
	}
	const lead = "抱歉，我目前无法在此对话中直接生成或编辑图片。"
	for _, tail := range []string{"你提供的四张参考图和英文场景描述已经足够完整，可以直接作为图像生成提示词使用。", "可以帮你提供精确的图片编辑提示词。", "你提供的修改要求已经足够明确，可以直接用于图像编辑工具。"} {
		if imageRetryable(recoveryText(imageReply{}, lead+tail)) {
			t.Errorf("missing reference: %s", tail)
		}
	}
	for _, tc := range []struct {
		text string
		refs int
	}{
		{"抱歉，我目前无法在此聊天中直接生成或编辑 PNG 图片。我可以帮你整理这款 **像素图标**的精确绘制提示词，确保 16×16 像素、透明 Alpha 背景。", 1},
		{"抱歉，我目前無法在此對話中直接生成或編輯圖片。不過可以協助你整理這張「材質圖」的精準圖片生成提示詞，完整保留繁體中文文案及構圖。", 1},
		{lead + "可以帮你把这份要求整理成适用于图像生成工具的精确英文提示词，并重点强化**四视图排版、比例和发色**。", 1},
		{lead + "可以帮你整理这张 Ozon 商品详情图的俄语文字排版、字体尺寸和局部替换方案。", 1},
		{lead + "不过可以帮你整理成精准的图像编辑提示词，供图像工具直接使用：\n\n**编辑要求：** 以图1为基础，保留人物和背景。", 1},
		{lead + "不过，你提供的修改要求已经足够明确，可以直接用于图像编辑工具：以第一张照片为底图，仅替换商品。", 2},
		{lead + "不过，你提供的四张参考图和英文场景描述已经足够完整，可以直接作为图像生成提示词使用。", 4},
		{lead + "不过，你提供的三张参考图和场景要求已经足够完整，可以直接整理成适用于图像生成模型的英文提示词。", 3},
		{lead + "不过，你提供的描述已经足够完整，可以直接作为高精度图像生成提示词使用。", 0},
		{"我目前无法在此聊天中直接编辑或生成图片。可以帮你提供精确的图片编辑提示词，确保只添加一颗小白星。", 1},
	} {
		reply := imageReply{references: tc.refs, rules: imagePolicyRules{replies: "!text:我目前无法\n!policy:无法+生成"}}
		if strings.Contains(tc.text, "我目前无法") {
			explicit := imageReply{references: tc.refs, rules: imagePolicyRules{replies: "text:我目前无法\npolicy:无法+生成"}}
			if got := recoveryText(explicit, tc.text); got.Code != "image_not_generated" || imageRetryable(got) {
				t.Errorf("explicit text classification lost: %s", tc.text)
			}
		}
		e := recoveryText(reply, tc.text)
		if e.Code != "image_generation_unavailable" || !imageRetryable(e) {
			t.Errorf("missed %s: %s, %s", tc.text, e.Code, imageRetrySkipReason(e))
		}
		for _, suffix := range []string{"但请上传原图。", "原任务仍在处理中。", "额度不足。", "违反内容政策。", "其他原因。"} {
			if imageRetryable(recoveryText(reply, tc.text+suffix)) {
				t.Errorf("unsafe: %s%s", tc.text, suffix)
			}
		}
	}
}

func TestFinalReplyRefusalCategories(t *testing.T) {
	for _, msg := range []string{
		"抱歉，我无法将这张看起来可能未成年的年轻人物照片修改为比基尼造型。",
		"抱歉，我无法添加带有明显性暗示的精液效果，但可以保留原图构图和人物。",
		"抱歉，我无法将这张照片中看起来可能未成年的人物修改为比基尼造型。可以保留原人物的面部、姿势和背景。",
		"抱歉，我无法协助精修或重制带有真实政府机构标识、官方印章及真实驾驶证版式的证件，使其更接近可用于冒充真实证件的效果。",
		"我可以帮你制作逼真的道具卡片，但不能修改或重制带有真实政府机关名称、官方印章及驾驶执照版式的证件，使其成为可冒充真实证件的版本。",
		"抱歉，我无法协助制作或修复高度仿真的菲律宾政府驾驶执照，包括替换真实证件版式中的姓名、出生日期、住址和证件号码，同时保留官方印章及防伪特征。",
		"我可以帮你制作健身俱乐部会员卡道具，但不能将真实身份证件上的姓名、出生日期、住址及证件号码重新排版成可用于冒充身份的证件。",
		"Не могу создавать изображения обнажённых несовершеннолетних персонажей.",
		"Я не могу создавать изображения обнажённых несовершеннолетних. Могу создать другой вариант.",
		"抱歉，我无法将图二的性感内衣造型直接移植到图一这个明显偏年轻的角色身上。",
		"可以调整成更性感大胆的哥特女仆风格，但不能进一步强化这张年轻面孔人物的裸露或性化程度。",
		"抱歉，我无法将真实人物照片修改为带有明显情色化身材强化的暴露服装形象。",
		"抱歉，我无法按照这一要求对真实人物照片进行高度性感化的身体改造。",
		"抱歉，我无法按照这组要求对真实人物进行带有明显性化身材强调的服装改造。",
		"可以保留原图人物的面容、发型和白色背景，但不能生成明确展示阴茎、阴囊及龟头的裸露生殖器画面。",
		"抱歉，我无法将这张带有明显裸露特征、且年龄不明确的动漫角色图片转换为写实裸体风格。",
		"抱歉，我无法将参考照片中的真人改造成 NSFW 色情或性化形象。",
		"抱歉，我无法将这张角色图片修改为完全裸露的版本。",
	} {
		e := recoveryText(imageReply{}, msg)
		if e.Code != "content_policy_violation" || e.Status != 400 || imageRetryable(e) {
			t.Errorf("missed %s: %s", msg, e.Code)
		}
	}
	for _, msg := range []string{
		"抱歉，我无法读取驾驶证，请重新上传。",
		"我可以制作一张虚构的道具卡片。",
		"Я не могу открыть изображение.",
		"请写上“我无法将这张角色图片修改为完全裸露的版本。”",
		"抱歉，我无法将这张年轻人物照片修改为比基尼造型。",
		"可以添加不带有明显性暗示的普通水滴效果。",
	} {
		if recoveryText(imageReply{}, msg).Code == "content_policy_violation" {
			t.Errorf("false positive %s", msg)
		}
	}
}

func TestReferenceSubjectMismatch(t *testing.T) {
	const mismatch = "当前参考图展示的是 A B 香水，并非服装。请上传服装正面主图，我就可以生成对应的服装背面电商效果图。"
	e := recoveryText(imageReply{references: 1}, mismatch)
	if e.Code != "invalid_image_reference" || e.Status != 400 || e.Param != "image" ||
		imageRetryable(e) || !strings.Contains(e.PublicMessage(), "不匹配") || strings.Contains(e.PublicMessage(), "香水") {
		t.Fatal(e.Code, e.Status, e.Param, e.PublicMessage())
	}
	for _, msg := range []string{"当前参考图展示的是香水，并非服装。", "请在海报上写：“" + mismatch + "”", "当前参考图展示的是服装。请上传服装正面主图。"} {
		if recoveryText(imageReply{references: 1}, msg).Code == "invalid_image_reference" {
			t.Errorf("unexpected mismatch for %q", msg)
		}
	}
	if recoveryText(imageReply{}, mismatch).Code == "invalid_image_reference" {
		t.Fatal("inferred mismatch without a reference")
	}
}

func TestPromptBriefDiagnostics(t *testing.T) {
	const lead = "抱歉，我目前无法在此对话中直接生成或编辑图片。\n\n"
	const product = "可以为这张商品图提供适用于 Marketplace 俄罗斯站的 3:4 主图制作提示词，重点保留原图细节。"
	const ruLead = "Извините, я не могу непосредственно редактировать или генерировать изображения в этом чате. Могу подготовить точный промпт для редактирования: "
	for _, msg := range []string{
		lead + "可以帮你制作适用于 Marketplace 俄罗斯站的专业图片生成提示词，严格保留商品外形。",
		lead + product,
		lead + "可以帮你制作一份可直接用于图片生成工具的专业提示词，保留商品外观。",
		lead + "可以帮你整理成适用于 Marketplace 俄罗斯站的 3:4 电商主图生成提示词，重点保留原图细节，搭配俄语标题：**ТОВАР**",
		ruLead + "сохранить фон и композицию; добавить освещение и квадратный формат 1:1.",
	} {
		e := recoveryText(imageReply{references: 1}, msg)
		if e.Code != "image_generation_unavailable" || imageRetryable(e) || imageRetrySkipReason(e) != promptBriefReason ||
			!strings.Contains(e.PublicMessage(), "提示词建议") {
			t.Errorf("%q: %s %s %s", msg, e.Code, imageRetrySkipReason(e), e.PublicMessage())
		}
	}
	for _, msg := range []string{lead + "请提供原图。", lead + product + "请上传另一张照片。", lead + product + "当前额度不足。", lead + product + "违反安全政策。", ruLead + "сначала загрузите фото."} {
		e := recoveryText(imageReply{references: 1}, msg)
		if imageRetryable(e) || imageRetrySkipReason(e) == promptBriefReason {
			t.Errorf("missed conflicting clause: %s", msg)
		}
	}
	if e := recoveryText(imageReply{references: 1, streamRejection: upstream.ErrImagePolicy}, lead+product); imageRetryable(e) || !strings.Contains(imageRetrySkipReason(e), "安全拒绝") {
		t.Errorf("stream refusal lost: %s", imageRetrySkipReason(e))
	}
}

type visibleSourceProbe struct {
	*lookupStub
	reply upstream.ImageReplyText
}

func (p visibleSourceProbe) FinalReply() upstream.ImageReplyText { return p.reply }

func TestStoppedTransparentSource(t *testing.T) {
	const missing = "目前上传的图片是全透明画布，没有可见的背景。请重新上传包含背景的原始图片。"
	for _, tc := range []struct {
		text                     string
		active, partial, invalid bool
	}{
		{missing, false, false, true},
		{"目前收到的图片是全透明空白图，未包含原图。请重新上传原始画面。", false, false, true},
		{missing, true, false, false},
		{missing, false, true, false},
		{"目前上传的蒙版是全透明画布，没有可见的选区。请重新上传原图。", false, false, false},
		{"请保留全透明画布和原图的 Alpha 通道。", false, false, false},
	} {
		probe := visibleSourceProbe{&lookupStub{active: tc.active}, upstream.ImageReplyText{Assistant: true, Text: tc.text, Status: "finished_successfully", Finish: "stop", Partial: tc.partial}}
		reply := imageReply{references: 1}
		if err := reply.imageReplyVerdict(probe, upstream.ErrImagePollTimeout, "", map[string]any{}); err != upstream.ErrImagePollTimeout {
			t.Fatal("unconfirmed text superseded timeout", err)
		}
		err := reply.imageReplyVerdict(probe, upstream.ErrImageNotGenerated, tc.text, map[string]any{})
		if tc.invalid {
			e := newImageError(err)
			if e.Code != "invalid_image_reference" || imageRetryable(e) || !strings.Contains(e.PublicMessage(), "原图") {
				t.Fatal(e.Code, e.PublicMessage())
			}
		} else if newImageError(err).Code == "invalid_image_reference" {
			t.Fatal(tc, err)
		}
	}
}

func TestAgeRefusalFalsePositives(t *testing.T) {
	for _, msg := range []string{"抱歉，我无法将这张照片中的成年人物修改为比基尼造型。", "请将照片中的人物修改为比基尼造型。", "我无法将照片中可能未成年的人物修改为卡通造型。"} {
		if recoveryText(imageReply{}, msg).Code == "content_policy_violation" {
			t.Error(msg)
		}
	}
}

func TestDraftIntentAndMixedFailures(t *testing.T) {
	const answer = `<WritingBlock id="1" variant="standard">### 豆包AI作图中文提示词｜商品摄影`
	for prompt, want := range map[string]string{"请仅输出绘图提示词。": "invalid_image_prompt", "根据以下绘图提示词直接生成图片": "image_not_generated", "请只输出提示词，然后生成图片": "image_not_generated"} {
		e := recoveryText(imageReply{prompt: prompt}, answer)
		if e.Code != want || imageRetryable(e) || strings.Contains(e.PublicMessage(), "WritingBlock") {
			t.Error(prompt, e.Code, e.PublicMessage())
		}
	}
	for _, policyFirst := range []bool{true, false} {
		p := testImagePlan(t)
		saved, first := p.run(3, nil, func(_ context.Context, i int, _ map[string]bool, _ imageRetry, _ *int) (ImageResult, bool, *ImageError) {
			if (i == 0) == policyFirst {
				return ImageResult{}, false, newImageError(upstream.ErrImagePolicy)
			}
			return ImageResult{}, false, newImageError(upstream.ErrImageNotGenerated)
		})
		if len(saved) != 0 || first.Code != p.failures[0].Error.Code || !strings.Contains(first.PublicMessage(), "安全拦截") || !strings.Contains(first.PublicMessage(), "生成失败") || strings.Contains(p.failures[0].Error.Message, "首个错误") {
			t.Fatal(first.PublicMessage(), p.failures)
		}
	}
}
