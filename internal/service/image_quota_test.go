package service

import (
	"testing"
	"time"
)

func TestImageQuotaReset(t *testing.T) {
	now := time.Date(2026, 12, 10, 11, 7, 0, 0, imageQuotaClockZone)
	msg := "你的套餐目前额度不足，暂时无法创建图像，不过 明天 09:38 后 会有更多额度可用。"
	if !imageQuotaDenied(msg) || imageQuotaDenied("Your request violates the content policy.") {
		t.Fatal("quota denial was not distinguished from policy refusal")
	}
	for _, test := range []struct{ text, want string }{
		{msg, "2026-12-11T09:38:00+08:00"},
		{"你的套餐目前额度不足，暂时无法创建图像，不过 18:45 后 会有更多额度可用。", "2026-12-10T18:45:00+08:00"},
		{"18：45 以后可重试", "2026-12-10T18:45:00+08:00"},
		{"08:00 后有额度", "2026-12-10T11:37:00+08:00"},
		{"You have reached your image generation limit. Try tomorrow at 12:15 AM.", "2026-12-11T00:15:00+08:00"},
		{"今天 08:00", "2026-12-10T11:37:00+08:00"},
		{"明天 28:12", "2026-12-10T11:37:00+08:00"},
		{"稍后再试", "2026-12-10T11:37:00+08:00"},
	} {
		if got := imageQuotaReset(test.text, now, 30*time.Minute).In(imageQuotaClockZone).Format(time.RFC3339); got != test.want {
			t.Errorf("%q: got %s, want %s", test.text, got, test.want)
		}
	}
}
