package config

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
)

// Identify the exact rule order, disabled entries and exclusions pinned at
// admission. Do not include unrelated settings or store a copy in each log.
func (s ImageSettings) ReplyRuleVersion() string {
	h := sha256.New()
	for _, group := range []struct{ prefix, raw string }{
		{"", s.ReplyRules}, {"legacy_word:", s.PolicyKeywords}, {"legacy_group:", s.PolicyGroups},
	} {
		for line := range strings.SplitSeq(group.raw, "\n") {
			if line != "" {
				fmt.Fprintln(h, group.prefix+line)
			}
		}
	}
	fmt.Fprint(h, "\x00", s.PolicyExclusions)
	// Preserve historical versions when the switch is off.
	if s.BlockReplyRules {
		fmt.Fprint(h, "\x00block_reply_rules")
	}
	return fmt.Sprintf("%x", h.Sum(nil)[:8])
}

// One "[!]kind:phrase+phrase" per line keeps request snapshots immutable.
// "!" disables a rule without losing its position. Legacy ordinary words
// containing "+" remain literal, even after editing and saving the list.
// Rule order matters, but term order within a rule does not.
func normalizeReplyRules(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	if len(raw) > 384*1024 {
		return "", fmt.Errorf("%w：回复分类规则过长", ErrImageSchedule)
	}
	lines := strings.Split(raw, "\n")
	if len(lines) > 600 {
		return "", fmt.Errorf("%w：最多保存 600 条回复分类规则", ErrImageSchedule)
	}
	seen := make(map[string]int)
	for i, line := range lines {
		tag, pattern, _ := strings.Cut(line, ":")
		kind := strings.TrimPrefix(tag, "!")
		switch kind {
		case "policy", "unavailable", "reference", "prompt", "technical", "text",
			"missing_image", "missing_document", "question", "legacy_word", "legacy_group":
		default:
			return "", fmt.Errorf("%w：第 %d 条回复分类无效", ErrImageSchedule, i+1)
		}
		group := kind == "legacy_group" || kind != "legacy_word" && strings.ContainsAny(pattern, "+＋")
		pattern, err := normalizePolicyKeywords(pattern, group)
		if err != nil || pattern == "" {
			return "", fmt.Errorf("%w：第 %d 条命中词须为 2 至 128 个字符，组合词不能留空或重复", ErrImageSchedule, i+1)
		}
		lines[i] = tag + ":" + pattern
		// Historically the three lists could overlap; never reject an
		// existing configuration solely because it was combined.
		if kind == "legacy_word" || kind == "legacy_group" {
			continue
		}
		parts := strings.Split(strings.ToLower(pattern), "+")
		slices.Sort(parts)
		key := strings.Join(parts, "+")
		if prev := seen[key]; prev != 0 {
			return "", fmt.Errorf("%w：第 %d 条命中词与第 %d 条重复", ErrImageSchedule, i+1, prev)
		}
		seen[key] = i + 1
	}
	return strings.Join(lines, "\n"), nil
}
