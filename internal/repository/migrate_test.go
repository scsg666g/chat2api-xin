package repository

import (
	"path/filepath"
	"testing"
)

// 升级老库时必须自动补上 last_check_at，否则到期调度会一直走兜底分支。
func TestOpenAddsLastCheckAtColumn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upgrade.db")
	repo, err := Open("sqlite:///" + path)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.db.Exec("ALTER TABLE accounts DROP COLUMN last_check_at").Error; err != nil {
		repo.Close()
		t.Skipf("驱动不支持 DROP COLUMN: %v", err)
	}
	repo.Close()

	reopened, err := Open("sqlite:///" + path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if !reopened.db.Migrator().HasColumn(&Account{}, "last_check_at") {
		t.Fatal("last_check_at 未被补齐")
	}
}
