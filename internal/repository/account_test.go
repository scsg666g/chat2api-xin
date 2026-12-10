package repository

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func TestAccountSummaryAndDeleteAbnormal(t *testing.T) {
	repo, err := Open("sqlite:///" + filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	ctx := context.Background()
	accounts := []Account{}
	for i, status := range []string{"正常", "限流", "异常", "禁用", "异常"} {
		email := fmt.Sprintf("%d@example.com", i)
		accounts = append(accounts, Account{Email: &email, AccessToken: email, Status: status})
	}
	if _, _, err := repo.SaveAccounts(ctx, accounts); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for address, until := range map[string]time.Time{
		"0@example.com": now.Add(time.Hour),
		"1@example.com": now.Add(-time.Hour),
	} {
		if _, err := repo.UpdateAccount(ctx, address, map[string]any{"image_quota_blocked_until": until.Unix()}); err != nil {
			t.Fatal(err)
		}
	}
	summary, err := repo.AccountSummary(ctx)
	if err != nil || summary["abnormal"] != 2 || summary["image_paused"] != 1 {
		t.Fatalf("unexpected summary: %v, %v", summary, err)
	}
	if removed, err := repo.DeleteAbnormalAccounts(ctx); err != nil || removed != 2 {
		t.Fatalf("removed = %d, err = %v", removed, err)
	}
	summary, err = repo.AccountSummary(ctx)
	if err != nil || summary["total"] != 3 || summary["abnormal"] != 0 || summary["image_paused"] != 1 || summary["limited"] != 1 || summary["disabled"] != 1 {
		t.Fatalf("unexpected summary after removal: %v, %v", summary, err)
	}
	if removed, err := repo.DeleteAbnormalAccounts(ctx); err != nil || removed != 0 {
		t.Fatalf("repeated removal = %d, err = %v", removed, err)
	}
}

func TestImageAccountAvailable(t *testing.T) {
	repo, err := Open("sqlite:///" + filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	ctx := context.Background()
	email := "a@example.com"
	account := Account{AccessToken: "token", Email: &email, AccountID: "acc", Type: "free", Status: "正常", Quota: 5, CreatedAt: "2026-11-22T00:00:00Z"}
	if _, _, err := repo.SaveAccounts(ctx, []Account{account}); err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name      string
		routes    []string
		plans     []string
		attempted map[string]bool
		want      bool
	}{
		{"available", []string{"web"}, nil, nil, true},
		{"attempted", []string{"web"}, nil, map[string]bool{email: true}, false},
		{"codex route needs codex account", []string{"codex"}, nil, nil, false},
		{"plan mismatch", []string{"web"}, []string{"plus"}, nil, false},
	} {
		available, err := repo.ImageAccountAvailable(ctx, test.routes, test.plans, test.attempted, false)
		if err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}
		if available != test.want {
			t.Errorf("%s: available = %v, want %v", test.name, available, test.want)
		}
	}

	if _, acquired, err := repo.AcquireImageAccount(ctx, []string{"web"}, nil, 3, map[string]bool{email: true}, false); err != nil || acquired {
		t.Fatalf("an already attempted account was selected: acquired = %v, err = %v", acquired, err)
	}
	current, err := repo.AccountByEmail(ctx, email)
	if err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(time.Hour)
	if err := repo.BlockImageQuota(ctx, current.ID, until); err != nil {
		t.Fatal(err)
	}
	if err := repo.BlockImageQuota(ctx, current.ID, until.Add(-30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := repo.SaveAccounts(ctx, []Account{account}); err != nil {
		t.Fatal(err)
	}
	current, err = repo.AccountByEmail(ctx, email)
	if err != nil || current.ImageQuotaBlockedUntil != until.Unix() {
		t.Fatalf("expected latest cooldown after account reimport: %v, %v", current.ImageQuotaBlockedUntil, err)
	}
	if available, err := repo.ImageAccountAvailable(ctx, []string{"web"}, nil, nil, false); err != nil || available {
		t.Fatalf("quota cooldown: available = %v, err = %v", available, err)
	}
	if _, acquired, err := repo.AcquireImageAccount(ctx, []string{"web"}, nil, 3, nil, false); err != nil || acquired {
		t.Fatalf("quota cooldown: acquired = %v, err = %v", acquired, err)
	}
	if _, err := repo.UpdateAccount(ctx, email, map[string]any{"image_quota_blocked_until": time.Now().Add(-time.Minute).Unix()}); err != nil {
		t.Fatal(err)
	}
	if available, err := repo.ImageAccountAvailable(ctx, []string{"web"}, nil, nil, false); err != nil || !available {
		t.Fatalf("expired cooldown: available = %v, err = %v", available, err)
	}
	if _, err := repo.UpdateAccount(ctx, email, map[string]any{"quota": 0}); err != nil {
		t.Fatal(err)
	}
	if available, err := repo.ImageAccountAvailable(ctx, []string{"web"}, nil, nil, false); err != nil || available {
		t.Fatalf("quota exhausted: available = %v, err = %v", available, err)
	}
}

func TestImageUploadCooldown(t *testing.T) {
	repo, err := Open("sqlite:///" + filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	ctx := context.Background()
	webEmail, codexEmail := "web@example.com", "codex@example.com"
	accounts := []Account{
		{Email: &webEmail, AccessToken: "web", Status: "正常", Quota: 5, Type: "free"},
		{Email: &codexEmail, AccessToken: "codex", Status: "正常", Quota: 5, Type: "plus", IsCodex: true},
	}
	if _, _, err := repo.SaveAccounts(ctx, accounts); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	for i, email := range []string{webEmail, codexEmail} {
		item, err := repo.AccountByEmail(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		if err := repo.BlockImageUpload(ctx, item.ID, until.Add(time.Duration(i)*time.Hour)); err != nil {
			t.Fatal(err)
		}
		if err := repo.BlockImageUpload(ctx, item.ID, until.Add(-time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := repo.SaveAccounts(ctx, accounts); err != nil {
		t.Fatal(err)
	}
	summary, err := repo.AccountSummary(ctx)
	if err != nil || summary["upload_paused"] != 2 || summary["image_paused"] != 0 || summary["active"] != 2 {
		t.Fatalf("summary = %v, err = %v", summary, err)
	}
	for _, test := range []struct {
		name          string
		routes        []string
		hasReferences bool
		wantEmail     string
	}{
		{"Web with references", []string{"web"}, true, ""},
		{"Web text-to-image", []string{"web"}, false, webEmail},
		{"Web and Codex with references", []string{"web", "codex"}, true, codexEmail},
		{"Codex with references", []string{"codex"}, true, codexEmail},
	} {
		t.Run(test.name, func(t *testing.T) {
			available, err := repo.ImageAccountAvailable(ctx, test.routes, nil, nil, test.hasReferences)
			if err != nil || available != (test.wantEmail != "") {
				t.Fatalf("available = %v, err = %v", available, err)
			}
			item, acquired, err := repo.AcquireImageAccount(ctx, test.routes, nil, 3, nil, test.hasReferences)
			if err != nil || acquired != available || acquired && *item.Email != test.wantEmail {
				t.Fatalf("acquired = %v, account email = %v, err = %v", acquired, item.Email, err)
			}
			if acquired {
				if err := repo.ReleaseImageAccountByID(ctx, item.ID); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
	retryAt, err := repo.ImageUploadRetryAt(ctx, []string{"web"}, nil)
	if err != nil || !retryAt.Equal(until) {
		t.Fatalf("retry = %v, err = %v, want %v", retryAt, err, until)
	}
	retryAt, err = repo.ImageUploadRetryAt(ctx, []string{"web", "codex"}, []string{"plus"})
	if err != nil || !retryAt.IsZero() {
		t.Fatalf("Codex route should avoid the Web cooldown: %v, %v", retryAt, err)
	}
	if _, err := repo.UpdateAccount(ctx, webEmail, map[string]any{"image_upload_blocked_until": time.Now().Add(-time.Minute).Unix()}); err != nil {
		t.Fatal(err)
	}
	if available, err := repo.ImageAccountAvailable(ctx, []string{"web"}, nil, nil, true); err != nil || !available {
		t.Fatalf("expired upload cooldown: available = %v, err = %v", available, err)
	}
}

func TestAccountSummaryUsesSchedulableImageQuota(t *testing.T) {
	repo, err := Open("sqlite:///" + filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()

	ctx := context.Background()
	tests := []struct {
		status                     string
		quota, remaining, inflight int
		imagePause, uploadPause    time.Duration
	}{
		{"正常", 7, 9, 2, 0, 0},
		{"正常", 5, 5, 1, -time.Hour, 0},
		{"正常", 25, 25, 0, time.Hour, 0},
		{"正常", 3, 3, 0, 0, time.Hour},
		{"正常", 0, 82, 0, 0, 0},
		{"限流", 0, 0, 1, time.Hour, time.Hour},
		{"禁用", 100, 100, 0, 0, 0},
		{"异常", 90, 90, 0, 0, 0},
	}
	now := time.Now()
	for i, row := range tests {
		email := fmt.Sprintf("metric%d@example.com", i)
		account := Account{Email: &email, AccessToken: email, Status: row.status, Quota: row.quota, Remaining: row.remaining}
		if _, _, err := repo.SaveAccounts(ctx, []Account{account}); err != nil {
			t.Fatal(err)
		}
		if _, err := repo.UpdateAccount(ctx, email, map[string]any{
			"image_inflight":             row.inflight,
			"image_quota_blocked_until":  now.Add(row.imagePause).Unix(),
			"image_upload_blocked_until": now.Add(row.uploadPause).Unix(),
		}); err != nil {
			t.Fatal(err)
		}
		// An import may carry a counter read before the scheduler changed it.
		account.ImageInflight = row.inflight + 3
		if _, _, err := repo.SaveAccounts(ctx, []Account{account}); err != nil {
			t.Fatal(err)
		}
	}

	summary, err := repo.AccountSummary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]int64{
		"total": 8, "active": 5, "limited": 1, "disabled": 1, "abnormal": 1,
		"image_available": 3, "image_available_quota": 15, "inflight": 4,
		"image_paused": 2, "upload_paused": 2, "quota": 124,
	} {
		if got := summary[key]; got != want {
			t.Errorf("%s = %d, want %d", key, got, want)
		}
	}
	for _, filter := range []string{"image_available", "image_paused", "upload_paused"} {
		items, total, _, err := repo.AccountPage(ctx, 1, 10, "", "", filter)
		if err != nil || total != summary[filter] {
			t.Fatalf("filter %s: total = %d, summary = %d, err = %v", filter, total, summary[filter], err)
		}
		if filter == "image_available" {
			var quota int64
			for _, item := range items {
				quota += int64(item.AvailableImageQuota(now.Unix()))
			}
			if quota != summary["image_available_quota"] {
				t.Fatalf("sum of listed quotas = %d, summary = %d", quota, summary["image_available_quota"])
			}
		}
	}
}
