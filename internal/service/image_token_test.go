package service

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
)

// 没有任何可用账号时应该立即返回额度错误，而不是每秒轮询直到客户端超时。
func TestImageTokenFailsFastWithoutAccounts(t *testing.T) {
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	accounts := NewAccountService(repo, NewProxyService(&config.Config{}))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	started := time.Now()
	if _, err := accounts.ImageToken(ctx, []string{"web"}, nil, false, map[string]bool{}); err == nil {
		t.Fatal("expected error without accounts")
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("ImageToken waited %s without accounts", elapsed)
	}
}

func TestImageTokenReportsUploadCooldown(t *testing.T) {
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	ctx := context.Background()
	email := "cooldown@example.com"
	if _, _, err := repo.SaveAccounts(ctx, []repository.Account{{Email: &email, AccessToken: "unused", Quota: 2}}); err != nil {
		t.Fatal(err)
	}
	item, err := repo.AccountByEmail(ctx, email)
	if err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(3 * time.Hour).Truncate(time.Second)
	if err := repo.BlockImageUpload(ctx, item.ID, until); err != nil {
		t.Fatal(err)
	}
	accounts := NewAccountService(repo, NewProxyService(&config.Config{}))
	_, err = accounts.ImageToken(ctx, []string{"web"}, nil, true, map[string]bool{})
	var imageErr *ImageError
	if !errors.As(err, &imageErr) || imageErr.Status != http.StatusTooManyRequests ||
		imageErr.Code != "image_upload_rate_limited" || !imageErr.RetryAt.Equal(until) {
		t.Fatalf("expected upload cooldown until %v, got %#v", until, err)
	}
	imagePause := until.Add(-time.Hour)
	if err := repo.BlockImageQuota(ctx, item.ID, imagePause); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		references bool
		want       time.Time
	}{
		{false, imagePause},
		{true, until},
	} {
		_, err := accounts.ImageToken(ctx, []string{"web"}, nil, test.references, map[string]bool{email: true})
		if !errors.As(err, &imageErr) || imageErr.Code != "insufficient_quota" || !imageErr.RetryAt.Equal(test.want) {
			t.Fatalf("references %v: expected earliest complete recovery %v, got %#v", test.references, test.want, err)
		}
		if imageRetryable(imageErr) {
			t.Fatal("pool cooldown should never retry immediately")
		}
	}
}
