package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
	chatgpt "github.com/basketikun/chatgpt2api/internal/upstream"
)

const codexClientID = "app_EMoamEEZ73f0CkXaXp7hrann"

// quotaUnavailableMessage 记录在 last_error 里，标识上游已不再返回 image_gen 权益的账号。
const quotaUnavailableMessage = "image_gen 权益不可用"

// refreshSafetyWindow 是没有任何到期线索时的兜底刷新周期：
// 断网、上游长期 5xx、或历史数据缺 reset_after 时靠它把账号重新拉回来。
const refreshSafetyWindow = 6 * time.Hour

// refreshDueMargin 让 reset_after 略早于实际到期就刷新，避免边界上的秒级抖动。
const refreshDueMargin = 5 * time.Minute

// refreshEntitlementWindow 是已确认没有生图权益账号的复查周期。
const refreshEntitlementWindow = 24 * time.Hour

type AccountService struct {
	repo        *repository.Repository
	proxy       *ProxyService
	imageHealth imageHealth
}

func NewAccountService(repo *repository.Repository, proxy *ProxyService) *AccountService {
	return &AccountService{repo: repo, proxy: proxy}
}

func (s *AccountService) List(ctx context.Context, page int, pageSize int, query string, accountType string, status string) ([]repository.Account, int64, []string, error) {
	return s.repo.AccountPage(ctx, page, pageSize, query, accountType, status)
}

func (s *AccountService) Add(ctx context.Context, items []repository.Account) (int, int, int, []map[string]string, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	deduped := make(map[string]repository.Account, len(items))
	for _, item := range items {
		if err := applyTokenClaims(&item); err != nil {
			return 0, 0, 0, nil, err
		}
		current, err := s.repo.AccountByEmail(ctx, *item.Email)
		if err == nil {
			item = mergeImportedAccount(current, item)
		} else if !errors.Is(err, repository.ErrNotFound) {
			return 0, 0, 0, nil, err
		}
		if item.CreatedAt == "" {
			item.CreatedAt = now
		}
		if item.Status == "" {
			item.Status = "正常"
		}
		if item.Type == "" {
			item.Type = "free"
		}
		deduped[*item.Email] = item
	}
	items = items[:0]
	for _, item := range deduped {
		items = append(items, item)
	}
	added, skipped, err := s.repo.SaveAccounts(ctx, items)
	if err != nil {
		return 0, 0, 0, nil, err
	}
	refreshed, refreshErrors := s.Refresh(ctx, itemTokens(items))
	return added, skipped, refreshed, refreshErrors, nil
}

func (s *AccountService) Delete(ctx context.Context, tokens []string) (int64, error) {
	emails := make([]string, 0, len(tokens))
	for _, token := range tokens {
		emails = append(emails, tokenEmail(token))
	}
	return s.repo.DeleteAccounts(ctx, emails)
}

func (s *AccountService) DeleteAbnormal(ctx context.Context) (int64, error) {
	return s.repo.DeleteAbnormalAccounts(ctx)
}

func (s *AccountService) Update(ctx context.Context, token string, values map[string]any) (repository.Account, error) {
	return s.repo.UpdateAccount(ctx, tokenEmail(token), values)
}

func (s *AccountService) Summary(ctx context.Context) (map[string]int64, error) {
	result, err := s.repo.AccountSummary(ctx)
	if err != nil {
		return nil, err
	}
	return result, nil
}
func (s *AccountService) Account(ctx context.Context, token string) (repository.Account, error) {
	return s.repo.AccountByEmail(ctx, tokenEmail(token))
}

func (s *AccountService) MarkTextUsed(ctx context.Context, token string) error {
	err := s.repo.TouchAccount(ctx, tokenEmail(token), time.Now().UTC().Format(time.RFC3339))
	if errors.Is(err, repository.ErrNotFound) {
		return nil
	}
	return err
}

func (s *AccountService) TextTokenForModel(ctx context.Context, excluded map[string]bool, accountTypes map[string]bool, model string) (string, error) {
	var types []string
	if accountTypes != nil {
		types = make([]string, 0, len(accountTypes))
		for accountType, allowed := range accountTypes {
			if allowed {
				types = append(types, accountType)
			}
		}
	}
	emails := make([]string, 0, len(excluded))
	for token := range excluded {
		emails = append(emails, tokenEmail(token))
	}
	item, err := s.repo.NextTextAccount(ctx, types, emails)
	if errors.Is(err, repository.ErrNotFound) {
		return "", fmt.Errorf("model %q is not available to any active account", model)
	}
	if err != nil {
		return "", err
	}
	return s.refreshToken(ctx, item, false)
}

func (s *AccountService) RefreshToken(ctx context.Context, token string, force bool) (string, error) {
	item, err := s.repo.AccountByEmail(ctx, tokenEmail(token))
	if err != nil {
		return "", err
	}
	return s.refreshToken(ctx, item, force)
}

func (s *AccountService) RefreshQuota(ctx context.Context, token string) (repository.Account, error) {
	return s.remoteInfo(ctx, token)
}

func (s *AccountService) RecordTextError(ctx context.Context, token string, err error) {
	s.recordRefreshError(ctx, token, err.Error())
}

func (s *AccountService) ImageToken(ctx context.Context, routes []string, plans []string, hasReferenceImages bool, attempted map[string]bool) (string, error) {
	return s.imageToken(ctx, routes, plans, hasReferenceImages, attempted, &selectionTrace{})
}

const imageCandidateLimit = 20

// Both passes use the normal atomic claim, including route, plan, quota,
// upload cooldown and concurrency checks. Never hold the health lock over I/O.
func (s *AccountService) acquireImageCandidate(ctx context.Context, routes, plans []string, refs bool, preferred, eligible map[string]bool) (repository.Account, bool, error) {
	concurrency := max(1, s.proxy.config.Image.AccountConcurrency)
	account, ok, err := s.repo.AcquireImageAccount(ctx, routes, plans, concurrency, preferred, refs)
	if err == nil && !ok && len(preferred) > len(eligible) {
		return s.repo.AcquireImageAccount(ctx, routes, plans, concurrency, eligible, refs)
	}
	return account, ok, err
}

func (s *AccountService) imageToken(ctx context.Context, routes []string, plans []string, hasReferenceImages bool, attempted map[string]bool, trace *selectionTrace) (string, error) {
	for attempts := 0; attempts < imageCandidateLimit; {
		trace.move(selectDB)
		preferred, eligible := s.imageHealth.exclusions(attempted, time.Now())
		selected, acquired, err := s.acquireImageCandidate(ctx, routes, plans, hasReferenceImages, preferred, eligible)
		if err != nil {
			return "", err
		}
		if !acquired {
			if trace != nil && trace.noWait {
				break
			}
			available, err := s.repo.ImageAccountAvailable(ctx, routes, plans, eligible, hasReferenceImages)
			if err != nil {
				return "", err
			}
			if !available {
				// A capability pause is not a quota error or a busy slot.
				if len(eligible) > len(attempted) {
					if cooled, err := s.repo.ImageAccountAvailable(ctx, routes, plans, attempted, hasReferenceImages); err != nil {
						return "", err
					} else if cooled {
						return "", &imageRecoveryBlocked{errImageUnavailable, "候选账号均处于生图能力冷却期"}
					}
				}
				break
			}
			trace.Busy++
			trace.move(selectWait)
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(time.Second):
				continue
			}
		}
		attempts++
		attempted[*selected.Email] = true
		trace.move(selectCheck)
		account, err := s.checkedInfo(ctx, selected.AccessToken, trace)
		trace.checked(ctx, account.Quota, err)
		if ctx.Err() != nil {
			s.repo.ReleaseImageAccountByID(context.WithoutCancel(ctx), selected.ID)
			return "", ctx.Err()
		}
		trace.move(selectDB)
		now := time.Now().Unix()
		uploadAvailable := !hasReferenceImages || account.ImageUploadBlockedUntil <= now || (account.IsCodex && slices.Contains(routes, "codex"))
		if err == nil && account.Status == "正常" && account.Quota > 0 && account.ImageQuotaBlockedUntil <= now && uploadAvailable &&
			(account.IsCodex || slices.Contains(routes, "web")) && (len(plans) == 0 || slices.Contains(plans, account.Type)) &&
			!s.imageHealth.cooling(*selected.Email) {
			return account.AccessToken, nil
		}
		s.repo.ReleaseImageAccountByID(context.WithoutCancel(ctx), selected.ID)
	}
	quotaRetryAt, err := s.repo.ImageQuotaRetryAt(ctx, routes, plans, hasReferenceImages)
	if err != nil {
		return "", err
	}
	if hasReferenceImages {
		uploadRetryAt, err := s.repo.ImageUploadRetryAt(ctx, routes, plans)
		if err != nil {
			return "", err
		}
		if !uploadRetryAt.IsZero() && (quotaRetryAt.IsZero() || uploadRetryAt.Before(quotaRetryAt)) {
			return "", newImageUploadRateLimitError(uploadRetryAt)
		}
	}
	message := "当前没有可用图片额度"
	if !quotaRetryAt.IsZero() {
		message += "，号池预计最早 " + quotaRetryAt.In(imageQuotaClockZone).Format("2006-01-02 15:04:05") + "（北京时间）后可重试"
	}
	return "", &ImageError{Err: errors.New(message), Status: http.StatusTooManyRequests, Type: "insufficient_quota", Code: "insufficient_quota", RetryAt: quotaRetryAt}
}

func (s *AccountService) ReleaseImageToken(ctx context.Context, token string, success bool) {
	s.repo.ReleaseImageAccount(ctx, tokenEmail(token), success, time.Now().UTC().Format(time.RFC3339))
}

func (s *AccountService) Refresh(ctx context.Context, tokens []string) (int, []map[string]string) {
	refreshed, failures := 0, []map[string]string{}
	var mu sync.Mutex
	var wait sync.WaitGroup
	// 实测上游对额度查询无额外限速：32 并发全量 2k 账号仅 23s，96 并发仍全 200。
	// 16 并发在保持温和请求量的同时把单轮全量刷新从 5 分钟压到 40 秒级。
	slots := make(chan struct{}, 16)
	for _, token := range tokens {
		slots <- struct{}{}
		wait.Add(1)
		go func(token string) {
			defer wait.Done()
			defer func() { <-slots }()
			item, err := s.remoteInfo(ctx, token)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failures = append(failures, map[string]string{"token": tokenID(token), "error": err.Error()})
			} else if item.AccessToken != "" {
				refreshed++
			}
		}(token)
	}
	wait.Wait()
	return refreshed, failures
}

func (s *AccountService) RefreshAll(ctx context.Context) (int, []map[string]string, error) {
	items, err := s.repo.Accounts(ctx)
	if err != nil {
		return 0, nil, err
	}
	refreshed, failures := s.Refresh(ctx, itemTokens(items))
	return refreshed, failures, nil
}

func (s *AccountService) RefreshScheduled(ctx context.Context) error {
	items, err := s.repo.Accounts(ctx)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	due, expiring := dueQuotaTokens(items, now)
	var keepalive []repository.Account
	for _, item := range items {
		if item.RefreshToken != "" && item.Status != "禁用" && refreshKeepaliveDue(item, now) {
			keepalive = append(keepalive, item)
		}
	}
	if len(due) > 0 {
		s.Refresh(ctx, due)
	}
	sort.Slice(keepalive, func(i int, j int) bool {
		return refreshKeepaliveAnchor(keepalive[i]).Before(refreshKeepaliveAnchor(keepalive[j]))
	})
	count := 0
	for _, item := range keepalive {
		if count == 3 {
			break
		}
		if expiring[item.AccessToken] {
			continue
		}
		s.refreshToken(ctx, item, true)
		count++
	}
	return nil
}

// dueQuotaTokens 挑出本轮需要查额度的账号，并给出令牌即将过期的账号集合。
func dueQuotaTokens(items []repository.Account, now time.Time) ([]string, map[string]bool) {
	due, expiring := []string{}, map[string]bool{}
	for _, item := range items {
		if item.Status != "正常" && item.Status != "限流" {
			continue
		}
		if quotaCheckDue(item, now) {
			due = append(due, item.AccessToken)
		}
		if tokenNeedsRefresh(item.AccessToken) && item.RefreshToken != "" {
			expiring[item.AccessToken] = true
		}
	}
	return due, expiring
}

func (s *AccountService) refreshToken(ctx context.Context, item repository.Account, force bool) (string, error) {
	current, err := s.repo.AccountByEmail(ctx, *item.Email)
	if err != nil {
		return item.AccessToken, nil
	}
	item = current
	claims := tokenClaims(item.AccessToken)
	expiry, _ := claims["exp"].(float64)
	if item.RefreshToken == "" || !force && (expiry == 0 || time.Until(time.Unix(int64(expiry), 0)) > 24*time.Hour) {
		return item.AccessToken, nil
	}
	clientID, _ := claims["client_id"].(string)
	if clientID == "" {
		s.recordRefreshError(ctx, item.AccessToken, "refresh token failed: missing client_id")
		return item.AccessToken, nil
	}
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {item.RefreshToken}, "client_id": {clientID}}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, openAIAuthBase+"/oauth/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", openAIUserAgent)
	response, err := s.proxy.Client(item.Proxy, false, false).Do(req)
	if err != nil {
		s.recordRefreshError(ctx, item.AccessToken, err.Error())
		return item.AccessToken, nil
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		s.recordRefreshError(ctx, item.AccessToken, err.Error())
		return item.AccessToken, nil
	}
	result := map[string]any{}
	json.Unmarshal(body, &result)
	newToken, _ := result["access_token"].(string)
	if response.StatusCode != http.StatusOK || newToken == "" {
		detail, _ := result["error_description"].(string)
		if detail == "" {
			detail, _ = result["error"].(string)
		}
		if detail == "" {
			detail, _ = result["message"].(string)
		}
		if detail == "" {
			detail = string(body)
		}
		if len(detail) > 300 {
			detail = detail[:300]
		}
		s.recordRefreshError(ctx, item.AccessToken, fmt.Sprintf("oauth_refresh_http_%d: %s", response.StatusCode, detail))
		return item.AccessToken, nil
	}
	updated := item
	updated.AccessToken = newToken
	if value, _ := result["refresh_token"].(string); value != "" {
		updated.RefreshToken = value
	}
	if value, _ := result["id_token"].(string); value != "" {
		updated.IDToken = value
	}
	updated.LastRefreshAt = new(time.Now().UTC().Format(time.RFC3339))
	updated.LastError = nil
	if _, err := s.repo.ReplaceAccountToken(ctx, *item.Email, updated); err != nil {
		s.recordRefreshError(ctx, item.AccessToken, err.Error())
		return item.AccessToken, err
	}
	return newToken, nil
}

func (s *AccountService) remoteInfo(ctx context.Context, token string) (repository.Account, error) {
	return s.checkedInfo(ctx, token, nil)
}

func (s *AccountService) checkedInfo(ctx context.Context, token string, trace *selectionTrace) (repository.Account, error) {
	email := tokenEmail(token)
	item, err := s.repo.AccountByEmail(ctx, email)
	if err != nil {
		return repository.Account{}, err
	}
	active, _ := s.refreshToken(ctx, item, false)
	item, err = s.repo.AccountByEmail(ctx, email)
	if err != nil {
		return repository.Account{}, err
	}
	queryQuota := func(token string) (int, string, error) {
		trace.move(selectQuota)
		defer trace.move(selectCheck)
		return chatgpt.NewOpenAIBackendAPI(token, item.Proxy, s.proxy, s.proxy.config).WithAccountID(item.AccountID).QuotaInfo(ctx)
	}
	remaining, resetAfter, err := queryQuota(active)
	if err != nil && invalidTokenError(err) {
		refreshed, _ := s.refreshToken(ctx, item, true)
		if refreshed != active {
			item, err = s.repo.AccountByEmail(ctx, email)
			if err != nil {
				return repository.Account{}, err
			}
			remaining, resetAfter, err = queryQuota(refreshed)
			active = refreshed
		}
	}
	if err != nil {
		// 上游有额度条目但没有 image_gen：账号已不具备生图权益，刷再多次也刷不出额度。
		// 状态保持「限流」（不落到「禁用」，以免连带影响文本线路），
		// 只把额度清零并打上标记，由 quotaCheckDue 用更长的兜底周期降低复查频率。
		if errors.Is(err, chatgpt.ErrQuotaUnavailable) {
			settled, updateErr := s.repo.UpdateAccount(ctx, email, map[string]any{
				"status": "限流", "quota": 0, "remaining": 0, "reset_after": nil,
				"last_error": quotaUnavailableMessage, "last_check_at": time.Now().UTC().Format(time.RFC3339),
			})
			if updateErr != nil {
				return repository.Account{}, updateErr
			}
			return settled, nil
		}
		if invalidTokenError(err) {
			s.recordRefreshError(ctx, active, err.Error())
			s.RemoveInvalid(ctx, active)
		}
		return repository.Account{}, err
	}
	item.Quota, item.Remaining, item.ResetAfter = remaining, remaining, new(resetAfter)
	if remaining == 0 {
		item.Status = "限流"
	} else {
		item.Status = "正常"
	}
	item.LastError = nil
	return s.repo.UpdateAccount(ctx, email, map[string]any{
		"quota": item.Quota, "remaining": item.Remaining, "reset_after": item.ResetAfter,
		"status": item.Status, "last_error": nil, "last_check_at": time.Now().UTC().Format(time.RFC3339),
	})
}

func itemTokens(items []repository.Account) []string {
	result := make([]string, 0, len(items))
	for _, item := range items {
		result = append(result, item.AccessToken)
	}
	return result
}
func tokenClaims(token string) map[string]any {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return map[string]any{}
	}
	data, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return map[string]any{}
	}
	result := map[string]any{}
	json.Unmarshal(data, &result)
	return result
}
func tokenEmail(token string) string {
	profile, _ := tokenClaims(token)["https://api.openai.com/profile"].(map[string]any)
	email, _ := profile["email"].(string)
	return email
}
func tokenID(token string) string {
	if len(token) < 12 {
		return "token"
	}
	return token[:6] + "..." + token[len(token)-4:]
}
func (s *AccountService) recordRefreshError(ctx context.Context, token string, message string) {
	s.repo.UpdateAccount(ctx, tokenEmail(token), map[string]any{"last_error": message})
}

func (s *AccountService) RemoveInvalid(ctx context.Context, token string) {
	if s.proxy.config.Account.AutoRemoveInvalid {
		s.Delete(ctx, []string{token})
		return
	}
	s.repo.UpdateAccount(ctx, tokenEmail(token), map[string]any{"status": "异常", "quota": 0})
}

func invalidTokenError(err error) bool {
	if err == nil {
		return false
	}
	var upstreamError *chatgpt.UpstreamHTTPError
	return errors.Is(err, chatgpt.ErrTokenInvalidated) || errors.As(err, &upstreamError) && upstreamError.StatusCode == http.StatusUnauthorized
}

func tokenNeedsRefresh(token string) bool {
	expiry, _ := tokenClaims(token)["exp"].(float64)
	return expiry > 0 && time.Until(time.Unix(int64(expiry), 0)) <= 24*time.Hour
}

// quotaCheckDue 判断账号是否需要在本轮向上游查一次额度。
//
// 上游的 reset_after 是额度的下一次恢复时间：满额时返回「检查时刻 + 24h」，
// 部分可用时返回该账号固定的每日重置点。它只在额度真的恢复后才落后于当前时间，
// 因此可以当到期信号，把整池刷新从每小时 N 次降到只刷真正到期的账号。
//
// 没有任何到期线索时（历史数据缺 reset_after、上游一直不给出该条目），
// 按 refreshSafetyWindow 兜底，避免账号被永久跳过。
func quotaCheckDue(item repository.Account, now time.Time) bool {
	if item.ResetAfter != nil && *item.ResetAfter != "" {
		if resetAt, err := accountTime(*item.ResetAfter); err == nil && !resetAt.After(now.Add(refreshDueMargin)) {
			return true
		}
	}
	// 兜底复查：超过窗口没查过就查一次，用来纠正本地上报额度与上游的偏差
	// （账号可能被别处消耗，或上游长时间不给 reset_after）。
	window := refreshSafetyWindow
	if item.LastError != nil && *item.LastError == quotaUnavailableMessage {
		// 已经确认没有生图权益的账号按天复查即可，权益恢复后下一轮就会重新纳入。
		window = refreshEntitlementWindow
	}
	return !quotaCheckAnchor(item).After(now.Add(-window))
}

// quotaCheckAnchor 取「上次已知被检查过」的近似时间：
// 显式检查时间优先，其次最后使用时间，最后用创建时间兜底。
// 只有 reset_after 缺失或不合法时才会走到这里。
func quotaCheckAnchor(item repository.Account) time.Time {
	for _, value := range []*string{item.LastCheckAt, item.LastUsedAt} {
		if value == nil || *value == "" {
			continue
		}
		if parsed, err := accountTime(*value); err == nil {
			return parsed
		}
	}
	if parsed, err := accountTime(item.CreatedAt); err == nil {
		return parsed
	}
	return time.Time{}
}

func refreshKeepaliveAnchor(item repository.Account) time.Time {
	if item.LastRefreshAt != nil {
		if parsed, err := accountTime(*item.LastRefreshAt); err == nil {
			return parsed
		}
	}
	issued, _ := tokenClaims(item.AccessToken)["iat"].(float64)
	if issued > 0 {
		return time.Unix(int64(issued), 0)
	}
	if parsed, err := accountTime(item.CreatedAt); err == nil {
		return parsed
	}
	return time.Time{}
}

func accountTime(value string) (time.Time, error) {
	if parsed, err := time.Parse(time.RFC3339, value); err == nil {
		return parsed, nil
	}
	return time.Parse("2006-01-02 15:04:05", value)
}

func refreshKeepaliveDue(item repository.Account, now time.Time) bool {
	anchor := refreshKeepaliveAnchor(item)
	return anchor.IsZero() || !anchor.Add(3*24*time.Hour).After(now)
}

func mergeImportedAccount(current repository.Account, incoming repository.Account) repository.Account {
	if incoming.RefreshToken == "" {
		incoming.RefreshToken = current.RefreshToken
	}
	if incoming.IDToken == "" {
		incoming.IDToken = current.IDToken
	}
	if incoming.Email == nil {
		incoming.Email = current.Email
	}
	if incoming.UserID == nil {
		incoming.UserID = current.UserID
	}
	if incoming.AccountID == "" {
		incoming.AccountID = current.AccountID
	}
	if incoming.Type == "" {
		incoming.Type = current.Type
	}
	if incoming.Status == "" {
		incoming.Status = current.Status
	}
	if incoming.Quota == 0 {
		incoming.Quota = current.Quota
	}
	if incoming.Proxy == "" {
		incoming.Proxy = current.Proxy
	}
	if incoming.Remaining == 0 {
		incoming.Remaining = current.Remaining
	}
	if incoming.ResetAfter == nil {
		incoming.ResetAfter = current.ResetAfter
	}
	if incoming.Success == 0 {
		incoming.Success = current.Success
	}
	if incoming.Fail == 0 {
		incoming.Fail = current.Fail
	}
	if incoming.LastUsedAt == nil {
		incoming.LastUsedAt = current.LastUsedAt
	}
	if incoming.LastRefreshAt == nil {
		incoming.LastRefreshAt = current.LastRefreshAt
	}
	if incoming.LastCheckAt == nil {
		incoming.LastCheckAt = current.LastCheckAt
	}
	if incoming.LastError == nil {
		incoming.LastError = current.LastError
	}
	if incoming.CreatedAt == "" {
		incoming.CreatedAt = current.CreatedAt
	}
	incoming.ID = current.ID
	return incoming
}

func applyTokenClaims(item *repository.Account) error {
	parts := strings.Split(item.AccessToken, ".")
	if len(parts) != 3 {
		return errors.New("access_token 声明格式不正确")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return err
	}
	var claims map[string]any
	if json.Unmarshal(payload, &claims) != nil {
		return errors.New("access_token 声明解析失败")
	}
	item.IsCodex = claims["client_id"] == codexClientID
	auth, ok := claims["https://api.openai.com/auth"].(map[string]any)
	if !ok {
		return errors.New("access_token 缺少账号声明")
	}
	plan, _ := auth["chatgpt_plan_type"].(string)
	if plan == "" {
		plan = "free"
	}
	item.Type = strings.ToLower(plan)
	if auth != nil {
		if value, ok := auth["chatgpt_user_id"].(string); ok {
			item.UserID = &value
		}
		if value, ok := auth["chatgpt_account_id"].(string); ok {
			item.AccountID = value
		}
	}
	if profile, ok := claims["https://api.openai.com/profile"].(map[string]any); ok {
		if value, ok := profile["email"].(string); ok {
			item.Email = &value
		}
	}
	if item.Email == nil {
		return errors.New("access_token 缺少邮箱声明")
	}
	return nil
}
