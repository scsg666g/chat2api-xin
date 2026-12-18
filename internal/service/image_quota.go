package service

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

var imageQuotaResetClock = regexp.MustCompile(`(?i)(今天|明天|后天|\btoday\b|\btomorrow\b)\s*(?:at\s*)?([0-9]{1,2})[:：]([0-9]{2})\s*(am|pm)?`)
var imageQuotaSameDayClock = regexp.MustCompile(`(?:^|[^0-9])([0-9]{1,2})[:：]([0-9]{2})\s*(?:之后|以后|后)`)
var imageQuotaClockZone = time.FixedZone("Asia/Shanghai", 8*60*60)

var imageQuotaNotice = regexp.MustCompile(`^(?:` + apology + `)?(?:你的|您的|当前|今日|本月)?(?:套餐|生图|图片生成|图像生成|生成图片|生成图像)?(?:目前|的)?额度(?:不足|已用完|已耗尽|已达上限)(?:[。！!，,\s]|$)`)

func imageQuotaDenied(message string) bool {
	text := strings.ToLower(strings.TrimSpace(message))
	return imageQuotaNotice.MatchString(text) ||
		(strings.Contains(text, "image generation limit") &&
			(strings.Contains(text, "you've reached") || strings.Contains(text, "you have reached")))
}

func imageQuotaReset(message string, now time.Time, fallback time.Duration) time.Time {
	match := imageQuotaResetClock.FindStringSubmatch(message)
	if match == nil {
		sameDay := imageQuotaSameDayClock.FindStringSubmatch(message)
		if sameDay == nil {
			return now.Add(fallback)
		}
		match = []string{sameDay[0], "今天", sameDay[1], sameDay[2], ""}
	}
	hour, _ := strconv.Atoi(match[2])
	minute, _ := strconv.Atoi(match[3])
	if period := strings.ToLower(match[4]); period != "" {
		if hour < 1 || hour > 12 {
			return now.Add(fallback)
		}
		hour %= 12
		if period == "pm" {
			hour += 12
		}
	}
	if minute > 59 || hour > 23 {
		return now.Add(fallback)
	}
	localNow := now.In(imageQuotaClockZone)
	days := 0
	switch strings.ToLower(match[1]) {
	case "明天", "tomorrow":
		days = 1
	case "后天":
		days = 2
	}
	until := time.Date(localNow.Year(), localNow.Month(), localNow.Day()+days, hour, minute, 0, 0, imageQuotaClockZone)
	if !until.After(now) {
		return now.Add(fallback)
	}
	return until
}
