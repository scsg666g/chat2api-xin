package repository

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"gorm.io/gorm"
)

// 热点索引必须在启动时补齐，否则升级后第一次选号仍是全表扫描。
func TestOpenCreatesHotIndexes(t *testing.T) {
	repo, err := Open("sqlite:///" + filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()

	var names []string
	if err := repo.db.Raw("SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name = 'accounts'").Scan(&names).Error; err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"idx_accounts_image_pick": true, "idx_accounts_text_pick": true}
	for _, name := range names {
		delete(want, name)
	}
	if len(want) > 0 {
		t.Fatalf("missing indexes %v (have %v)", want, names)
	}
}

func TestSQLiteImageOrderPlan(t *testing.T) {
	repo, err := Open("sqlite:///" + filepath.Join(t.TempDir(), "order.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	query := imageCandidates(repo.db, ImageSelectFilter{NeedUpload: true, DailyLimit: 5})
	stmt := query.Session(&gorm.Session{DryRun: true}).Find(&[]Account{}).Statement
	var plan []struct{ Detail string }
	if err := repo.db.Raw("EXPLAIN QUERY PLAN "+stmt.SQL.String(), stmt.Vars...).Scan(&plan).Error; err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range plan {
		t.Log(row.Detail)
		if strings.Contains(row.Detail, "TEMP B-TREE") {
			t.Fatal("unexpected temporary sort", plan)
		}
		found = found || strings.Contains(row.Detail, "idx_accounts_image_order")
	}
	if !found {
		t.Fatal("image ordering index not used", plan)
	}
}

// 重复打开同一个库不能因为索引已存在而失败。
func TestOpenIsIdempotentForIndexes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	first, err := Open("sqlite:///" + path)
	if err != nil {
		t.Fatal(err)
	}
	first.Close()
	second, err := Open("sqlite:///" + path)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()

	ctx := context.Background()
	email := "pick@example.com"
	if _, _, err := second.SaveAccounts(ctx, []Account{{Email: &email, AccessToken: "token", Status: "正常", Quota: 3}}); err != nil {
		t.Fatal(err)
	}
	next, err := second.NextTextAccount(ctx, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if next.Email == nil || *next.Email != email {
		t.Fatalf("NextTextAccount = %#v", next)
	}
}
