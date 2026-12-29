package repository

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func openTestRepo(t *testing.T) *Repository {
	t.Helper()
	repo, err := Open("sqlite:///" + filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = repo.Close() })
	return repo
}

func TestSQLiteConcurrentSaveCounts(t *testing.T) {
	repo := openTestRepo(t)
	const writers = 8
	start := make(chan struct{})
	var inserted, updated atomic.Int32
	var wg sync.WaitGroup
	for range writers {
		wg.Go(func() {
			<-start
			email := "concurrent@example.invalid"
			a, u, err := repo.SaveAccounts(t.Context(), []Account{{Email: &email}})
			if err != nil {
				t.Error(err)
				return
			}
			inserted.Add(int32(a))
			updated.Add(int32(u))
		})
	}
	close(start)
	wg.Wait()
	if inserted.Load() != 1 || updated.Load() != writers-1 {
		t.Fatalf("inserted=%d updated=%d", inserted.Load(), updated.Load())
	}
}

func TestSQLiteSaveRollbackCounts(t *testing.T) {
	repo := openTestRepo(t)
	if err := repo.db.Exec("CREATE TRIGGER reject_second BEFORE INSERT ON accounts WHEN NEW.email = 'second@example.invalid' BEGIN SELECT RAISE(ABORT, 'test rollback'); END").Error; err != nil {
		t.Fatal(err)
	}
	first, second := "first@example.invalid", "second@example.invalid"
	a, u, err := repo.SaveAccounts(t.Context(), []Account{{Email: &first}, {Email: &second}})
	if err == nil || !strings.Contains(err.Error(), "test rollback") || a != 0 || u != 0 {
		t.Fatalf("inserted=%d updated=%d err=%v", a, u, err)
	}
	if _, err := repo.AccountByEmail(t.Context(), first); err != ErrNotFound {
		t.Fatalf("expected rollback, got %v", err)
	}
}

func TestImageAccountAvailableAndCooldownIsolation(t *testing.T) {
	repo := openTestRepo(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	email := "a@example.com"
	account := Account{AccessToken: "token", Email: &email, AccountID: "acc", Type: "free", Status: "正常", Quota: 0, Remaining: 0, CreatedAt: "2026-11-22T00:00:00Z"}
	if _, _, err := repo.SaveAccounts(ctx, []Account{account}); err != nil {
		t.Fatal(err)
	}
	saved, err := repo.AccountByEmail(ctx, email)
	if err != nil {
		t.Fatal(err)
	}

	// quota==0 不再阻塞账号可用性
	for _, test := range []struct {
		name   string
		filter ImageSelectFilter
		want   bool
	}{
		{"available even when legacy quota is 0", ImageSelectFilter{Routes: []string{"web"}, NowUnix: now.Unix()}, true},
		{"excluded by id", ImageSelectFilter{Routes: []string{"web"}, ExcludedIDs: []int64{saved.ID}, NowUnix: now.Unix()}, false},
		{"codex route needs codex account", ImageSelectFilter{Routes: []string{"codex"}, NowUnix: now.Unix()}, false},
		{"plan mismatch", ImageSelectFilter{Routes: []string{"web"}, Plans: []string{"plus"}, NowUnix: now.Unix()}, false},
	} {
		available, err := repo.ImageAccountAvailable(ctx, test.filter)
		if err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}
		if available != test.want {
			t.Errorf("%s: available = %v, want %v", test.name, available, test.want)
		}
	}

	// 上传冷却仅阻断带图生图（NeedUpload=true），绝不误伤纯文生图（NeedUpload=false）
	if _, err := repo.UpdateAccount(ctx, email, map[string]any{"upload_cooldown_until": now.Add(30 * time.Minute).Unix()}); err != nil {
		t.Fatal(err)
	}
	if ok, err := repo.ImageAccountAvailable(ctx, ImageSelectFilter{Routes: []string{"web"}, NeedUpload: true, NowUnix: now.Unix()}); err != nil || ok {
		t.Fatalf("upload cooldown should block edit: ok=%v err=%v", ok, err)
	}
	if ok, err := repo.ImageAccountAvailable(ctx, ImageSelectFilter{Routes: []string{"web"}, NeedUpload: false, NowUnix: now.Unix()}); err != nil || !ok {
		t.Fatalf("upload cooldown must NOT block text-to-image: ok=%v err=%v", ok, err)
	}

	// 生图冷却同时阻断文生图与图生图
	if _, err := repo.UpdateAccount(ctx, email, map[string]any{"image_cooldown_until": now.Add(20 * time.Minute).Unix()}); err != nil {
		t.Fatal(err)
	}
	if ok, err := repo.ImageAccountAvailable(ctx, ImageSelectFilter{Routes: []string{"web"}, NeedUpload: false, NowUnix: now.Unix()}); err != nil || ok {
		t.Fatalf("image cooldown should block all image generation: ok=%v err=%v", ok, err)
	}
}

// 验证 P0-2：并发兄弟 A 写入新冷却后，已在途的兄弟 B 晚 1 秒成功结算绝不能清掉 A 刚写入的冷却。
func TestInflightSuccessDoesNotClearNewerCooldown(t *testing.T) {
	repo := openTestRepo(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	email := "race@example.com"
	if _, _, err := repo.SaveAccounts(ctx, []Account{{AccessToken: "tok", Email: &email, Type: "plus", Status: "正常", CreatedAt: now.Format(time.RFC3339)}}); err != nil {
		t.Fatal(err)
	}

	filter := ImageSelectFilter{Routes: []string{"web"}, NeedUpload: true, NowUnix: now.Unix()}
	leaseA, ok, err := repo.AcquireImageAccount(ctx, filter, 3)
	if err != nil || !ok {
		t.Fatalf("leaseA: ok=%v err=%v", ok, err)
	}
	leaseB, ok, err := repo.AcquireImageAccount(ctx, filter, 3)
	if err != nil || !ok {
		t.Fatalf("leaseB: ok=%v err=%v", ok, err)
	}

	coolUntil := now.Add(35 * time.Minute).Unix()
	if _, err := repo.FinishImageLease(ctx, leaseA, ImageOutcome{
		Kind:          ImageOutcomeImageCooldown,
		CooldownUntil: coolUntil,
		Reason:        "生图额度不足",
		Now:           now.Add(2 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}

	// B 是冷却写入前就在途的健康请求，稍后成功完成
	afterB, err := repo.FinishImageLease(ctx, leaseB, ImageOutcome{
		Kind: ImageOutcomeSuccess,
		Now:  now.Add(5 * time.Second),
	})
	if err != nil {
		t.Fatal(err)
	}
	if afterB.ImageCooldownUntil != coolUntil {
		t.Fatalf("in-flight success wiped newer cooldown: got %d, want %d", afterB.ImageCooldownUntil, coolUntil)
	}
	if afterB.ImageInflight != 0 || afterB.UploadInflight != 0 || afterB.Success != 1 || afterB.Fail != 1 {
		t.Fatalf("unexpected counters: %+v", afterB)
	}
}

// 验证 P0-3：10 并发同时抢占刚过冷却期的账号时，严格仅放行 1 个单并发探活；探活成功后立刻恢复全并发。
func TestSingleSlotProbePreventsThunderingHerd(t *testing.T) {
	repo := openTestRepo(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)
	expired := now.Add(-10 * time.Second).Unix()
	email := "probe@example.com"
	if _, _, err := repo.SaveAccounts(ctx, []Account{{
		AccessToken: "tok", Email: &email, Type: "plus", Status: "正常", CreatedAt: now.Format(time.RFC3339),
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.UpdateAccount(ctx, email, map[string]any{"image_cooldown_until": expired, "image_cooldown_streak": 2}); err != nil {
		t.Fatal(err)
	}

	filter := ImageSelectFilter{Routes: []string{"web"}, NeedUpload: false, NowUnix: now.Unix()}
	if capVal, err := repo.ImageCapacity(ctx, filter, 4); err != nil || capVal != 1 {
		t.Fatalf("expired probe capacity = %d (err=%v), want 1", capVal, err)
	}

	var acquiredCount atomic.Int32
	var probeLease ImageLease
	var mu sync.Mutex
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			lease, ok, err := repo.AcquireImageAccount(ctx, filter, 4)
			if err != nil {
				t.Errorf("acquire err: %v", err)
				return
			}
			if ok {
				acquiredCount.Add(1)
				mu.Lock()
				probeLease = lease
				mu.Unlock()
			}
		}()
	}
	close(start)
	wg.Wait()

	if acquiredCount.Load() != 1 {
		t.Fatalf("expected strictly 1 probe lease, got %d", acquiredCount.Load())
	}
	if !probeLease.ImageProbing || probeLease.SnapImageCooldown != expired {
		t.Fatalf("unexpected probe lease: %+v", probeLease)
	}

	// 探活成功 -> 清零冷却与连败，立刻恢复 4 并发
	after, err := repo.FinishImageLease(ctx, probeLease, ImageOutcome{Kind: ImageOutcomeSuccess, Now: now.Add(2 * time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	if after.ImageCooldownUntil != 0 || after.ImageCooldownStreak != 0 {
		t.Fatalf("probe success did not clear cooldown: %+v", after)
	}
	if capVal, err := repo.ImageCapacity(ctx, filter, 4); err != nil || capVal != 4 {
		t.Fatalf("recovered capacity = %d (err=%v), want 4", capVal, err)
	}
}

// 验证上传探活不会被持续运行中的纯文生图饿死，且上传探活本身仍严格限制为单并发。
func TestUploadProbeNotStarvedByTextToImage(t *testing.T) {
	repo := openTestRepo(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	expiredUpload := now.Add(-5 * time.Second).Unix()
	email := "uploadprobe@example.com"
	if _, _, err := repo.SaveAccounts(ctx, []Account{{AccessToken: "tok", Email: &email, Type: "plus", Status: "正常", CreatedAt: now.Format(time.RFC3339)}}); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.UpdateAccount(ctx, email, map[string]any{"upload_cooldown_until": expiredUpload}); err != nil {
		t.Fatal(err)
	}

	// 纯文生图先占 1 个 image_inflight（upload_inflight 仍为 0）
	txtLease, ok, err := repo.AcquireImageAccount(ctx, ImageSelectFilter{Routes: []string{"web"}, NeedUpload: false, NowUnix: now.Unix()}, 3)
	if err != nil || !ok {
		t.Fatalf("text lease failed: ok=%v err=%v", ok, err)
	}
	defer repo.FinishImageLease(ctx, txtLease, ImageOutcome{Kind: ImageOutcomeReleaseOnly, Now: now})

	// 第 1 个图生图应当可以进入上传探活（不被文生图饿死）
	edit1, ok, err := repo.AcquireImageAccount(ctx, ImageSelectFilter{Routes: []string{"web"}, NeedUpload: true, NowUnix: now.Unix()}, 3)
	if err != nil || !ok || !edit1.UploadProbing {
		t.Fatalf("edit1 upload probe failed: ok=%v err=%v lease=%+v", ok, err, edit1)
	}
	// 第 2 个图生图必须被挡住（upload_inflight == 1）
	if _, ok2, err := repo.AcquireImageAccount(ctx, ImageSelectFilter{Routes: []string{"web"}, NeedUpload: true, NowUnix: now.Unix()}, 3); err != nil || ok2 {
		t.Fatalf("second upload probe should be blocked: ok=%v err=%v", ok2, err)
	}
	// 上传探活成功 -> 清零上传冷却
	after, err := repo.FinishImageLease(ctx, edit1, ImageOutcome{Kind: ImageOutcomeSuccess, Now: now.Add(time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	if after.UploadCooldownUntil != 0 {
		t.Fatalf("upload probe success should clear upload cooldown: %+v", after)
	}
}

func TestEarliestImageRecoveryAndLegacyMigration(t *testing.T) {
	repo := openTestRepo(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	e1, e2, e3 := "a1@example.com", "a2@example.com", "disabled@example.com"
	if _, _, err := repo.SaveAccounts(ctx, []Account{
		{AccessToken: "t1", Email: &e1, Type: "plus", Status: "正常", CreatedAt: now.Format(time.RFC3339)},
		{AccessToken: "t2", Email: &e2, Type: "plus", Status: "正常", CreatedAt: now.Format(time.RFC3339)},
		{AccessToken: "t3", Email: &e3, Type: "plus", Status: "禁用", CreatedAt: now.Format(time.RFC3339)},
	}); err != nil {
		t.Fatal(err)
	}
	// a1: image cool 10:30, upload cool 11:00 -> edit ready at 11:00 (3600s), text ready at 10:30 (1800s)
	// a2: image cool 10:45, upload cool 0     -> edit ready at 10:45 (2700s), text ready at 10:45 (2700s)
	_, _ = repo.UpdateAccount(ctx, e1, map[string]any{
		"image_cooldown_until":  now.Add(30 * time.Minute).Unix(),
		"upload_cooldown_until": now.Add(60 * time.Minute).Unix(),
	})
	_, _ = repo.UpdateAccount(ctx, e2, map[string]any{
		"image_cooldown_until": now.Add(45 * time.Minute).Unix(),
	})

	editWait, err := repo.EarliestImageRecovery(ctx, ImageSelectFilter{Routes: []string{"web"}, Plans: []string{"plus"}, NeedUpload: true, NowUnix: now.Unix()})
	if err != nil || editWait != 2700 {
		t.Fatalf("editWait = %d (err=%v), want 2700", editWait, err)
	}
	txtWait, err := repo.EarliestImageRecovery(ctx, ImageSelectFilter{Routes: []string{"web"}, Plans: []string{"plus"}, NeedUpload: false, NowUnix: now.Unix()})
	if err != nil || txtWait != 1800 {
		t.Fatalf("txtWait = %d (err=%v), want 1800", txtWait, err)
	}

	// 验证历史 status="限流" 迁移：恢复为 正常 + 探活哨兵 1 + quota=120，且不触碰 禁用 账号
	_, _ = repo.UpdateAccount(ctx, e1, map[string]any{"status": "限流", "quota": 0, "remaining": 0, "image_cooldown_until": 0})
	if err := repo.RecoverLegacyLimitedAccounts(ctx); err != nil {
		t.Fatal(err)
	}
	a1, _ := repo.AccountByEmail(ctx, e1)
	if a1.Status != "正常" || a1.ImageCooldownUntil != 1 || a1.Quota != 120 || a1.Remaining != 120 {
		t.Fatalf("legacy recovery mismatch: %+v", a1)
	}
	a3, _ := repo.AccountByEmail(ctx, e3)
	if a3.Status != "禁用" {
		t.Fatalf("disabled account must not be modified: %+v", a3)
	}
}

func TestLegacyAPIKeyPlanColumnStoresLongPlans(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy_keys.db")
	repo, err := Open("sqlite:///" + dbPath)
	if err != nil {
		t.Fatal(err)
	}
	// 模拟老库 schema（plan varchar(32)）后再重新 Open 迁移并写入 >32 字符的 5+ 项套餐
	if err := repo.db.Exec("DROP TABLE api_keys").Error; err != nil {
		t.Fatal(err)
	}
	if err := repo.db.Exec(`CREATE TABLE api_keys (
		id varchar(32) PRIMARY KEY,
		name varchar(255) NOT NULL,
		role varchar(16) NOT NULL,
		key varchar(255) NOT NULL,
		plan varchar(32) NOT NULL DEFAULT 'free',
		route varchar(32) NOT NULL DEFAULT 'web',
		enabled numeric NOT NULL,
		created_at datetime NOT NULL,
		last_used_at datetime
	)`).Error; err != nil {
		t.Fatal(err)
	}
	_ = repo.Close()

	reopened, err := Open("sqlite:///" + dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()

	ctx := context.Background()
	longPlan := "free,plus,team,pro,self_serve_business_prolite,edu"
	if len(longPlan) <= 32 {
		t.Fatalf("expected long plan > 32 chars, got %d", len(longPlan))
	}
	item := APIKey{
		ID:        "key1",
		Name:      "Long Plan Key",
		Role:      "user",
		Key:       "sk-long-plan",
		Plan:      longPlan,
		Route:     "web,codex",
		Enabled:   true,
		CreatedAt: time.Now().UTC(),
	}
	if err := reopened.SaveAPIKey(ctx, item); err != nil {
		t.Fatalf("SaveAPIKey failed: %v", err)
	}
	got, err := reopened.APIKeyByID(ctx, "key1")
	if err != nil {
		t.Fatalf("APIKeyByID failed: %v", err)
	}
	if got.Plan != longPlan {
		t.Fatalf("got plan = %q, want %q", got.Plan, longPlan)
	}
}

func TestTruncateReasonPreservesValidUTF8(t *testing.T) {
	cases := []struct {
		name      string
		input     string
		wantRunes int
	}{
		{
			name:      "long pure chinese truncated to 240 runes",
			input:     strings.Repeat("额", 300),
			wantRunes: 240,
		},
		{
			name:      "mixed ascii and chinese over 240 bytes but under 120 runes",
			input:     "a" + strings.Repeat("限", 100),
			wantRunes: 101,
		},
		{
			name:      "mixed ascii chinese and emoji over 240 runes",
			input:     "ab" + strings.Repeat("图🚀限", 100),
			wantRunes: 240,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := truncateReason(tc.input)
			if !utf8.ValidString(got) {
				t.Fatalf("truncateReason produced invalid UTF-8: %q", got)
			}
			if n := utf8.RuneCountInString(got); n != tc.wantRunes {
				t.Fatalf("rune count = %d, want %d", n, tc.wantRunes)
			}
		})
	}
}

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
		if _, err := repo.UpdateAccount(ctx, address, map[string]any{"image_cooldown_until": until.Unix()}); err != nil {
			t.Fatal(err)
		}
	}
	summary, err := repo.AccountSummary(ctx)
	if err != nil || summary["abnormal"] != 2 || summary["limited"] != 1 || summary["active"] != 1 {
		t.Fatalf("unexpected summary: %v, %v", summary, err)
	}
	if removed, err := repo.DeleteAbnormalAccounts(ctx); err != nil || removed != 2 {
		t.Fatalf("removed = %d, err = %v", removed, err)
	}
	summary, err = repo.AccountSummary(ctx)
	if err != nil || summary["total"] != 3 || summary["abnormal"] != 0 || summary["limited"] != 1 || summary["active"] != 1 || summary["disabled"] != 1 {
		t.Fatalf("unexpected summary after removal: %v, %v", summary, err)
	}
	if removed, err := repo.DeleteAbnormalAccounts(ctx); err != nil || removed != 0 {
		t.Fatalf("repeated removal = %d, err = %v", removed, err)
	}
}

func TestAccountSummaryDayAndLimits(t *testing.T) {
	repo := openTestRepo(t)
	now := time.Date(2026, 12, 28, 16, 0, 0, 0, time.UTC)
	day := ShanghaiDay(now)
	items := []Account{
		{DailyImageDate: day, DailyImageCount: 2, Remaining: 9, ImageCooldownUntil: now.Unix()},
		{DailyImageDate: day, DailyImageCount: 5, Remaining: 1},
		{DailyImageDate: "2026-12-28", DailyImageCount: 8, Remaining: -1},
		{UploadCooldownUntil: now.Unix() + 1, ImageInflight: 1, Remaining: 7},
		{ImageCooldownUntil: now.Unix() + 1, Remaining: 2},
		{Status: "禁用", DailyImageDate: day, DailyImageCount: 1, ImageInflight: 2},
		{Status: "限流", Remaining: 1},
	}
	if err := repo.db.Create(&items).Error; err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		limit                  int
		active, limited, quota int64
	}{{0, 3, 3, 10}, {5, 2, 4, 8}} {
		got, err := repo.AccountSummaryWithLimit(t.Context(), tc.limit, now)
		if err != nil || got["active"] != tc.active || got["limited"] != tc.limited || got["quota"] != tc.quota ||
			got["today_images"] != 8 || got["inflight"] != 3 || got["disabled"] != 1 || got["total"] != 7 {
			t.Fatalf("limit %d: %v %v", tc.limit, got, err)
		}
	}
}
