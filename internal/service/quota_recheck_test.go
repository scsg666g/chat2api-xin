package service

import (
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
)

func TestQuotaChecksLearnOnlyFromIndependentDebits(t *testing.T) {
	n, calls := 5, 0
	s, token, _ := quotaFixture(t, func() string { calls++; return observeQuota(n, "") })
	ctx := t.Context()
	get := func() repository.Account {
		t.Helper()
		a, err := s.Account(ctx, token)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	settle := func(out repository.ImageOutcome) {
		t.Helper()
		lease, err := s.AcquireImageLease(ctx, []string{"web"}, nil, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		s.FinishImageLease(ctx, lease, out)
	}
	probe := func() {
		t.Helper()
		a := get()
		if a.QuotaDueAt == 0 {
			t.Fatal("missing selective check")
		}
		before := calls
		due := time.Unix(a.QuotaDueAt, 0)
		s.recheckDueQuotas(ctx, due.Add(-time.Second))
		if calls != before {
			t.Fatal("probed before due")
		}
		s.recheckDueQuotas(ctx, due)
		s.recheckDueQuotas(ctx, due)
		if calls != before+1 {
			t.Fatalf("expected one background request, got %d", calls-before)
		}
	}
	initial := get()
	if initial.Remaining != 5 || !initial.FreshQuota(time.Now()) || initial.TrustedQuota(time.Now()) {
		t.Fatal("invalid initial baseline")
	}
	settle(repository.ImageOutcome{Kind: repository.ImageOutcomeFail})
	if a := get(); a.Remaining != 5 || a.QuotaDueAt != 0 {
		t.Fatal("ordinary failure charged")
	}
	settle(repository.ImageOutcome{Kind: repository.ImageOutcomeSuccess})
	if err := s.repo.RecordQuotaReading(ctx, initial, repository.QuotaReading{Known: true, Remaining: 99}); err != nil {
		t.Fatal(err)
	}
	if a := get(); a.Remaining != 4 || a.QuotaSpent != 1 {
		t.Fatal("stale result overwrote consumption")
	}
	n = 4
	probe()
	if _, err := s.RefreshQuota(ctx, token); err != nil {
		t.Fatal(err)
	}
	if get().QuotaStreak != 1 {
		t.Fatal("repeated read counted as another consumption")
	}
	settle(repository.ImageOutcome{Kind: repository.ImageOutcomeFail, Generated: true})
	if a := get(); a.Remaining != 3 || a.Success != 1 || a.UndeliveredCount != 1 || a.TodayImageCount(time.Now()) != 1 {
		t.Fatal("undelivered generation must cost one, without inflating deliveries")
	}
	n = 3
	probe()
	trusted := get()
	if !trusted.TrustedQuota(time.Now()) || trusted.TrustedQuota(time.Now().Add(16*time.Minute)) {
		t.Fatal("trust requires a recent reading")
	}
	accounts, err := s.repo.QuotaAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	q := summarizeQuota(accounts, nil, 0, time.Now())
	if q.TrustedAccounts != 1 || q.TrustedRemaining != 3 || q.Combined == nil || *q.Combined != 3 || q.TodayUndelivered != 1 {
		t.Fatalf("bad verified estimate: %+v", q)
	}
	for range 3 {
		settle(repository.ImageOutcome{Kind: repository.ImageOutcomeSuccess})
	}
	if a := get(); a.Remaining != 0 || a.TrustedQuota(time.Now()) || a.Status != "正常" || a.ImageCooldownUntil != 0 {
		t.Fatal("local zero was treated as verified or blocked the account")
	}
	n = 0
	probe()
	if a := get(); !a.TrustedQuota(time.Now()) || a.Remaining != 0 {
		t.Fatal("confirmed zero not recorded")
	}
	n = 5
	if _, err := s.RefreshQuota(ctx, token); err != nil {
		t.Fatal(err)
	}
	if a := get(); a.Remaining != 5 || a.QuotaStreak != 0 {
		t.Fatal("refill must restart learning")
	}
}

func TestQuotaConstantMissingAndFailedChecks(t *testing.T) {
	body := observeQuota(120, "")
	s, token, _ := quotaFixture(t, func() string { return body })
	ctx := t.Context()
	refresh := func() repository.Account {
		t.Helper()
		a, err := s.RefreshQuota(ctx, token)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	for range 2 {
		lease, err := s.AcquireImageLease(ctx, []string{"web"}, nil, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		s.FinishImageLease(ctx, lease, repository.ImageOutcome{Kind: repository.ImageOutcomeSuccess})
		refresh()
	}
	a := refresh()
	if a.QuotaStreak != -2 || a.Remaining != 118 || a.Quota != 120 {
		t.Fatal("constant snapshot undid debits")
	}
	if q := summarizeQuota([]repository.Account{a}, nil, 0, time.Now()); q.Combined != nil || q.SuspectAccounts != 1 {
		t.Fatal("suspect balance used as capacity")
	}
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	body = observeQuota(0, reset.Format(time.RFC3339))
	if a = refresh(); a.QuotaCheckedAt == 0 || a.Remaining != 0 || a.Status != "正常" || a.QuotaDueAt != reset.Unix()+15 {
		t.Fatal("explicit zero lost")
	}
	for _, response := range []string{`{}`, `{"limits_progress":[{"feature_name":"image_gen"}]}`, observeQuota(-1, "")} {
		body = response
		if a = refresh(); a.QuotaCheckedAt != 0 || a.QuotaStreak != 0 || a.Status != "正常" {
			t.Fatal("unknown treated as zero")
		}
	}
	body = observeQuota(4, "")
	refresh()
	lease, err := s.AcquireImageLease(ctx, []string{"web"}, nil, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.FinishImageLease(ctx, lease, repository.ImageOutcome{Kind: repository.ImageOutcomeSuccess})
	body = "not-json"
	s.recheckDueQuotas(ctx, time.Now().Add(2*time.Minute))
	a, err = s.Account(ctx, token)
	if err != nil || a.Status != "正常" || a.Remaining != 3 || a.QuotaSpent != 1 || a.QuotaDueAt == 0 {
		t.Fatal("transient error changed balance or blocked account")
	}
}

func TestQuotaWebDownloadFailureDebitsExactlyOnce(t *testing.T) {
	ctx := t.Context()
	accounts, ai, _, tokens := setupMultiWebAI(t, map[string]string{"test@example.test": "no_download"})
	token := tokens["test@example.test"]
	if _, err := accounts.Update(ctx, token, map[string]any{"quota": 5}); err != nil {
		t.Fatal(err)
	}
	call := ai.logs.NewCallLog(ctx, Identity{ID: "test", Routes: []string{"web"}}, "/v1/images/generations", "gpt-image-2.6", "test", "p", time.Now())
	_, err := ai.Images(ctx, ImageRequest{Count: 1, Model: "gpt-image-2.6", Prompt: "draw"}, call)
	if err == nil {
		t.Fatal("expected download failure")
	}
	a, err := accounts.Account(ctx, token)
	if err != nil || a.ImageInflight != 0 || a.Success != 0 || a.Remaining != 4 || a.UndeliveredCount != 1 || a.QuotaSpent != 1 {
		t.Fatal("download failure must release lease and charge exactly one generation")
	}
}

func TestQuotaEstimateChoosesOneSource(t *testing.T) {
	now := time.Now()
	h := &repository.ImageHistory{Days: map[int64]map[string]int{}}
	var accounts []repository.Account
	for i := int64(1); i <= 5; i++ {
		h.Days[i] = map[string]int{"prior": 4}
		accounts = append(accounts, repository.Account{
			ID: i, Status: "正常", Type: "free", LastImageAt: now.Unix(),
			DailyImageCount: 1, DailyImageDate: repository.ShanghaiDay(now),
			QuotaScope: "free:", QuotaCheckedAt: now.Unix(), QuotaStreak: 2, Remaining: 10,
		})
	}
	accounts[1].QuotaStreak = -2
	accounts[2].QuotaCheckedAt = now.Add(-16 * time.Minute).Unix()
	accounts[3].QuotaScope = "old:"
	reset := now.Add(-time.Minute).Format(time.RFC3339)
	accounts[4].ResetAfter = &reset
	accounts[4].UndeliveredDay, accounts[4].UndeliveredCount = repository.ShanghaiDay(now), 1
	q := summarizeQuota(accounts, h, 6, now)
	// One trusted (capped at 5), three historical (3 each), one with a lost delivery (2).
	if q.TrustedAccounts != 1 || q.TrustedRemaining != 5 || q.Covered != 5 || q.Combined == nil || *q.Combined != 16 || q.SuspectAccounts != 1 || q.FreshAccounts != 2 {
		t.Fatalf("unexpected hybrid estimate %+v", q)
	}
}
