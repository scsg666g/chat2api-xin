package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

type A6Settings struct {
	Channel      int64 `json:"channel_id"`
	AutoOffline  bool  `json:"auto_offline"`
	AutoRestore  bool  `json:"auto_restore"`
	LowImages    int   `json:"low_images"`
	HighImages   int   `json:"high_images"`
	LowAccounts  int   `json:"low_accounts"`
	HighAccounts int   `json:"high_accounts"`
	LowChecks    int   `json:"low_checks"`
	HighChecks   int   `json:"high_checks"`
	Interval     int   `json:"interval"`
	Cooldown     int   `json:"cooldown"`
}

type A6Update struct {
	Config   A6Settings `json:"config"`
	Key      string     `json:"key"`
	Revision int64      `json:"revision"`
	Clear    bool       `json:"clear"`
	Approve  bool       `json:"approve"`
}

func (c A6Settings) validate() error {
	switch {
	case c.Channel < 0 || c.Channel > 9007199254740991 || (c.Channel == 0 && (c.AutoOffline || c.AutoRestore)):
		return errors.New("请选择渠道")
	case c.LowImages < 0 || c.LowImages >= c.HighImages || c.HighImages > 100000000 || c.LowAccounts < 0 || c.LowAccounts >= c.HighAccounts || c.HighAccounts > 10000000:
		return errors.New("下架阈值不能为负，恢复阈值须高于对应的下架阈值")
	case c.LowChecks < 1 || c.HighChecks < 1 || c.LowChecks > 100 || c.HighChecks > 100:
		return errors.New("连续确认次数应为 1 至 100 次")
	case c.Interval < 30 || c.Interval > 3600 || c.Cooldown < 10 || c.Cooldown > 1440:
		return errors.New("检查间隔应为 30 至 3600 秒，操作间隔应为 10 至 1440 分钟")
	}
	return nil
}

type a6Record struct {
	Config        A6Settings
	Key           string
	Revision      int64
	ApprovedTerms string
	// Ownership is recorded only after both a successful receipt and a verified transition.
	Owned          *a6Health
	ChannelVersion int64
	LastWrite      int64
	Operation      string
	Pending        bool
	LastResult     string
}

type A6Status struct {
	Config        A6Settings `json:"config"`
	Revision      int64      `json:"revision"`
	HasKey        bool       `json:"has_key"`
	Owned         bool       `json:"owned"`
	Pending       bool       `json:"pending"`
	RestorePaused bool       `json:"restore_paused"`
	LastWrite     int64      `json:"last_write"`
	Operation     string     `json:"operation"`
	LastResult    string     `json:"last_result"`
	State         string     `json:"state"`
	Checked       int64      `json:"checked"`
	Message       string     `json:"message"`
	Images        *int       `json:"images"`
	Eligible      int        `json:"eligible"`
	Covered       int        `json:"covered"`
	Count         int        `json:"count"`
	Target        string     `json:"target"`
}

type A6Service struct {
	mu      sync.Mutex
	path    string
	client  a6Client
	quota   func(context.Context, bool) (QuotaOverview, error)
	record  a6Record
	status  A6Status
	next    int64
	retryAt int64
	loadErr error
}

func NewA6Service(path string, overview *OverviewService) *A6Service {
	s := &A6Service{path: path, client: newA6Client(), quota: overview.Quota}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		s.record.Config = A6Settings{LowImages: 30, HighImages: 200, LowAccounts: 5, HighAccounts: 50, LowChecks: 3, HighChecks: 5, Interval: 30, Cooldown: 10}
	} else if err != nil || json.Unmarshal(raw, &s.record) != nil || s.record.Config.validate() != nil || (s.record.Key != "" && !a6KeyPattern.MatchString(s.record.Key)) {
		s.record = a6Record{}
		s.loadErr = errors.New("A6 配置读取失败，已停止自动管理，请检查服务端配置文件后重启")
	}
	return s
}

func (s *A6Service) persist(r a6Record) error {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".a6-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = json.NewEncoder(f).Encode(r); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), s.path); err != nil {
		return err
	}
	s.record = r
	return nil
}

func (s *A6Service) snapshot() A6Status {
	v, r := s.status, s.record
	v.Config, v.Revision, v.HasKey = r.Config, r.Revision, r.Key != ""
	v.RestorePaused = r.Config.AutoRestore && r.ApprovedTerms == ""
	v.Owned, v.Pending, v.Operation, v.LastWrite, v.LastResult = r.Owned != nil, r.Pending, r.Operation, r.LastWrite, r.LastResult
	switch {
	case r.Pending:
		v.Message = "操作结果待核对，已暂停；请在 A6 商户中心检查后解除托管"
	case !r.Config.AutoOffline && !r.Config.AutoRestore:
		v.Message = "自动管理已关闭"
	case v.Message == "":
		v.Message = "等待下一轮检查"
	}
	return v
}

func (s *A6Service) Status() (A6Status, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshot(), s.loadErr
}

func (s *A6Service) Channels(ctx context.Context, key string) ([]A6Channel, error) {
	s.mu.Lock()
	if key == "" {
		key = s.record.Key
	}
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return s.client.channels(ctx, strings.TrimSpace(key))
}

func (s *A6Service) Update(ctx context.Context, u A6Update) (A6Status, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return A6Status{}, s.loadErr
	}
	r, c := s.record, u.Config
	if r.Revision != u.Revision {
		return A6Status{}, errors.New("配置已更新，请刷新后重试")
	}
	if u.Clear {
		// Disconnect locally only. Never send an online request when clearing credentials.
		c = r.Config
		c.Channel, c.AutoOffline, c.AutoRestore = 0, false, false
		r = a6Record{Revision: r.Revision, LastWrite: r.LastWrite}
	} else {
		if err := c.validate(); err != nil {
			return A6Status{}, err
		}
		if key := strings.TrimSpace(u.Key); key != "" {
			r.Key = key
		}
		if !a6KeyPattern.MatchString(r.Key) {
			return A6Status{}, errors.New("商户管理密钥格式不正确")
		}
		changed := r.Key != s.record.Key || c.Channel != r.Config.Channel
		if r.Pending && (changed || c.AutoOffline || c.AutoRestore) {
			return A6Status{}, errors.New("请先核对上次操作并解除托管")
		}
		if changed {
			r.Owned, r.ApprovedTerms, r.Operation, r.LastResult = nil, "", "", ""
		}
		ctx, cancel := context.WithTimeout(ctx, 16*time.Second)
		defer cancel()
		enabling := changed || (c.AutoOffline && !r.Config.AutoOffline) || (c.AutoRestore && !r.Config.AutoRestore)
		if enabling && (c.AutoOffline || c.AutoRestore) {
			h, err := s.client.health(ctx, r.Key, c.Channel)
			if err != nil {
				return A6Status{}, err
			}
			if h.state() == "blocked" {
				return A6Status{}, errors.New("平台自动停用的渠道不可托管")
			}
			if !sameOffline(r.Owned, h) {
				r.Owned = nil
			}
		}
		if !c.AutoRestore {
			r.ApprovedTerms = ""
		} else if changed || !r.Config.AutoRestore {
			if !u.Approve {
				return A6Status{}, errors.New("请确认按当前挂牌价格和分成恢复")
			}
			terms, err := s.client.terms(ctx, r.Key, c.Channel, nil)
			if err != nil {
				return A6Status{}, err
			}
			r.ApprovedTerms = terms
		}
	}
	r.Config = c
	r.Revision++
	if err := s.persist(r); err != nil {
		return A6Status{}, errors.New("保存 A6 配置失败，请检查 data 目录权限")
	}
	s.status = A6Status{}
	s.next = 0
	return s.snapshot(), nil
}

func sameOffline(owned *a6Health, h a6Health) bool {
	return owned != nil && owned.Disabled != nil && h.state() == "offline" && owned.ID == h.ID && owned.Status == h.Status && *owned.Disabled == *h.Disabled
}

func (s *A6Service) Start(ctx context.Context) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.tick(ctx, time.Now().Unix())
			}
		}
	}()
	return func() { cancel(); <-done }
}

func (s *A6Service) tick(ctx context.Context, now int64) {
	if !s.mu.TryLock() {
		return
	}
	defer s.mu.Unlock()
	r := s.record
	c := r.Config
	if s.loadErr != nil || r.Pending || (!c.AutoOffline && !c.AutoRestore) || now < s.next || now < s.retryAt {
		return
	}
	s.next = now + int64(c.Interval)
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	if s.status.Checked > 0 && now-s.status.Checked > int64(c.Interval*2) {
		s.status.Count = 0
	}
	s.status.Checked = now
	if err := s.check(ctx, now); err != nil {
		s.status.Count, s.status.Target, s.status.Message = 0, "", err.Error()
		var upstream *a6Error
		if errors.As(err, &upstream) && (upstream.status == 429 || upstream.retry > 0) {
			s.retryAt = now + max(60, upstream.retry)
		}
	}
}

func (s *A6Service) check(ctx context.Context, now int64) error {
	r := s.record
	c, v := r.Config, &s.status
	v.State, v.Images, v.Eligible, v.Covered = "unknown", nil, 0, 0
	h, err := s.client.health(ctx, r.Key, c.Channel)
	if err != nil {
		return err
	}
	v.State = h.state()
	if r.Owned != nil && !sameOffline(r.Owned, h) {
		r.Owned = nil
		r.LastResult = "检测到外部状态变化，已取消自动恢复资格"
		if err = s.persist(r); err != nil {
			return errors.New("无法保存渠道状态，暂停操作")
		}
		return errors.New(r.LastResult)
	}
	if v.State == "blocked" {
		return errors.New("平台停用，不自动恢复")
	}
	if v.State == "offline" && r.Owned == nil {
		return errors.New("非本项目下架，不自动恢复")
	}
	if v.State == "offline" && !c.AutoRestore {
		return errors.New("本项目已下架，自动恢复关闭")
	}
	if v.State == "offline" && r.ApprovedTerms == "" {
		return errA6TermsChanged
	}
	if v.State == "online" && !c.AutoOffline {
		return errors.New("渠道在线，自动下架关闭")
	}
	// Count independent samples, not repeated reads of the dashboard's 30s cache.
	q, err := s.quota(ctx, true)
	if err != nil {
		return errors.New("读取额度失败，本轮不操作")
	}
	v.Images, v.Eligible, v.Covered = q.Combined, q.Eligible, q.Covered+q.PotentialCovered
	// Live account counts do not require a capacity estimate. A failed read
	// or an empty pool, unlike a successful but sparse sample, is not evidence.
	if q.Normal == 0 || q.HistoryUnavailable {
		return errors.New("正常账号池为空或额度历史不可用，本轮不操作")
	}
	lowAccounts := v.State == "online" && q.Eligible <= c.LowAccounts
	if !lowAccounts && (q.Combined == nil || v.Covered == 0) {
		if v.State == "online" {
			return errors.New("账号数未达到下架阈值，剩余张数样本不足")
		}
		return errors.New("剩余张数样本不足，暂不恢复")
	}
	if now-r.LastWrite < int64(c.Cooldown)*60 {
		return errors.New("处于操作保护间隔，等待下一轮检查")
	}
	target, checks := "offline", c.LowChecks
	if v.State == "online" {
		if !lowAccounts && *q.Combined > c.LowImages {
			return errors.New("渠道在线，未达到下架阈值")
		}
		if !lowAccounts && v.Covered*100 < q.Eligible*80 {
			return errors.New("额度覆盖不足 80%，不按剩余张数下架")
		}
	} else {
		target, checks = "online", c.HighChecks
		if *q.Combined < c.HighImages || v.Covered < c.HighAccounts {
			return errors.New("等待剩余张数和已覆盖账号数同时恢复")
		}
	}
	if v.Target != target {
		v.Target, v.Count = target, 0
	}
	v.Count++
	v.Message = fmt.Sprintf("连续确认 %d / %d 次", v.Count, checks)
	if v.Count < checks {
		return nil
	}
	v.Count, v.Target = 0, ""
	return s.transition(ctx, h, target, now)
}

func (s *A6Service) version(ctx context.Context) (int64, error) {
	rows, err := s.client.channels(ctx, s.record.Key)
	if err != nil {
		return 0, err
	}
	for _, item := range rows {
		if item.ID == s.record.Config.Channel && item.Updated > 0 {
			return item.Updated, nil
		}
	}
	return 0, errors.New("无法核对渠道修改时间，请人工检查")
}

func (s *A6Service) transition(ctx context.Context, before a6Health, target string, now int64) error {
	r := s.record
	id := r.Config.Channel
	var preview string
	if target == "online" {
		if !sameOffline(r.Owned, before) || r.ApprovedTerms == "" {
			return errors.New("未获恢复授权")
		}
		version, err := s.version(ctx)
		if err != nil {
			return err
		}
		if version != r.ChannelVersion {
			r.Owned = nil
			r.LastResult = "渠道已被外部修改，取消自动恢复资格"
			if err = s.persist(r); err != nil {
				return errors.New("保存渠道状态失败")
			}
			return errors.New(r.LastResult)
		}
		preview, err = s.client.preview(ctx, r.Key, id, r.ApprovedTerms)
		if err != nil {
			if errors.Is(err, errA6TermsChanged) {
				r.ApprovedTerms = ""
				if saveErr := s.persist(r); saveErr != nil {
					return errors.New("无法保存报价变更状态，已暂停本轮恢复")
				}
			}
			return err
		}
	}
	// Quota reads and preview may take several seconds. Do not take credit
	// for an offline transition made by the merchant during that window.
	latest, err := s.client.health(ctx, r.Key, id)
	if err != nil {
		return err
	}
	if latest.state() != before.state() || (target == "online" && !sameOffline(r.Owned, latest)) {
		s.status.State = latest.state()
		return errors.New("渠道状态已变化，取消本次操作")
	}
	// Write-ahead marker: a timeout or crash must not lead to duplicate writes or
	// automatic recovery of an offline channel with ambiguous ownership.
	batch := "chat2-" + uuid.NewString()
	r.LastWrite, r.Pending, r.Operation = now, true, fmt.Sprintf("%s-C%d", batch, id)
	r.LastResult = "等待 A6 确认：" + target
	if err := s.persist(r); err != nil {
		return errors.New("无法保存操作记录，未提交渠道变更")
	}
	if err := s.client.change(ctx, r.Key, id, batch, target, preview); err != nil {
		var e *a6Error
		if errors.As(err, &e) && e.status >= 400 && e.status < 500 && e.status != 408 {
			r.Pending = false
		}
		r.LastResult = err.Error()
		if saveErr := s.persist(r); saveErr != nil {
			return errors.New("写入结果未能保存，请人工核对")
		}
		return err
	}
	h, err := s.client.health(ctx, r.Key, id)
	if err != nil {
		return err
	}
	s.status.State = h.state()
	if h.state() != target {
		return errors.New("变更后的渠道状态不匹配，请人工核对")
	}
	if target == "offline" {
		r.ChannelVersion, err = s.version(ctx)
		if err != nil {
			return err
		}
		r.Owned = &h
		r.LastResult = "已自动下架渠道"
	} else {
		r.Owned = nil
		r.LastResult = "已自动恢复渠道"
	}
	r.Pending = false
	if err = s.persist(r); err != nil {
		return errors.New("保存渠道变更失败，请人工核对")
	}
	s.status.Message = r.LastResult
	return nil
}
