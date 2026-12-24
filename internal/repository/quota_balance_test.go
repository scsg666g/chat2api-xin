package repository

import (
	"path/filepath"
	"testing"
	"time"
)

func TestBalanceParallelLeasesAndRecheckAfterRestart(t *testing.T) {
	ctx := t.Context()
	dsn := "sqlite:///" + filepath.Join(t.TempDir(), "balance.db")
	repo, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if repo != nil {
			repo.Close()
		}
	}()
	email := "balance@test"
	if _, _, err = repo.SaveAccounts(ctx, []Account{{Email: &email, AccessToken: "test", Quota: 120, Remaining: 120}}); err != nil {
		t.Fatal(err)
	}
	original, err := repo.AccountByEmail(ctx, email)
	if err != nil || original.FreshQuota(time.Now()) {
		t.Fatal("old cached balance should not be trusted")
	}
	if err = repo.RecordQuotaReading(ctx, original, QuotaReading{Known: true, Remaining: 7}); err != nil {
		t.Fatal(err)
	}
	var leases []ImageLease
	for range 3 {
		lease, ok, err := repo.AcquireImageAccount(ctx, ImageSelectFilter{}, 3)
		if err != nil || !ok {
			t.Fatal("failed to acquire parallel leases")
		}
		leases = append(leases, lease)
	}
	done := make(chan error, 2)
	for _, lease := range leases[:2] {
		go func() {
			_, err := repo.FinishImageLease(ctx, lease, ImageOutcome{Kind: ImageOutcomeSuccess})
			done <- err
		}()
	}
	for range 2 {
		if err = <-done; err != nil {
			t.Fatal(err)
		}
	}
	due := time.Now().Add(2 * time.Minute)
	if items, err := repo.DueQuotaChecks(ctx, due, 4); err != nil || len(items) != 0 {
		t.Fatal("inflight account was probed")
	}
	if _, err = repo.FinishImageLease(ctx, leases[2], ImageOutcome{Kind: ImageOutcomeFail, Generated: true}); err != nil {
		t.Fatal(err)
	}
	if err = repo.Close(); err != nil {
		t.Fatal(err)
	}
	repo, err = Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	items, err := repo.DueQuotaChecks(ctx, due, 4)
	if err != nil || len(items) != 1 {
		t.Fatalf("missing coalesced check after restart: %v", err)
	}
	a := items[0]
	if a.Remaining != 4 || a.QuotaSpent != 3 || a.Success != 2 || a.UndeliveredCount != 1 || a.ImageInflight != 0 {
		t.Fatal("lost concurrent debits")
	}
	if again, err := repo.DueQuotaChecks(ctx, due, 4); err != nil || len(again) != 0 {
		t.Fatal("duplicate reservation")
	}
	if _, err = repo.UpdateAccount(ctx, email, map[string]any{"remaining": 9, "quota": 9}); err != nil {
		t.Fatal(err)
	}
	if err = repo.RecordQuotaReading(ctx, a, QuotaReading{Known: true, Remaining: 4}); err != nil {
		t.Fatal(err)
	}
	latest, err := repo.AccountByEmail(ctx, email)
	if err != nil || latest.Remaining != 9 || latest.QuotaCheckedAt != 0 {
		t.Fatal("stale check overrode manual edit")
	}
}
