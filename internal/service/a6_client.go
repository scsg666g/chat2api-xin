package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const a6Base = "https://api-a6api.asia/api/sup/v1"

type a6Client struct {
	http *http.Client
	base string
}

func newA6Client() a6Client {
	return a6Client{base: a6Base, http: &http.Client{
		Timeout:       8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

var a6KeyPattern = regexp.MustCompile(`^a6sk_[a-zA-Z0-9]{40}$`)
var a6CodePattern = regexp.MustCompile(`^[a-z_0-9]{1,96}$`)
var errA6TermsChanged = errors.New("挂牌、价格或分成已变化，暂停恢复。请人工核对后，关闭并保存自动恢复，再重新开启")

type a6Error struct {
	status int
	code   string
	retry  int64
}

func (e *a6Error) Error() string {
	hint := map[int]string{401: "管理密钥无效或已过期", 403: "请检查商户权限和 IP 白名单", 404: "请检查渠道编号及开放 API 权限", 409: "请检查渠道限制或价格协议", 429: "请求过于频繁"}[e.status]
	return fmt.Sprintf("A6 HTTP %d · %s %s", e.status, e.code, hint)
}

// Only talk to the supplier API. Never forward raw response text, keys or request bodies to logs.
func (a a6Client) call(ctx context.Context, key, method, path string, body, out any) error {
	if !a6KeyPattern.MatchString(key) {
		return errors.New("请填写 a6sk_ 开头的商户管理密钥（后接 40 位字母或数字）")
	}
	var b bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&b).Encode(body); err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, &b)
	if err != nil {
		return errors.New("无法创建 A6 请求")
	}
	req.Header.Set("Authorization", "Bearer "+key)
	if method != "GET" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return errors.New("A6 连接失败或请求超时")
	}
	defer resp.Body.Close()
	var envelope struct {
		Success bool
		Code    string
		Data    json.RawMessage
		Retry   int64 `json:"retry_after"`
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil || json.Unmarshal(data, &envelope) != nil || resp.StatusCode != 200 || !envelope.Success {
		retry, _ := strconv.ParseInt(resp.Header.Get("Retry-After"), 10, 32)
		if !a6CodePattern.MatchString(envelope.Code) || strings.Contains(envelope.Code, "a6sk_") {
			envelope.Code = "invalid_response"
		}
		return &a6Error{resp.StatusCode, envelope.Code, max(retry, envelope.Retry)}
	}
	if len(envelope.Data) == 0 || string(envelope.Data) == "null" || json.Unmarshal(envelope.Data, out) != nil {
		return errors.New("A6 响应格式异常")
	}
	return nil
}

type A6Channel struct {
	ID      int64  `json:"channel_id"`
	Name    string `json:"name"`
	Status  int    `json:"status"`
	Updated int64  `json:"updated_at"`
}

func (a a6Client) channels(ctx context.Context, key string) ([]A6Channel, error) {
	items := []A6Channel{}
	for page := 1; page <= 100; page++ {
		var r struct {
			Items []A6Channel
			Total int
		}
		if err := a.call(ctx, key, "GET", fmt.Sprintf("/channels/page?page=%d&size=100", page), nil, &r); err != nil {
			return nil, err
		}
		items = append(items, r.Items...)
		if len(items) >= r.Total {
			return items, nil
		}
		if len(r.Items) == 0 {
			break
		}
	}
	return nil, errors.New("A6 渠道列表不完整")
}

type a6Health struct {
	ID       int64 `json:"channel_id"`
	Status   int   `json:"status"`
	Disabled *bool `json:"binding_disabled"`
}

func (h a6Health) state() string {
	switch {
	case h.Disabled == nil:
		return "unknown"
	case h.Status == 3:
		return "blocked"
	case h.Status == 2 || *h.Disabled:
		return "offline"
	default:
		return "online"
	}
}

func (a a6Client) health(ctx context.Context, key string, id int64) (a6Health, error) {
	var h a6Health
	err := a.call(ctx, key, "GET", fmt.Sprintf("/channels/%d/health", id), nil, &h)
	if err == nil && (h.ID != id || h.Disabled == nil || h.Status < 1 || h.Status > 3) {
		err = errors.New("渠道健康信息不完整")
	}
	return h, err
}

// Hash only economic terms, never the effective online state (which our own PUT changes).
// Re-read after preview so the approval and the preview refer to the same prices.
func (a a6Client) terms(ctx context.Context, key string, id int64, preview map[int64]a6Quote) (string, error) {
	type listing struct {
		ID      int64
		Channel int64  `json:"channel_id"`
		Model   string `json:"platform_model"`
		Own     string `json:"own_model"`
		Charge  string `json:"charge_type"`
		Unit    string `json:"pricing_unit"`
		Price   struct {
			Buyer    map[string]json.Number
			Merchant map[string]string `json:"estimated_merchant"`
		}
		Commission struct {
			Fee           string `json:"fee_mode"`
			Qualification string
			Tier          string
			Rate          *int `json:"rate_bps"`
			Next          *int `json:"next_rate_bps"`
		}
		Pending json.RawMessage `json:"pending_price"`
		Version int64           `json:"quote_version"`
	}
	path := fmt.Sprintf("/listings?channel_id=%d&limit=200", id)
	cursor := ""
	hash := sha256.New()
	var last int64
	for page := 0; page < 50; page++ {
		var r struct {
			Items []listing
			More  *bool  `json:"has_more"`
			Next  string `json:"next_cursor"`
		}
		if err := a.call(ctx, key, "GET", path+cursor, nil, &r); err != nil {
			return "", err
		}
		if r.More == nil || r.Items == nil {
			break
		}
		for _, v := range r.Items {
			c := v.Commission
			if v.ID <= last || v.Channel != id || v.Model == "" || v.Charge == "" || c.Fee != "commission" || c.Qualification != "known" || c.Rate == nil ||
				len(v.Price.Buyer) == 0 || len(v.Price.Merchant) == 0 ||
				c.Next != nil || (len(v.Pending) > 0 && string(v.Pending) != "null") {
				return "", errors.New("挂牌有旧制、待生效价格或分成信息不确定，请在 A6 商户中心核对")
			}
			if item, ok := preview[v.ID]; ok {
				if item.PlatformBPS != nil && *item.PlatformBPS != *c.Rate || item.Version != nil && *item.Version != v.Version {
					return "", errA6TermsChanged
				}
				for name, price := range item.Buyer {
					field := strings.Replace(name, "_price_micros", "_micros", 1)
					if v.Price.Buyer[field] != price {
						return "", errA6TermsChanged
					}
				}
				delete(preview, v.ID)
			}
			if err := json.NewEncoder(hash).Encode(v); err != nil {
				return "", err
			}
			last = v.ID
		}
		if !*r.More {
			if len(preview) > 0 {
				return "", errA6TermsChanged
			}
			return fmt.Sprintf("%x", hash.Sum(nil)), nil
		}
		if r.Next == "" || len(r.Items) == 0 {
			break
		}
		cursor = "&cursor=" + url.QueryEscape(r.Next)
	}
	return "", errors.New("未能完整读取渠道报价")
}

type a6Quote struct {
	Listing     int64                  `json:"listing_id"`
	PlatformBPS *int                   `json:"platform_bps"`
	Version     *int64                 `json:"quote_version"`
	Buyer       map[string]json.Number `json:"buyer_prices"`
	Error       any                    `json:"error"`
}

func (a a6Client) preview(ctx context.Context, key string, id int64, approved string) (string, error) {
	var p struct {
		ID      string `json:"preview_id"`
		Items   json.RawMessage
		Expires int64 `json:"expires_at"`
		Server  int64 `json:"server_time"`
	}
	if err := a.call(ctx, key, "POST", fmt.Sprintf("/channels/%d/state/preview", id), nil, &p); err != nil {
		return "", err
	}
	var items []a6Quote
	if json.Unmarshal(p.Items, &items) != nil || (len(items) > 0) != (p.ID != "") || (p.ID != "" && p.Expires <= p.Server) {
		return "", errors.New("恢复预览不完整或已过期，请人工核对")
	}
	quotes := make(map[int64]a6Quote, len(items))
	for _, v := range items {
		if v.Listing <= 0 || v.Error != nil || quotes[v.Listing].Listing != 0 || v.PlatformBPS == nil || len(v.Buyer) == 0 {
			return "", errors.New("恢复预览含异常挂牌，请人工核对")
		}
		quotes[v.Listing] = v
	}
	current, err := a.terms(ctx, key, id, quotes)
	if err != nil {
		return "", err
	}
	if current != approved {
		return "", errA6TermsChanged
	}
	return p.ID, nil
}

func (a a6Client) change(ctx context.Context, key string, id int64, batch, target, preview string) error {
	body := map[string]string{"batch_id": batch, "state": target}
	if preview != "" {
		body["preview_id"] = preview
	}
	var result struct {
		Batch   string `json:"batch_id"`
		Receipt json.RawMessage
	}
	if err := a.call(ctx, key, "PUT", fmt.Sprintf("/channels/%d/state", id), body, &result); err != nil {
		return err
	}
	if result.Batch != batch || len(result.Receipt) == 0 || string(result.Receipt) == "null" || string(result.Receipt) == "{}" {
		return errors.New("A6 未返回匹配的操作回执")
	}
	var receipt struct {
		Channel   int64  `json:"channel_id"`
		Operation string `json:"operation_id"`
		State     string `json:"state"`
		Status    string `json:"status"`
	}
	if json.Unmarshal(result.Receipt, &receipt) != nil ||
		receipt.Operation != fmt.Sprintf("%s-C%d", batch, id) ||
		(receipt.Channel != 0 && receipt.Channel != id) ||
		(receipt.State != "" && receipt.State != target) ||
		(receipt.Status != "" && receipt.Status != "committed" && receipt.Status != "replayed") {
		return errors.New("A6 回执与操作不符，请人工核对")
	}
	return nil
}
