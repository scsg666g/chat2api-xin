package service

import (
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
)

func stamp(at time.Time) *string {
	value := at.UTC().Format(time.RFC3339)
	return &value
}

func TestDueQuotaTokensSkipsInactiveStatuses(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	past := stamp(now.Add(-time.Hour))
	items := []repository.Account{
		{AccessToken: "normal", Status: "正常", ResetAfter: past},
		{AccessToken: "limited", Status: "限流", ResetAfter: past},
		{AccessToken: "disabled", Status: "禁用", ResetAfter: past},
		{AccessToken: "abnormal", Status: "异常", ResetAfter: past},
	}
	due, _ := dueQuotaTokens(items, now)
	got := map[string]bool{}
	for _, token := range due {
		got[token] = true
	}
	if len(got) != 2 || !got["normal"] || !got["limited"] {
		t.Fatalf("due = %v, want normal+limited only", due)
	}
}

func TestQuotaCheckDue(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		item   repository.Account
		expect bool
	}{
		{
			name:   "额度未到重置时间",
			item:   repository.Account{ResetAfter: stamp(now.Add(3 * time.Hour)), LastCheckAt: stamp(now.Add(-time.Hour))},
			expect: false,
		},
		{
			name:   "重置时间已过",
			item:   repository.Account{ResetAfter: stamp(now.Add(-time.Minute)), LastCheckAt: stamp(now.Add(-time.Hour))},
			expect: true,
		},
		{
			name:   "重置时间落在提前量内",
			item:   repository.Account{ResetAfter: stamp(now.Add(2 * time.Minute))},
			expect: true,
		},
		{
			name:   "缺 reset_after 但刚查过",
			item:   repository.Account{LastCheckAt: stamp(now.Add(-time.Hour))},
			expect: false,
		},
		{
			name:   "缺 reset_after 且超过兜底窗口",
			item:   repository.Account{LastCheckAt: stamp(now.Add(-7 * time.Hour))},
			expect: true,
		},
		{
			name:   "缺 reset_after 时退回最后使用时间",
			item:   repository.Account{LastUsedAt: stamp(now.Add(-8 * time.Hour))},
			expect: true,
		},
		{
			name:   "缺 reset_after 时退回创建时间",
			item:   repository.Account{CreatedAt: now.Add(-48 * time.Hour).Format(time.RFC3339)},
			expect: true,
		},
		{
			name: "已确认没有生图权益的账号按天复查",
			item: repository.Account{
				LastError:   new(quotaUnavailableMessage),
				LastCheckAt: stamp(now.Add(-7 * time.Hour)),
			},
			expect: false,
		},
		{
			name: "已确认没有生图权益的账号超过一天后复查",
			item: repository.Account{
				LastError:   new(quotaUnavailableMessage),
				LastCheckAt: stamp(now.Add(-25 * time.Hour)),
			},
			expect: true,
		},
		{
			name:   "reset_after 无法解析时走兜底",
			item:   repository.Account{ResetAfter: new("not-a-time"), LastCheckAt: stamp(now.Add(-8 * time.Hour))},
			expect: true,
		},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			if got := quotaCheckDue(item.item, now); got != item.expect {
				t.Fatalf("quotaCheckDue = %v, want %v (%#v)", got, item.expect, item.item)
			}
		})
	}
}
