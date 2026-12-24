package repository

import (
	"bytes"
	"log"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestSQLDiagnosticsDoNotInterpolateBoundValues(t *testing.T) {
	var buf bytes.Buffer
	l := sqlLogger(log.New(&buf, "", 0))
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: l})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	const private = "private-token@example.test"
	if err := db.Exec("INSERT INTO missing_accounts (access_token) VALUES (?)", private).Error; err == nil {
		t.Fatal("expected SQL failure")
	}
	if err := db.Session(&gorm.Session{Logger: l.LogMode(logger.Info)}).Exec("SELECT ?", private).Error; err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), private) || !strings.Contains(buf.String(), "VALUES (?)") || !strings.Contains(buf.String(), "SELECT ?") {
		t.Fatal("expected parameterized SQL for both errors and ordinary traces")
	}
}
