package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/upstream"
)

func TestUnspecifiedImageRefusal(t *testing.T) {
	for _, text := range []string{
		"很抱歉，我无法完成这项修改。",
		"我不能协助处理这个请求。",
		"Sorry, I can’t help with this edit.",
		"I cannot assist with that request.",
	} {
		r := upstream.ImageReplyText{Assistant: true, Status: "finished_successfully", Finish: "stop", Text: text}
		fields := map[string]any{}
		err := (imageReply{}).classifyFinalText(r, upstream.ErrImageNotGenerated, fields)
		failure := newImageError(withImageReply(err, text, "AI 最终回复"))
		if fields["classification_source"] != unspecifiedRefusal || failure.Status != 502 ||
			failure.Code != "image_not_generated" || imageRetryable(failure) || fields["policy_source"] != nil {
			t.Errorf("%s: %+v %v", text, failure, fields)
		}
		if _, source := failure.publicHint(); source != "智能分类 · 模型拒绝执行" {
			t.Errorf("unexpected hint %q", source)
		}
		r.Partial = true
		if err := (imageReply{}).classifyFinalText(r, upstream.ErrImageNotGenerated, nil); err != upstream.ErrImageNotGenerated {
			t.Fatal("partial reply classified", err)
		}
	}
	for _, text := range []string{
		"图片上写着：抱歉，我无法完成这项修改。",
		"抱歉，我无法生成图片，当前服务不可用。",
		"我不能完成吗？", "我目前无法生成图片。", "I cannot edit because of a technical error.",
		"Caption: I can't help with this.", "抱歉，请上传参考图。",
	} {
		if declinedImageAction(text) {
			t.Errorf("false refusal: %s", text)
		}
	}
}

func TestImageProgressSnapshotsAndMetrics(t *testing.T) {
	cfg, limiter := queueFixture(t, 1, 60)
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "progress.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	slot, err := limiter.ReserveRequest(RequestInfo{Kind: "/v1/images/edits"})
	if err != nil {
		t.Fatal(err)
	}
	defer slot.Release()
	call := NewLogService(repo).NewCallLog(slot.Context(), Identity{}, "test", "test", "", "", time.Now())
	_, stop := (&AIService{config: cfg}).imagePlan(slot.Context(), call, 1)
	defer stop()
	defer call.FinishIfRunning()
	call.Update(map[string]any{"queue_ms": int64(125)})
	read := func() repository.Log {
		row, err := repo.RequestLog(t.Context(), slot.ID)
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	call.Add("请求上游对话", nil)
	fields := map[string]any{}
	recordConnectionReset(fields, errors.New("model says connection reset by peer"))
	if len(fields) != 0 {
		t.Fatal("untrusted text counted as a socket error")
	}
	reset := fmt.Errorf("sensitive URL: %w", &net.OpError{Op: "read", Err: syscall.ECONNRESET})
	recordConnectionReset(fields, reset)
	if imageLogError(newImageError(reset)) != connectionResetLabel {
		t.Fatal("network details leaked")
	}
	call.Add("上游对话失败", fields)
	call.Add("开始轮询上游图片", nil)
	if got := read().Detail["stage"]; got != "请求上游对话" {
		t.Fatal("burst was not coalesced", got)
	}
	deadline := time.Now().Add(4 * time.Second)
	for read().Detail["stage"] != "开始轮询上游图片" {
		if time.Now().After(deadline) {
			t.Fatal("last progress was not flushed during a wait")
		}
		time.Sleep(20 * time.Millisecond)
	}
	call.Add("图片查询结束", map[string]any{"classification_source": unspecifiedRefusal})
	call.Save("调用失败", "failed", map[string]any{"error_code": "image_not_generated"})
	call.Add("late", nil)
	time.Sleep(1100 * time.Millisecond)
	row := read()
	if row.Status != "failed" || len(row.Detail["events"].([]any)) != 6 || row.Detail["connection_resets"] != 1.0 || row.Detail["text_refusals"] != 1.0 {
		t.Fatal("final log incomplete or overwritten", row)
	}
	metrics, err := repo.ImageMetrics(t.Context(), 0)
	if err != nil || len(metrics) != 1 {
		t.Fatal(metrics, err)
	}
	q := SummarizeImages(metrics)
	if q.ConnectionResets != 1 || q.TextRefusals != 1 || q.QueuedRequests != 1 || q.QueueWaitMS != 125 {
		t.Fatal(q)
	}
}

func TestImageInterruptionBudgets(t *testing.T) {
	result, cancel := context.WithTimeoutCause(t.Context(), time.Minute, ErrImageBudget)
	defer cancel()
	generate, stop := context.WithTimeoutCause(result, -time.Second, ErrImageBudget)
	defer stop()
	p := imagePlan{result: result, generate: generate}
	fields := map[string]any{}
	p.recordInterruption(fields, "request_budget_exceeded")
	if fields["interruption_cause"] != "生成阶段预算耗尽" || fields["generation_remaining_ms"] != int64(0) ||
		fields["result_remaining_ms"].(int64) <= 0 || fields["interrupted_at_ms"] == nil {
		t.Fatal(fields)
	}
}

func TestFinalCallLogRecoversMissingInsert(t *testing.T) {
	path := filepath.Join(t.TempDir(), "recover.db")
	repo, err := repository.Open("sqlite:///" + path)
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TRIGGER fail_write BEFORE INSERT ON logs BEGIN SELECT RAISE(FAIL,'test'); END"); err != nil {
		t.Fatal(err)
	}
	started := time.Now().Truncate(time.Second)
	call := NewLogService(repo).NewCallLog(t.Context(), Identity{}, "test", "model", "", "", started)
	if _, err := db.Exec("DROP TRIGGER fail_write"); err != nil {
		t.Fatal(err)
	}
	call.Save("调用失败", "failed", map[string]any{"error_code": "image_not_generated"})
	call.FinishIfRunning()
	row, err := repo.RequestLog(t.Context(), call.id)
	if err != nil || row.Status != "failed" || !row.Time.Equal(started) || row.Detail["error_code"] != "image_not_generated" ||
		len(row.Detail["events"].([]any)) != 2 {
		t.Fatal(row, err)
	}
}
