package config

import (
	"fmt"
	"slices"
	"strings"
)

// One "kind:phrase+phrase" per line keeps request snapshots immutable.
// Rule order matters, but term order within a rule does not.
func normalizeReplyRules(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	if len(raw) > 128*1024 {
		return "", fmt.Errorf("%w：回复分类规则过长", ErrImageSchedule)
	}
	lines := strings.Split(raw, "\n")
	if len(lines) > 200 {
		return "", fmt.Errorf("%w：最多保存 200 条回复分类规则", ErrImageSchedule)
	}
	seen := make(map[string]int)
	for i, line := range lines {
		kind, pattern, _ := strings.Cut(line, ":")
		switch kind {
		case "policy", "unavailable", "reference", "prompt", "technical", "text":
		default:
			return "", fmt.Errorf("%w：第 %d 条回复分类无效", ErrImageSchedule, i+1)
		}
		pattern, err := normalizePolicyKeywords(pattern, strings.ContainsAny(pattern, "+＋"))
		if err != nil || pattern == "" {
			return "", fmt.Errorf("%w：第 %d 条命中词须为 2 至 128 个字符，组合词不能留空或重复", ErrImageSchedule, i+1)
		}
		parts := strings.Split(strings.ToLower(pattern), "+")
		slices.Sort(parts)
		key := strings.Join(parts, "+")
		if prev := seen[key]; prev != 0 {
			return "", fmt.Errorf("%w：第 %d 条命中词与第 %d 条重复", ErrImageSchedule, i+1, prev)
		}
		seen[key] = i + 1
		lines[i] = kind + ":" + pattern
	}
	return strings.Join(lines, "\n"), nil
}
