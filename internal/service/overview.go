package service

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
)

type OverviewService struct {
	repo           *repository.Repository
	config         *config.Config
	callsMu        sync.Mutex
	calls          map[string]CallOverview
	quotaMu        sync.Mutex
	quota          *QuotaOverview
	history        *repository.ImageHistory
	historyRetryAt time.Time
	systemMu       sync.Mutex
	system         *SystemOverview
}

type CallCounts struct {
	Blocked           int      `json:"blocked"`
	Invalid           int      `json:"invalid"`
	FailureRate       *float64 `json:"failure_rate"`
	Partial           int      `json:"partial"`
	Total             int      `json:"total"`
	Success           int      `json:"success"`
	Failed            int      `json:"failed"`
	TechnicalFailed   int      `json:"technical_failed"`
	Running           int      `json:"running"`
	Interrupted       int      `json:"interrupted"`
	SuccessRate       *float64 `json:"success_rate"`
	AverageDurationMS *float64 `json:"average_duration_ms"`
	durationMS        float64
}

type CallBucket struct {
	Time time.Time `json:"time"`
	CallCounts
}

type ModelCalls struct {
	Model string `json:"model"`
	CallCounts
}

type CallOverview struct {
	SampledAt time.Time    `json:"sampled_at"`
	Start     time.Time    `json:"start"`
	End       time.Time    `json:"end"`
	Summary   CallCounts   `json:"summary"`
	Trend     []CallBucket `json:"trend"`
	Models    []ModelCalls `json:"models"`
}

func NewOverviewService(repo *repository.Repository, cfg *config.Config) *OverviewService {
	return &OverviewService{repo: repo, config: cfg, calls: map[string]CallOverview{}}
}

func (counts *CallCounts) add(sample repository.CallSample) {
	counts.Total++
	if sample.Status == "failed" || sample.Status == "partial" {
		d := sample.FailureDetail
		code, _ := d["error_code"].(string)
		images, _ := d["project_failed_images"].(float64)
		if projectFailure(code, int(images)) || (code == "" && d["stage"] == "调用未正常结束") {
			counts.TechnicalFailed++
		}
	}
	switch sample.Status {
	case "success":
		counts.Success++
		counts.durationMS += sample.DurationMS
	case "partial":
		counts.Partial++
		counts.durationMS += sample.DurationMS
	case "failed":
		counts.Failed++
		counts.durationMS += sample.DurationMS
	case "blocked":
		counts.Blocked++
		counts.durationMS += sample.DurationMS
	case "invalid":
		counts.Invalid++
		counts.durationMS += sample.DurationMS
	case "running":
		counts.Running++
	case "interrupted":
		counts.Interrupted++
	}
}

func (counts *CallCounts) finish() {
	completed := counts.Success + counts.TechnicalFailed
	if completed > 0 {
		rate := float64(counts.Success) * 100 / float64(completed)
		counts.SuccessRate = &rate
		failed := float64(counts.TechnicalFailed) * 100 / float64(completed)
		counts.FailureRate = &failed
	}
	if measured := counts.Success + counts.Failed + counts.Partial + counts.Blocked + counts.Invalid; measured > 0 {
		average := counts.durationMS / float64(measured)
		counts.AverageDurationMS = &average
	}
}

func (s *OverviewService) Calls(ctx context.Context, period string, refresh bool) (CallOverview, error) {
	s.callsMu.Lock()
	defer s.callsMu.Unlock()
	if cached, ok := s.calls[period]; ok && !refresh && time.Since(cached.SampledAt) < 30*time.Second {
		return cached, nil
	}
	window, step := 24*time.Hour, time.Hour
	if period == "7d" {
		window, step = 7*24*time.Hour, 6*time.Hour
	}
	now := time.Now()
	result := CallOverview{SampledAt: now, Start: now.Add(-window), End: now, Trend: make([]CallBucket, int(window/step)), Models: []ModelCalls{}}
	for index := range result.Trend {
		result.Trend[index].Time = result.Start.Add(time.Duration(index) * step)
	}
	samples, err := s.repo.CallSamples(ctx, result.Start, result.End)
	if err != nil {
		return result, err
	}
	// Image aliases are one model for the overview. The request name is
	// preserved in the call log for troubleshooting.
	imageModels := s.config.ImageModelNames()
	aliases := make(map[string]string, len(imageModels))
	for _, model := range imageModels[1:] {
		aliases[model] = imageModels[0]
	}
	models := map[string]*ModelCalls{}
	for _, sample := range samples {
		if sample.Time.Before(result.Start) || sample.Time.After(result.End) {
			continue
		}
		sample.Status = repository.HistoricalImageStatus(sample.Status, sample.FailureDetail)
		result.Summary.add(sample)
		index := min(int(sample.Time.Sub(result.Start)/step), len(result.Trend)-1)
		result.Trend[index].add(sample)
		model := sample.Model
		if primary, ok := aliases[model]; ok {
			model = primary
		}
		if models[model] == nil {
			models[model] = &ModelCalls{Model: model}
		}
		models[model].add(sample)
	}
	result.Summary.finish()
	for index := range result.Trend {
		result.Trend[index].finish()
	}
	for _, model := range models {
		model.finish()
		result.Models = append(result.Models, *model)
	}
	sort.Slice(result.Models, func(i, j int) bool {
		if result.Models[i].Total == result.Models[j].Total {
			return result.Models[i].Model < result.Models[j].Model
		}
		return result.Models[i].Total > result.Models[j].Total
	})
	s.calls[period] = result
	return result, nil
}
