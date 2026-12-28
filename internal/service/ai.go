package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/protocol"
	"github.com/basketikun/chatgpt2api/internal/repository"
	chatgpt "github.com/basketikun/chatgpt2api/internal/upstream"
	"github.com/disintegration/imaging"
)

type AIService struct {
	accounts *AccountService
	catalog  *CatalogService
	images   *ImageService
	logs     *LogService
	proxy    *ProxyService
	config   *config.Config
	cacheMu  sync.Mutex
	cache    map[string]cachedProtocol
}
type cachedProtocol struct {
	Value     json.RawMessage
	ExpiresAt time.Time
}

type ImageRequest struct {
	Prompt         string
	Model          string
	Count          int
	Size           string
	Quality        string
	ResponseFormat string
	BaseURL        string
	Stream         bool
	HistoryID      *int64
	TurnID         *int64
	Images         [][]byte
	ImageNames     []string
	ImageMIMEs     []string
	Masks          [][]byte
	MaskNames      []string
	MaskMIMEs      []string
}
type ImageResult struct {
	Position      int
	B64           string
	URL           string
	RevisedPrompt string
}
type ImageError struct {
	accountID       int64
	originalAccount string
	accountSwitched bool
	preSubmitAuth   bool
	confirmedFour   string
	responseMode    string
	responseLimit   int
	batchSummary    string
	policyHint      string
	modelReply      bool
	inputHint       string // Only set by local validation, never from a remote response.
	Err             error
	Status          int
	Type            string
	Code            string
	Param           any
	RetryAt         time.Time // Internal account/pool cooldown, not a client Retry-After.
	ConversationID  string
	AccountEmail    string
	RetryAfter      int
}

func (e *ImageError) Error() string { return e.Err.Error() }

func NewAIService(accounts *AccountService, catalog *CatalogService, images *ImageService, logs *LogService, proxy *ProxyService, config *config.Config) *AIService {
	return &AIService{accounts: accounts, catalog: catalog, images: images, logs: logs, proxy: proxy, config: config, cache: map[string]cachedProtocol{}}
}

func (s *AIService) Text(ctx context.Context, modelName string, messages []map[string]any, effort string, search bool, delta func(string) error, callLog *CallLog) (string, error) {
	if modelName == "" {
		modelName = s.config.DefaultModel
	}
	callLog.Update(map[string]any{"model": modelName})
	backendModel := modelName
	if search {
		backendModel = s.config.DefaultModel
	}
	output := strings.Builder{}
	var err error
	accountTypes := map[string]bool(nil)
	if backendModel != "auto" {
		accountTypes, err = s.catalog.AccountTypesForModel(ctx, backendModel)
		if err != nil {
			callLog.Save("调用失败", "failed", map[string]any{"error": err.Error()})
			return "", err
		}
	}
	if plans := callLog.identity.Plans; len(plans) > 0 {
		allowed := map[string]bool{}
		for _, plan := range plans {
			allowed[plan] = accountTypes == nil || accountTypes[plan]
		}
		accountTypes = allowed
	}
	attempted, conversationID, email := map[string]bool{}, "", ""
	for {
		token, tokenErr := s.accounts.TextTokenForModel(ctx, attempted, accountTypes, backendModel)
		if tokenErr != nil {
			err = tokenErr
			break
		}
		attempted[token] = true
		account, accountErr := s.accounts.Account(ctx, token)
		if accountErr != nil {
			err = accountErr
			break
		}
		email = ""
		if account.Email != nil {
			email = *account.Email
		}
		callLog.Update(map[string]any{"account_email": email})
		callLog.Add("已选择上游账号", map[string]any{"account_email": email})
		client := chatgpt.NewOpenAIBackendAPI(token, account.Proxy, s.proxy, s.config).WithAccountID(account.AccountID)
		emitted := false
		callLog.Add("开始准备上游请求", map[string]any{"model": backendModel, "thinking_effort": effort, "search": search})
		raw, clean := "", ""
		conversationID, err = client.StartConversation(ctx, messages, backendModel, effort, nil, search, func(value string) error {
			emitted = true
			if search {
				raw += value
				next := protocol.CleanSearchText(raw)
				if !strings.HasPrefix(next, clean) {
					return nil
				}
				value = strings.TrimPrefix(next, clean)
				clean = next
				if value == "" {
					return nil
				}
			}
			output.WriteString(value)
			if delta != nil {
				return delta(value)
			}
			return nil
		})
		if err == nil {
			s.accounts.MarkTextUsed(ctx, token)
			if s.config.Account.RemoveConversation && conversationID != "" {
				client.DeleteConversation(context.Background(), conversationID)
			}
			break
		}
		s.accounts.RecordTextError(ctx, token, err)
		callLog.Add("上游调用失败", map[string]any{"error": err.Error(), "response_started": emitted})
		if emitted || !invalidTokenError(err) {
			break
		}
		refreshed, refreshErr := s.accounts.RefreshToken(ctx, token, true)
		if refreshErr == nil && refreshed != "" && refreshed != token && !attempted[refreshed] {
			continue
		}
		s.accounts.RemoveInvalid(ctx, token)
	}
	if err == nil {
		callLog.Update(map[string]any{"conversation_id": conversationID})
		callLog.Add("上游 SSE 已完成", map[string]any{"conversation_id": conversationID, "output_chars": output.Len()})
	}
	if err != nil {
		callLog.Save("调用失败", "failed", map[string]any{"error": err.Error(), "account_email": email, "conversation_id": conversationID})
	} else {
		callLog.Save("调用完成", "success", map[string]any{"account_email": email, "conversation_id": conversationID})
	}
	return output.String(), err
}

func (s *AIService) PrepareMessages(messages []map[string]any, imageMode bool) []map[string]any {
	prompt, cache := s.config.MessageSettings()
	// Image requests keep client-supplied messages, but use their own instruction at generation time.
	if !imageMode && strings.TrimSpace(prompt) != "" {
		messages = append([]map[string]any{{"role": "system", "content": prompt}}, messages...)
	}
	if !cache.NormalizeMessages {
		return messages
	}
	result := make([]map[string]any, 0, len(messages))
	previous := ""
	for _, message := range messages {
		if cache.DropAssistantHistory && message["role"] == "assistant" {
			continue
		}
		data, _ := json.Marshal(message)
		signature := string(data)
		if cache.DropAdjacentDuplicates && signature == previous {
			continue
		}
		result = append(result, message)
		previous = signature
	}
	return result
}

// ProtocolCacheKey 按接口协议分区缓存：/v1/chat/completions 与 /v1/responses
// 归一化后的 messages 可能完全相同，key 里必须带协议，否则会互相命中对方的响应格式。
func (s *AIService) ProtocolCacheKey(protocol string, body map[string]any, messages []map[string]any, stream bool) string {
	keys := []string{"frequency_penalty", "max_completion_tokens", "max_tokens", "metadata", "model", "presence_penalty", "reasoning_effort", "response_format", "seed", "stop", "stream_options", "temperature", "thinking_effort", "tool_choice", "tools", "top_p", "user", "reasoning"}
	payload := map[string]any{"protocol": protocol, "messages": messages, "stream": stream}
	for _, key := range keys {
		if value, ok := body[key]; ok {
			payload[key] = value
		}
	}
	data, _ := json.Marshal(payload)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (s *AIService) CachedProtocol(key string, stream bool, target any) bool {
	if !s.config.Cache.Enabled || s.config.Cache.TTLSeconds <= 0 || stream && !s.config.Cache.StreamCache {
		return false
	}
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	item, ok := s.cache[key]
	if !ok || time.Now().After(item.ExpiresAt) {
		delete(s.cache, key)
		return false
	}
	return json.Unmarshal(item.Value, target) == nil
}

func (s *AIService) StoreProtocol(key string, stream bool, value any) {
	if !s.config.Cache.Enabled || s.config.Cache.TTLSeconds <= 0 || stream && !s.config.Cache.StreamCache {
		return
	}
	data, err := json.Marshal(value)
	if err != nil {
		return
	}
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	now := time.Now()
	for current, item := range s.cache {
		if now.After(item.ExpiresAt) {
			delete(s.cache, current)
		}
	}
	for len(s.cache) >= max(1, s.config.Cache.MaxEntries) {
		oldest := ""
		for current, item := range s.cache {
			if oldest == "" || item.ExpiresAt.Before(s.cache[oldest].ExpiresAt) {
				oldest = current
			}
		}
		delete(s.cache, oldest)
	}
	s.cache[key] = cachedProtocol{Value: data, ExpiresAt: now.Add(time.Duration(s.config.Cache.TTLSeconds) * time.Second)}
}

type imageRetry struct {
	switches    int
	excludedIDs []int64
	polls       int
	number      int
	limit       int
	previous    *ImageError
}

func (retry *imageRetry) advance(ctx context.Context, err *ImageError, retryable bool) bool {
	if !retryable || retry.number >= retry.limit || ctx.Err() != nil {
		return false
	}
	retry.number++
	retry.previous = err
	return true
}

// generateImage selects one account and generates a single image.
func (s *AIService) generateImage(ctx context.Context, request ImageRequest, callLog *CallLog, index int, attempted map[string]bool, retry imageRetry, p imagePlan, left *int) (result ImageResult, again bool, failure *ImageError) {
	hasReferenceImages := len(request.Images) > 0
	selection := startSelection(callLog, index, retry.number+1)
	selection.noWait = recoveryReason(retry.previous) != ""
	lease, err := s.accounts.acquireImageLease(ctx, callLog.identity.Routes, callLog.identity.Plans, hasReferenceImages, retry.excludedIDs, attempted, selection)
	if err != nil {
		selection.finish(ctx, err)
		failure := newImageError(err)
		// An empty pool after an upload rejection is not a new generation failure.
		if failure.Code == "insufficient_quota" && retry.previous != nil && retry.previous.Code == "image_upload_rate_limited" {
			return ImageResult{}, false, retry.previous
		}
		if failure.Code == "no_authorized_image_account" {
			callLog.Add("无符合该密钥授权套餐/线路的可用账号", map[string]any{"position": index, "plans": callLog.identity.Plans, "routes": callLog.identity.Routes})
		}
		if selection.noWait && (failure.Status == http.StatusTooManyRequests || errors.Is(err, errImageUnavailable)) {
			// An unsuccessful search for a replacement is not a new generation.
			callLog.Add("图片重试已跳过", map[string]any{"position": index, "error_code": retry.previous.Code, "retry_stop": true, "retry_reason": "没有其他立即可用的账号"})
			return ImageResult{}, false, retry.previous
		}
		return ImageResult{}, false, failure
	}
	outcome := repository.ImageOutcome{Kind: repository.ImageOutcomeReleaseOnly}
	defer func() {
		outcome.Now = time.Now().UTC()
		s.accounts.FinishImageLease(context.Background(), lease, outcome)
		if failure != nil && failure != retry.previous {
			failure.accountID = lease.AccountID
			failure.originalAccount = lease.AccountIDHeader
		}
	}()
	// Selection can consume the entire retry window. Do not count a skipped
	// submission as an upstream attempt, an account failure or a quota charge.
	if failure := p.submissionError(ctx, retry); failure != nil {
		outcome.Kind = repository.ImageOutcomeReleaseOnly
		selection.finish(ctx, failure)
		callLog.Add("选中账号后停止提交", map[string]any{"position": index, "generation_round": retry.number + 1, "error_code": failure.Code})
		if selection.noWait && failure.Code == "insufficient_retry_budget" {
			return ImageResult{}, false, retry.previous
		}
		return ImageResult{}, false, failure
	}
	selection.finish(ctx, nil)
	codex := lease.IsCodex && slices.Contains(callLog.identity.Routes, "codex")
	email, activeToken := lease.Email, lease.AccessToken
	if s.accounts.imageHealth.cooling(email) {
		callLog.Add("提交前账号已进入生图能力冷却", map[string]any{"position": index})
		if selection.noWait {
			return ImageResult{}, false, retry.previous
		}
		return ImageResult{}, false, newImageError(errImageUnavailable)
	}
	if attempted != nil {
		attempted[email] = true
	}
	outcome.Kind = repository.ImageOutcomeFail
	if previous := retry.previous; previous != nil && !previous.accountSwitched {
		detail := map[string]any{
			"position": index, "attempt": retry.number, "max_retries": retry.limit,
			"previous_account_email": previous.AccountEmail, "account_email": email,
			"error_code": previous.Code, "error": imageLogError(previous),
		}
		previous.logRetryWindow(detail)
		title := fmt.Sprintf("更换账号重试 %d/%d", retry.number, retry.limit)
		if reason := recoveryReason(previous); reason != "" {
			title = "单次补救 1/1"
			detail["retry_reason"] = reason + "，仅重试一次"
		} else if previous.Code == "image_poll_timeout" {
			title = fmt.Sprintf("轮询超时重试 %d/%d", retry.polls, p.settings.PollRetries)
		}
		detail["generation_round"] = retry.number + 1
		addRetryBudget(ctx, detail)
		callLog.Add(title, detail)
	}
	callLog.Update(map[string]any{"account_email": email})
	selected := map[string]any{"account_email": email, "position": index}
	// Count a cooldown/invalid-account switch only once a replacement was
	// actually selected. A failed search or a normal retry is not a switch.
	if previous := retry.previous; previous != nil && previous.accountSwitched && previous.accountID != lease.AccountID {
		selected["account_switch"] = true
	}
	callLog.Add("已选择上游账号", selected)

	var data []byte
	var downloadMS int64
	var confirmedFour string
	conversationID := ""
	// Retry authentication once, only before a conversation exists. A transient
	// refresh failure must not invalidate a healthy account.
	submitWithRefresh := func(submit func() error) error {
		submitErr := submit()
		if submitErr == nil || conversationID != "" || !invalidTokenError(submitErr) {
			return submitErr
		}
		next, invalid, refreshErr := s.accounts.RefreshTokenAfter401(ctx, lease)
		if refreshErr == nil && next != "" && next != activeToken {
			activeToken = next
			submitErr = submit()
			if submitErr == nil || !invalidTokenError(submitErr) {
				return submitErr
			}
			invalid = true
		}
		if invalid {
			s.accounts.MarkInvalidIfTokenMatches(ctx, lease.AccountID, activeToken, submitErr.Error())
		}
		e := newImageError(submitErr)
		e.accountSwitched = invalid
		e.preSubmitAuth = true
		return e
	}
	prompt := p.upstreamPrompt(request)
	if codex {
		encoded := make([]string, 0, len(request.Images))
		for _, image := range request.Images {
			encoded = append(encoded, base64.StdEncoding.EncodeToString(image))
		}
		callLog.Add("请求 Codex 图片生成", map[string]any{"position": index})
		submit := func() error {
			var e error
			data, e = chatgpt.NewCodexAPI(activeToken, chatgpt.CodexBaseURL, lease.Proxy, s.proxy).WithAccountID(lease.AccountIDHeader).StartImageGen(ctx, prompt, p.settings.CodexModel, p.settings.CodexImageModel, encoded, defaultString(request.Size, "2048x2048"), defaultString(request.Quality, "auto"))
			return e
		}
		err = submitWithRefresh(submit)
		if err == nil {
			callLog.Add("Codex 图片生成完成", map[string]any{"position": index})
		} else {
			var stream chatgpt.ImageReplyText
			var failure *chatgpt.CodexImageError
			fields := map[string]any{"position": index, "generation_round": retry.number + 1}
			reply := imageReply{prompt: request.Prompt, references: len(request.Images), rules: p.policyRules()}
			if errors.As(err, &failure) {
				stream = chatgpt.ImageReplyText{Text: failure.Message, IsError: !failure.Assistant, Assistant: failure.Assistant}
				if failure.Assistant {
					stream.Finish, stream.Status = "stop", "finished_successfully"
					signal := reply.classifyFinalText(stream, failure.Signal, fields)
					err = withImageReply(signal, failure.Message, "AI 最终回复")
				} else {
					err = withBusinessReply(failure.Signal, failure.Message)
				}
			}
			recordConnectionReset(fields, err)
			p.recordImageReplies(fields, err, chatgpt.ImageReplyText{}, stream)
			err = classifyImageFileLimit(err, len(request.Images), fields)
			fields["error_code"] = newImageError(err).Code
			callLog.Add("Codex 图片生成失败", fields)
		}
	} else {
		callLog.Add("请求上游对话", map[string]any{"position": index, "model": s.config.DefaultModel})
		var policyText strings.Builder
		var client *chatgpt.OpenAIBackendAPI
		var trace *chatgpt.ConversationTrace
		err = submitWithRefresh(func() error {
			client = chatgpt.NewOpenAIBackendWithSettings(activeToken, lease.Proxy, s.proxy, s.config, p.settings).WithAccountID(lease.AccountIDHeader)
			policyText.Reset()
			content := []any{map[string]any{"type": "text", "text": imagePrompt(prompt, request.Size, request.Quality)}}
			for imageIndex, image := range request.Images {
				content = append(content, map[string]any{"type": "image", "data": image, "name": imageValue(request.ImageNames, imageIndex, "image.png"), "mime": imageValue(request.ImageMIMEs, imageIndex, "image/png")})
			}
			message := map[string]any{"role": "user", "content": content}
			if settings := imageGenerationSettings(request.Size); settings != nil {
				message["image_generation_settings"] = settings
			}
			trace = client.TrackConversation()
			callLog.setConversation(index, trace)
			conversationID, err = client.StartConversation(ctx, []map[string]any{message}, s.config.DefaultModel, "", []string{"picture_v2"}, false, func(value string) error {
				policyText.WriteString(value)
				return nil
			})
			callLog.setConversation(index, nil)
			return err
		})
		activity := trace.Snapshot()
		stream := trace.ImageReply()
		end := time.Now().UnixMilli()
		timing := map[string]any{
			"position": index, "upstream_ms": end - activity.Started,
			"upstream_phase": activity.Phase, "upstream_phase_ms": end - activity.PhaseStarted,
		}
		recordConnectionReset(timing, err)
		if activity.FirstData != 0 {
			timing["upstream_first_data_ms"] = activity.FirstData - activity.Started
			timing["upstream_last_data_at"] = activity.LastData
			timing["upstream_idle_ms"] = end - activity.LastData
		}
		// A broken stream can still leave a valid, already submitted task.
		if conversationID != "" && ctx.Err() == nil && chatgpt.InterruptedImageStream(err) {
			callLog.Add("上游连接中断，查询原会话", map[string]any{"position": index})
			err = nil
		}
		// A stream rejection is terminal unless this same turn already
		// has an image or an active task. Check once before discarding it.
		var streamRejection error
		if conversationID != "" && ctx.Err() == nil && (errors.Is(err, chatgpt.ErrImagePolicy) || errors.Is(err, chatgpt.ErrImageMessageTooLong)) {
			streamRejection, err = err, nil
		}
		if err == nil && conversationID == "" {
			err = chatgpt.ErrImageStream
		}
		if err != nil {
			err = withStreamReply(err, stream)
			timing["generation_round"] = retry.number + 1
			p.recordImageReplies(timing, err, chatgpt.ImageReplyText{}, stream)
			err = classifyImageFileLimit(err, len(request.Images), timing)
			timing["error_code"] = newImageError(err).Code
			callLog.Add("上游对话失败", timing)
		}
		if err == nil {
			callLog.Update(map[string]any{"conversation_id": conversationID})
			timing["conversation_id"] = conversationID
			callLog.Add("上游对话已结束", timing)
			var ids []string
			reply := imageReply{prompt: request.Prompt, text: policyText.String(), stream: stream, streamRejection: streamRejection, references: len(request.Images)}
			probe := client.ImageProbe(conversationID)
			probe.SetTokenRefresh(func(refreshCtx context.Context) (string, error) {
				next, invalid, refreshErr := s.accounts.RefreshTokenAfter401(refreshCtx, lease)
				if refreshErr != nil || next == "" || next == activeToken {
					if invalid {
						s.accounts.MarkInvalidIfTokenMatches(refreshCtx, lease.AccountID, activeToken, "图片轮询认证失败且凭据刷新未恢复")
					}
					if refreshErr != nil {
						return "", refreshErr
					}
					return "", errors.New("图片轮询凭据刷新未返回新凭据")
				}
				activeToken = next
				callLog.Add("图片轮询认证失败，已刷新凭据并继续原会话", map[string]any{"position": index})
				return next, nil
			})
			if reply.rejection() == nil {
				probe.ConfirmMissingSources = reply.references == 0
				probe.ConfirmTransparentSource = reply.references > 0
			}
			ids, err = p.resolveImage(ctx, probe, reply, index, retry, callLog)
			if errors.Is(err, chatgpt.ErrImagePollTimeout) {
				confirmedFour = probe.ConfirmedEmptyFour()
			}
			if err != nil && !probe.ImageActive() && ctx.Err() == nil {
				notice := policyText.String()
				if final := lookupImageReply(probe); final.Assistant && !final.Partial && final.Text != "" {
					notice = final.Text
				}
				if errors.Is(err, errImageQuotaText) || errors.Is(err, errImageTechnical) || errors.Is(err, chatgpt.ErrImageNotGenerated) {
					decision := ClassifyAssistantNoImageText(notice, time.Now().UTC())
					switch decision.Kind {
					case AssistantTextContentPolicy:
						err = reclassifyImageReply(err, withBusinessReply(chatgpt.ErrImagePolicy, notice))
					case AssistantTextImageQuota, AssistantTextImageRateLimit:
						outcome = repository.ImageOutcome{Kind: repository.ImageOutcomeImageCooldown, CooldownUntil: decision.CooldownUntil, DefaultBackoffs: decision.DefaultBackoffs, Reason: decision.Reason}
						kind, code := "insufficient_quota", "insufficient_quota"
						if decision.Kind == AssistantTextImageRateLimit {
							kind, code = "rate_limit_error", "rate_limit_exceeded"
						}
						err = &ImageError{Err: errors.New(decision.Reason), Status: 429, Type: kind, Code: code, RetryAfter: decision.RetryAfterSecs, accountSwitched: true}
					case AssistantTextTechnicalError:
						err = reclassifyImageReply(err, errImageTechnical)
					default:
						if errors.Is(err, errImageQuotaText) {
							until := imageQuotaReset(notice, time.Now(), time.Duration(s.config.ImageQuotaCooldownSeconds())*time.Second)
							outcome = repository.ImageOutcome{Kind: repository.ImageOutcomeImageCooldown, CooldownUntil: until.Unix(), Reason: "生图额度不足"}
							err = &ImageError{Err: err, Status: 429, Type: "insufficient_quota", Code: "insufficient_quota", RetryAt: until, accountSwitched: true}
						}
					}
				}
			}
			if err == nil {
				callLog.Add("获取到上游图片", map[string]any{"conversation_id": conversationID, "image_ids": ids, "position": index})
				outcome.Generated = true
				callLog.Add("下载图片", map[string]any{"position": index})
				downloadAt := time.Now()
				err = retryTransfer(p.result, p.settings.DownloadRetries, left, "下载图片", callLog, index, func() error {
					var e error
					data, e = client.Download(p.result, conversationID, ids[0])
					return e
				})
				if err != nil {
					fields := map[string]any{"position": index, "generation_round": retry.number + 1, "error_code": "image_download_failed"}
					recordConnectionReset(fields, err)
					p.recordImageReplies(fields, err, chatgpt.ImageReplyText{}, chatgpt.ImageReplyText{})
					callLog.Add("图片下载失败", fields)
					return ImageResult{}, false, &ImageError{Err: err, Status: 502, Type: "server_error", Code: "image_download_failed", AccountEmail: email, ConversationID: conversationID}
				}
				downloadMS = time.Since(downloadAt).Milliseconds()
			}
		}
	}

	if err != nil {
		if decision := ClassifyUpstreamLimitError(err, time.Now().UTC()); decision.Matched {
			outcome = repository.ImageOutcome{Kind: decision.OutcomeKind, CooldownUntil: decision.CooldownUntil, DefaultBackoffs: decision.DefaultBackoffs, Reason: decision.Reason}
			failure := &ImageError{Err: err, Status: decision.HTTPStatus, Type: decision.ErrorType, Code: decision.ErrorCode, RetryAfter: decision.RetryAfterSecs, AccountEmail: email, ConversationID: conversationID, accountSwitched: decision.OutcomeKind != 0}
			if decision.OutcomeKind == repository.ImageOutcomeUploadCooldown && decision.CooldownUntil > 0 {
				failure.RetryAt = time.Unix(decision.CooldownUntil, 0).UTC()
			}
			return ImageResult{}, decision.Retryable, failure
		}
		imageErr := newImageError(err)
		s.accounts.imageHealth.failed(email, imageErr, time.Now(), callLog, index)
		if errors.Is(imageErr.Err, chatgpt.ErrImageMessageTooLong) {
			total, largest := 0, 0
			for _, ref := range request.Images {
				total += len(ref)
				largest = max(largest, len(ref))
			}
			callLog.Add("生图消息过长", map[string]any{
				"position": index, "prompt_bytes": len(request.Prompt), "image_count": len(request.Images),
				"image_bytes_total": total, "max_image_bytes": largest, "error_code": imageErr.Code,
			})
		}
		if imageErr.Code == "image_generation_unavailable" || imageErr.Code == "image_reference_unavailable" || imageErr.Code == "invalid_image_reference" {
			route, model := "web", s.config.DefaultModel
			if codex {
				route, model = "codex", p.settings.CodexImageModel
			}
			callLog.Add("生图能力与参考图核对", map[string]any{
				"position": index, "image_route": route, "upstream_image_model": model,
				"reference_count": len(request.Images), "error_code": imageErr.Code,
			})
		}
		imageErr.confirmedFour = confirmedFour
		if imageErr.Type == "invalid_request_error" || imageErr.Code == "image_not_generated" {
			outcome.Kind = repository.ImageOutcomeReleaseOnly
		}
		imageErr.ConversationID, imageErr.AccountEmail = conversationID, email
		if imageErr.accountSwitched {
			return ImageResult{}, conversationID == "" || imageErr.Status == http.StatusTooManyRequests, imageErr
		}
		if conversationID != "" && imageErr.Code == "upstream_error" && !errors.Is(err, errImageTechnical) {
			// An ambiguous failure after submission must not create a second image.
			return ImageResult{}, false, imageErr
		}
		if codex {
			// A broken Codex stream may already have submitted an image.
			var httpErr *chatgpt.UpstreamHTTPError
			if !errors.As(imageErr.Err, &httpErr) && !invalidTokenError(imageErr.Err) && recoveryReason(imageErr) == "" {
				return ImageResult{}, false, imageErr
			}
		}
		return ImageResult{}, imageRetryable(imageErr), imageErr
	}
	outcome.Generated = true
	callLog.Add("保存图片", map[string]any{"position": index, "download_ms": downloadMS})
	now := time.Now()
	var stored StoredImage
	err = retryTransfer(p.result, p.settings.SaveRetries, left, "保存图片", callLog, index, func() error {
		var e error
		stored, e = s.images.saveAt(p.result, data, request.BaseURL, now, p.settings.Storage, request.Prompt)
		return e
	})
	if err != nil {
		callLog.Add("图片保存失败", map[string]any{"position": index, "generation_round": retry.number + 1, "error_code": "image_save_failed"})
		return ImageResult{}, false, &ImageError{Err: err, Status: 502, Type: "server_error", Code: "image_save_failed", AccountEmail: email, ConversationID: conversationID}
	}
	result = ImageResult{B64: base64.StdEncoding.EncodeToString(data), URL: stored.URL, RevisedPrompt: request.Prompt}
	s.accounts.imageHealth.succeeded(email, callLog, index)
	saved := map[string]any{"position": index, "url": stored.URL}
	if reason := recoveryReason(retry.previous); reason != "" {
		saved["retry_reason"] = reason
		saved["recovered_from"] = retry.previous.Code
	}
	callLog.Add("图片已保存", saved)
	outcome.Kind = repository.ImageOutcomeSuccess
	return result, false, nil
}

func (s *AIService) Images(ctx context.Context, request ImageRequest, callLog *CallLog) ([]ImageResult, error) {
	results, _, err := s.ImagesWithFailures(ctx, request, callLog)
	return results, err
}

func (s *AIService) ImagesWithFailures(ctx context.Context, request ImageRequest, callLog *CallLog) ([]ImageResult, []ImageFailure, error) {
	model, ok := s.config.ResolveImageModel(request.Model)
	if !ok {
		err := ImageInputError("model", "不支持指定的图片模型，请检查 model 参数")
		callLog.SaveImageInputFailure(ctx, err)
		return nil, nil, err
	}
	request.Model = model
	if request.Count < 1 || request.Count > MaxImageCount {
		err := ImageInputError("n", fmt.Sprintf("图片数量 n=%d 超出范围，允许 1–%d 张", request.Count, MaxImageCount))
		callLog.SaveImageInputFailure(ctx, err)
		return nil, nil, err
	}
	if nonImageOutput.MatchString(strings.TrimSpace(request.Prompt)) {
		err := ImageInputError("prompt", "当前接口仅支持生成或编辑图片，请在提示词中描述需要的图片")
		callLog.SaveImageInputFailure(ctx, err)
		return nil, nil, err
	}
	if s.config.BaseURL != "" {
		request.BaseURL = s.config.BaseURL
	}
	plan, stop := s.imagePlan(ctx, callLog, request.Count)
	defer stop()
	callLog.Update(map[string]any{"reply_rule_version": plan.settings.ReplyRuleVersion(), "reference_count": len(request.Images)})
	// Web uploads require locally readable dimensions. Codex accepts raw
	// bytes and may support formats outside the registered Go decoders.
	if len(request.Images) > 0 && !slices.Contains(callLog.identity.Routes, "codex") {
		for i, data := range request.Images {
			if cause := context.Cause(plan.generate); cause != nil {
				return plan.finishAPI(callLog, request.Count, nil, ImageContextError(cause))
			}
			if _, _, err := image.DecodeConfig(bytes.NewReader(data)); err != nil {
				callLog.Add("参考图格式校验失败", map[string]any{"reference_index": i + 1})
				failure := ImageInputError("image", fmt.Sprintf("第 %d 张参考图无法识别，请检查图片格式或文件是否损坏", i+1))
				return plan.finishAPI(callLog, request.Count, nil, failure)
			}
		}
	}
	request.Images = applyMasks(request.Images, request.Masks)
	results, first := plan.run(request.Count, callLog, func(ctx context.Context, index int, attempted map[string]bool, retry imageRetry, left *int) (ImageResult, bool, *ImageError) {
		return s.generateImage(ctx, request, callLog, index, attempted, retry, plan, left)
	})
	return plan.finishAPI(callLog, request.Count, results, first)
}

func (s *AIService) IsImageModel(model string) bool {
	_, ok := s.config.ResolveImageModel(model)
	return model != "" && model != "auto" && ok
}

func newImageError(err error) *ImageError {
	if errors.Is(err, chatgpt.ErrImagePollTimeout) {
		return &ImageError{Err: err, Status: 504, Type: "server_error", Code: "image_poll_timeout"}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &ImageError{Err: err, Status: 504, Type: "server_error", Code: "upstream_timeout"}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, ErrImageBudget) || errors.Is(err, ErrAdminCancelled) {
		return ImageContextError(err)
	}
	var imageErr *ImageError
	if errors.As(err, &imageErr) {
		return imageErr
	}
	// Never turn an upstream authentication failure into a client 401.
	// Only trust typed errors, not text echoed by an assistant.
	if invalidTokenError(err) {
		return &ImageError{Err: err, Status: 502, Type: "server_error", Code: "upstream_auth_failed"}
	}
	// 上游 prepare 接口对会话准备参数返回 400/422 时与账号无关，换号重试没有意义。
	var upstreamErr *chatgpt.UpstreamHTTPError
	if errors.As(err, &upstreamErr) && upstreamErr.StatusCode == http.StatusTooManyRequests &&
		(strings.HasPrefix(upstreamErr.Context, "/backend-api/conversations/") || strings.HasPrefix(upstreamErr.Context, "/backend-api/conversation/")) {
		return &ImageError{Err: err, Status: http.StatusTooManyRequests, Type: "rate_limit_error", Code: "upstream_image_poll_rate_limited"}
	}
	if upstreamErr != nil {
		if isImageUploadLimit(upstreamErr) {
			return &ImageError{Err: err, Status: http.StatusTooManyRequests, Type: "rate_limit_error", Code: "image_upload_rate_limited"}
		}
		if upstreamErr.StatusCode == http.StatusGatewayTimeout {
			return &ImageError{Err: err, Status: 504, Type: "server_error", Code: "upstream_timeout"}
		}
		signal := chatgpt.ImageRequestError(upstreamErr)
		if upstreamErr.Context == "/backend-api/f/conversation/prepare" && (upstreamErr.StatusCode == http.StatusBadRequest || upstreamErr.StatusCode == http.StatusUnprocessableEntity) &&
			signal == chatgpt.ErrImageInput {
			return &ImageError{Err: err, Status: 400, Type: "invalid_request_error", Code: "upstream_prepare_rejected"}
		}
		if signal != nil {
			err = withBusinessReply(signal, imageReplyBody(upstreamErr.Body))
		}
	}
	switch {
	case errors.Is(err, errImageUnavailable):
		return &ImageError{Err: err, Status: 502, Type: "server_error", Code: "image_generation_unavailable"}
	case errors.Is(err, errReferenceUnavailable):
		return &ImageError{Err: err, Status: 502, Type: "server_error", Code: "image_reference_unavailable"}
	case errors.Is(err, chatgpt.ErrImageNotGenerated):
		return &ImageError{Err: err, Status: 502, Type: "server_error", Code: "image_not_generated"}
	case errors.Is(err, chatgpt.ErrImageCapability):
		return &ImageError{Err: err, Status: 422, Type: "invalid_request_error", Code: "image_capability_mismatch"}
	case errors.Is(err, chatgpt.ErrImageReference):
		return &ImageError{Err: err, Status: 400, Type: "invalid_request_error", Code: "invalid_image_reference", Param: "image"}
	case errors.Is(err, errTextOnlyPrompt), errors.Is(err, chatgpt.ErrImagePrompt):
		return &ImageError{Err: err, Status: 400, Type: "invalid_request_error", Code: "invalid_image_prompt", Param: "prompt"}
	case errors.Is(err, errImageQuotaText), errors.Is(err, chatgpt.ErrImageQuota):
		return &ImageError{Err: err, Status: 429, Type: "insufficient_quota", Code: "insufficient_quota"}
	case errors.Is(err, chatgpt.ErrImageInput), errors.Is(err, chatgpt.ErrImageMessageTooLong):
		return &ImageError{Err: err, Status: 400, Type: "invalid_request_error", Code: "invalid_image_request"}
	case errors.Is(err, chatgpt.ErrImagePolicy), errors.Is(err, errReplyRuleBlocked):
		return &ImageError{Err: err, Status: 400, Type: "invalid_request_error", Code: "content_policy_violation"}
	case errors.Is(err, chatgpt.ErrImageRateLimit):
		return &ImageError{Err: err, Status: 429, Type: "rate_limit_error", Code: "image_rate_limited"}
	case errors.Is(err, chatgpt.ErrImageStream):
		return &ImageError{Err: err, Status: 502, Type: "server_error", Code: "image_stream_error"}
	}
	message := strings.ToLower(err.Error())
	if upstreamErr == nil && (strings.Contains(message, "图片额度") || strings.Contains(message, "no available") && strings.Contains(message, "image quota")) {
		return &ImageError{Err: errors.New("no available image quota"), Status: 429, Type: "insufficient_quota", Code: "insufficient_quota"}
	}
	if upstreamErr == nil && (strings.Contains(message, "content policy") || strings.Contains(message, "content_policy") || strings.Contains(message, "safety policy")) {
		return &ImageError{Err: err, Status: 400, Type: "invalid_request_error", Code: "content_policy_violation"}
	}
	return &ImageError{Err: err, Status: 502, Type: "server_error", Code: "upstream_error"}
}

func imageRetryable(err *ImageError) bool {
	if err.Type == "invalid_request_error" {
		return false
	}
	var upstream *chatgpt.UpstreamHTTPError
	if errors.As(err.Err, &upstream) && (upstream.StatusCode == 429 || upstream.RetryAfter != "") {
		return false
	}
	switch err.Code {
	case "insufficient_quota":
		// A known account cooldown can be worked around by another eligible
		// account. Pool-wide unavailability has no assigned account.
		return err.AccountEmail != "" && !err.RetryAt.IsZero()
	case "image_upload_rate_limited", "image_generation_unavailable", "image_not_generated":
		return recoveryReason(err) != ""
	case "upstream_auth_failed":
		// Preserve pre-submission recovery, never replay a submitted image.
		return err.preSubmitAuth && err.ConversationID == ""
	case "request_context_cancelled", "admin_cancelled", "request_budget_exceeded", "request_deadline_exceeded",
		"insufficient_retry_budget", "image_download_failed", "image_save_failed",
		"image_reference_unavailable", "image_file_limit_mismatch",
		"invalid_image_request", "image_rate_limited", "image_stream_error", "upstream_image_poll_rate_limited", "content_policy_violation", "upstream_prepare_rejected":
		return false
	default:
		return true
	}
}

func imageValue(values []string, index int, fallback string) string {
	if index < len(values) && values[index] != "" {
		return values[index]
	}
	return fallback
}

func applyMasks(images [][]byte, masks [][]byte) [][]byte {
	if len(masks) == 0 {
		return images
	}
	result := make([][]byte, 0, len(images))
	for index, data := range images {
		source, err := imaging.Decode(bytes.NewReader(data))
		if err != nil {
			result = append(result, data)
			continue
		}
		maskData := masks[min(index, len(masks)-1)]
		mask, err := imaging.Decode(bytes.NewReader(maskData))
		if err != nil {
			result = append(result, data)
			continue
		}
		bounds := source.Bounds()
		resized := imaging.Resize(mask, bounds.Dx(), bounds.Dy(), imaging.Lanczos)
		alpha := image.NewAlpha(bounds)
		for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
			for x := bounds.Min.X; x < bounds.Max.X; x++ {
				alpha.SetAlpha(x, y, color.Alpha{A: color.GrayModel.Convert(resized.At(x, y)).(color.Gray).Y})
			}
		}
		output := image.NewNRGBA(bounds)
		draw.DrawMask(output, bounds, source, bounds.Min, alpha, bounds.Min, draw.Src)
		buffer := bytes.NewBuffer(nil)
		if png.Encode(buffer, output) == nil {
			result = append(result, buffer.Bytes())
		} else {
			result = append(result, data)
		}
	}
	return result
}

// Build from the original prompt on every attempt. History and revised_prompt
// must never include the server's instruction, even when a worker retries.
func (p imagePlan) upstreamPrompt(request ImageRequest) string {
	instruction := p.settings.GenerationPrompt
	if len(request.Images) > 0 {
		instruction = p.settings.EditPrompt
	}
	instruction = strings.TrimSpace(instruction)
	if instruction == "" {
		return request.Prompt
	}
	return instruction + "\n\n" + request.Prompt
}

// imagePrompt 现在只把质量提示写进正文；尺寸改由 message.metadata.image_generation_settings
// 的 aspect_ratio 表达，避免把 "2048x2048" 这类客户端参数直接塞给模型。
func imagePrompt(prompt string, size string, quality string) string {
	hints := []string{}
	if quality != "" && quality != "auto" {
		hints = append(hints, "输出图片质量为 "+quality+"。")
	}
	if len(hints) == 0 {
		return prompt
	}
	return prompt + "\n\n" + strings.Join(hints, "")
}

// imageGenerationSettings 把尺寸换算成网页端支持的宽高比枚举。
func imageGenerationSettings(size string) map[string]any {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(size)), "x")
	if len(parts) != 2 {
		return nil
	}
	width, widthErr := strconv.Atoi(strings.TrimSpace(parts[0]))
	height, heightErr := strconv.Atoi(strings.TrimSpace(parts[1]))
	if widthErr != nil || heightErr != nil || width <= 0 || height <= 0 {
		return nil
	}
	ratio := float64(width) / float64(height)
	options := []struct {
		label string
		value float64
	}{{"1:1", 1}, {"4:3", 4.0 / 3}, {"3:4", 3.0 / 4}, {"16:9", 16.0 / 9}, {"9:16", 9.0 / 16}}
	best, bestDiff := "", math.MaxFloat64
	for _, option := range options {
		diff := math.Abs(math.Log(ratio / option.value))
		if diff < bestDiff {
			best, bestDiff = option.label, diff
		}
	}
	return map[string]any{"aspect_ratio": best, "image_count": 1}
}
func defaultString(value string, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}
func NewID(prefix string) string {
	return prefix + strings.ReplaceAll(fmt.Sprint(time.Now().UnixNano()), "-", "")
}
