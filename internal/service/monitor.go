package service

import (
	"context"
	"log"
	"sort"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/upstream"
)

var Beijing = time.FixedZone("CST", 8*3600)

func dayStart(t time.Time) int64 {
	y, m, d := t.In(Beijing).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, Beijing).Unix()
}

type RequestInfo struct {
	Kind   string `json:"kind"`
	Source string `json:"source"`
	Model  string `json:"model"`
}

type LiveRequest struct {
	progress
	RequestInfo
	Conversations []LiveConversation `json:"conversations,omitempty"`
	Selections    []LiveSelection    `json:"live_selections,omitempty"`
	Started       int64              `json:"started"`
	Deadline      int64              `json:"deadline,omitempty"`
}

type LiveConversation struct {
	upstream.ConversationState
	Position int `json:"position"`
}

type MonitorSnapshot struct {
	config.RequestLimits
	Now          int64                  `json:"now"`
	Running      []LiveRequest          `json:"running"`
	Waiting      []LiveRequest          `json:"waiting"`
	Today        repository.QueueMinute `json:"today"`
	StorageError string                 `json:"storage_error,omitempty"`
}

// All fields are protected by the limiter lock. Neither disk I/O nor chart
// aggregation runs under that lock. A single writer owns the database batches.
type queueStats struct {
	minutes      map[int64]*repository.QueueMinute
	dirty        map[int64]bool
	records      []repository.QueueRecord
	storageError string
}

func (s *queueStats) bucket(t time.Time) *repository.QueueMinute {
	key := t.Truncate(time.Minute).Unix()
	if s.minutes[key] == nil {
		s.minutes[key] = &repository.QueueMinute{Minute: key}
	}
	s.dirty[key] = true
	return s.minutes[key]
}

func (l *RequestLimiter) peakLocked(now time.Time) {
	b := l.stats.minutes[now.Truncate(time.Minute).Unix()]
	if b != nil && b.Active >= len(l.running) && b.Waiting >= l.pending.Len() {
		return
	}
	b = l.stats.bucket(now)
	b.Active = max(b.Active, len(l.running))
	b.Waiting = max(b.Waiting, l.pending.Len())
}

func (l *RequestLimiter) recordLocked(id string, info RequestInfo, entered time.Time, wait time.Duration, result string) {
	b := l.stats.bucket(entered)
	switch result {
	case "granted":
		b.Granted++
	case "timeout":
		b.Timeout++
	case "cancelled":
		b.Cancelled++
	case "full":
		b.Full++
	case "limited":
		b.Limited++
	}
	if len(l.stats.records) >= 10000 {
		l.stats.storageError = "排队记录缓冲已满，部分明细未保存"
		return
	}
	l.stats.records = append(l.stats.records, repository.QueueRecord{RequestID: id, Entered: entered.UnixMilli(), Kind: info.Kind, Source: info.Source, Model: info.Model, Result: result, WaitMS: max(0, wait.Milliseconds())})
}

func (r *Reservation) finishLocked(result string, now time.Time) {
	if r.entered.IsZero() || r.recorded {
		return
	}
	r.recorded = true
	if result == "granted" {
		now = r.started
	}
	r.limiter.recordLocked(r.ID, r.info, r.entered, now.Sub(r.entered), result)
}

func (l *RequestLimiter) Counts() (int, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.pending.Len(), l.config.Limits().QueueSize
}

func (l *RequestLimiter) Snapshot() MonitorSnapshot {
	l.mu.Lock()
	now := time.Now()
	day := dayStart(now)
	l.peakLocked(now)
	out := MonitorSnapshot{
		RequestLimits: l.config.Limits(), Now: now.UnixMilli(),
		Running:      make([]LiveRequest, 0, len(l.running)),
		Waiting:      make([]LiveRequest, 0, l.pending.Len()),
		StorageError: l.stats.storageError,
	}
	for r := range l.running {
		item := LiveRequest{progress: r.progress, RequestInfo: r.info, Started: r.started.UnixMilli()}
		item.Selections = r.liveSelections()
		for i, trace := range r.conversations {
			if trace != nil {
				item.Conversations = append(item.Conversations, LiveConversation{ConversationState: trace.Snapshot(), Position: i})
			}
		}
		out.Running = append(out.Running, item)
	}
	for e := l.pending.Front(); e != nil; e = e.Next() {
		r := e.Value.(*Reservation)
		out.Waiting = append(out.Waiting, LiveRequest{progress: r.progress, RequestInfo: r.info, Started: r.entered.UnixMilli(), Deadline: r.deadline.UnixMilli()})
	}
	for key, b := range l.stats.minutes {
		if key < day {
			continue
		}
		mergeQueue(&out.Today, *b)
	}
	l.mu.Unlock()
	sort.Slice(out.Running, func(i, j int) bool { return out.Running[i].Started < out.Running[j].Started })
	return out
}

func mergeQueue(sum *repository.QueueMinute, b repository.QueueMinute) {
	sum.Active = max(sum.Active, b.Active)
	sum.Waiting = max(sum.Waiting, b.Waiting)
	sum.Queued += b.Queued
	sum.Granted += b.Granted
	sum.Timeout += b.Timeout
	sum.Cancelled += b.Cancelled
	sum.Full += b.Full
	sum.Limited += b.Limited
}

// Start before serving requests; stop after HTTP shutdown and before repo.Close.
func (l *RequestLimiter) StartMonitor(repo *repository.Repository) (func(), error) {
	rows, err := repo.QueueMinutes(context.Background(), dayStart(time.Now()))
	if err != nil {
		return nil, err
	}
	for i := range rows {
		l.stats.minutes[rows[i].Minute] = &rows[i]
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()
		var lastDay int64
		for {
			final := false
			select {
			case <-ticker.C:
			case <-stop:
				final = true
			}
			now := time.Now()
			day := dayStart(now)
			var prune int64
			if day != lastDay {
				prune = day - 29*86400
			}
			if err := l.flushQueue(repo, now, prune); err != nil {
				log.Printf("保存排队统计失败: %v", err)
			} else {
				lastDay = day
			}
			if final {
				return
			}
		}
	}()
	return func() { close(stop); <-done }, nil
}

func (l *RequestLimiter) flushQueue(repo *repository.Repository, now time.Time, prune int64) error {
	l.mu.Lock()
	s := &l.stats
	l.peakLocked(now)
	if len(s.dirty) == 0 && len(s.records) == 0 && prune == 0 {
		l.mu.Unlock()
		return nil
	}
	batch := make([]repository.QueueMinute, 0, len(s.dirty))
	for k := range s.dirty {
		batch = append(batch, *s.minutes[k])
	}
	clear(s.dirty)
	records := s.records
	s.records = nil
	l.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := repo.SaveQueue(ctx, batch, records, prune)
	l.mu.Lock()
	defer l.mu.Unlock()
	if err != nil {
		for _, b := range batch {
			s.dirty[b.Minute] = true
		}
		for i := range records {
			records[i].ID = 0
		}
		s.records = append(records, s.records...)
		s.storageError = "排队数据暂未写入数据库，正在重试"
		return err
	}
	s.storageError = ""
	cutoff := dayStart(now) - 3600
	for k := range s.minutes {
		if k < cutoff && !s.dirty[k] {
			delete(s.minutes, k)
		}
	}
	return nil
}

type QueuePeak struct {
	Minute   int64 `json:"minute"`
	Active   int   `json:"active"`
	Waiting  int   `json:"waiting"`
	Observed bool  `json:"observed"`
}

func (p *QueuePeak) add(row repository.QueueMinute) {
	p.Active = max(p.Active, row.Active)
	p.Waiting = max(p.Waiting, row.Waiting)
	p.Observed = true
}

func (l *RequestLimiter) Trend(ctx context.Context, repo *repository.Repository, window, step time.Duration) ([]QueuePeak, error) {
	now := time.Now()
	width := int64(step / time.Second)
	n := int(window / step)
	start := now.Truncate(step).Unix() - int64(n-1)*width
	rows, err := repo.QueueMinutes(ctx, start)
	if err != nil {
		return nil, err
	}
	result := make([]QueuePeak, n)
	for i := range result {
		result[i].Minute = start + int64(i)*width
	}
	for _, row := range rows {
		if i := (row.Minute - start) / width; i < int64(n) {
			result[i].add(row)
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.peakLocked(now)
	for k, b := range l.stats.minutes {
		if k >= start && k < start+int64(n)*width {
			i := (k - start) / width
			result[i].add(*b)
		}
	}
	return result, nil
}
