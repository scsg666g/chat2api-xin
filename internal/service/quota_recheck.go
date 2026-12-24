package service

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/upstream"
)

func readImageQuota(ctx context.Context, client *upstream.OpenAIBackendAPI) (repository.QuotaReading, error) {
	n, reset, err := client.QuotaInfo(ctx)
	if errors.Is(err, upstream.ErrQuotaUnknown) {
		return repository.QuotaReading{}, nil
	}
	return repository.QuotaReading{Known: err == nil, Remaining: n, ResetAfter: reset}, err
}

// Only query the balance. No OAuth exchange, account invalidation, plan
// changes, synthetic image generation or blocking on the submission path.
func (s *AccountService) recheckDueQuotas(ctx context.Context, now time.Time) {
	items, err := s.repo.DueQuotaChecks(ctx, now, 4)
	if err != nil {
		log.Printf("读取待复核额度失败: %T", err)
	}
	for _, item := range items {
		if ctx.Err() != nil {
			return
		}
		probe, cancel := context.WithTimeout(ctx, 4*time.Second)
		reading, err := readImageQuota(probe, s.newBackendAPI(item, item.AccessToken))
		cancel()
		if err == nil {
			err = s.repo.RecordQuotaReading(ctx, item, reading)
		}
		if err != nil && ctx.Err() == nil {
			log.Printf("后台额度复核失败 (account_id=%d): %T", item.ID, err)
		}
	}
}
