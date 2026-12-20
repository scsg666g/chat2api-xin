package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

func TestDeleteLogsByDateRange(t *testing.T) {
	repo, err := repository.Open("sqlite:///" + filepath.ToSlash(filepath.Join(t.TempDir(), "logs.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	for i, timestamp := range []string{
		"2026-12-08T23:59:59+08:00",
		"2026-12-09T00:00:00+08:00",
		"2026-12-09T18:00:00+08:00",
		"2026-12-10T23:59:59+08:00",
		"2026-12-11T00:00:00+08:00",
	} {
		stamp, err := time.Parse(time.RFC3339, timestamp)
		if err != nil {
			t.Fatal(err)
		}
		item := repository.Log{ID: timestamp, Time: stamp, Summary: "test", Detail: map[string]any{"status": "success"}}
		if err := repo.SaveLog(context.Background(), item); err != nil {
			t.Fatalf("insert log %d: %v", i, err)
		}
	}

	router := gin.New()
	NewLogHandler(service.NewLogService(repo), nil).RegisterRoutes(router.Group("/api"))
	request := func(method, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(recorder, req)
		if recorder.Code != status {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, recorder.Code, status, recorder.Body)
		}
		return recorder
	}
	list := func(path string, wantTotal, wantItems int) {
		t.Helper()
		response := request(http.MethodGet, path, "", http.StatusOK)
		var body struct {
			Total int           `json:"total"`
			Items []LogResponse `json:"items"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.Total != wantTotal || len(body.Items) != wantItems {
			t.Fatalf("list %s: got %d total and %d listed, want %d and %d", path, body.Total, len(body.Items), wantTotal, wantItems)
		}
	}

	const rangeQuery = "/api/logs?start_date=2026-12-09&end_date=2026-12-10&page_size=1"
	const deletePath = "/api/logs/delete-range"
	const dates = `{"start_date":"2026-12-09","end_date":"2026-12-10"}`
	list(rangeQuery, 3, 1)
	for _, body := range []string{
		`{}`,
		`{"start_date":"2026-12-09"}`,
		`{"start_date":"2026-12-10","end_date":"2026-12-09"}`,
		`{"start_date":"2026-02-30","end_date":"2026-12-10"}`,
	} {
		request(http.MethodPost, deletePath, body, http.StatusBadRequest)
	}
	list("/api/logs", 5, 5)
	for _, want := range []int64{3, 0} {
		response := request(http.MethodPost, deletePath, dates, http.StatusOK)
		var body struct {
			Removed int64 `json:"removed"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.Removed != want {
			t.Fatalf("got %d deleted logs, want %d", body.Removed, want)
		}
	}
	list(rangeQuery, 0, 0)
	list("/api/logs", 2, 2)
}

func TestFilteredLogSelection(t *testing.T) {
	repo, err := repository.Open("sqlite:///" + filepath.ToSlash(filepath.Join(t.TempDir(), "selection.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	router := gin.New()
	NewLogHandler(service.NewLogService(repo), nil).RegisterRoutes(router.Group("/api"))
	stamp := time.Date(2026, 12, 18, 11, 0, 0, 0, time.UTC)
	save := func(id, status string, when time.Time) {
		t.Helper()
		d := map[string]any{"status": status}
		if id == "legacy" {
			d["error_code"] = "content_policy_violation"
		}
		if err := repo.SaveLog(t.Context(), repository.Log{ID: id, Time: when, Detail: d}); err != nil {
			t.Fatal(err)
		}
	}
	save("legacy", "failed", stamp)
	save("bad", "failed", stamp)
	save("running", "running", stamp)
	save("yesterday", "blocked", stamp.Add(-24*time.Hour))
	for i := 0; i < 12; i++ {
		save(fmt.Sprintf("blocked-%02d", i), "blocked", stamp)
	}
	req := func(method, path string, body any, code int) map[string]any {
		t.Helper()
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(method, "/api/logs"+path, strings.NewReader(string(b))))
		if w.Code != code {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		var data map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil {
			t.Fatal(err)
		}
		return data
	}
	const days = "?start_date=2026-12-18&end_date=2026-12-18"
	byDay := map[string]any{"start_date": "2026-12-18", "end_date": "2026-12-18", "status": "blocked"}
	req("GET", "?status=unknown", nil, 400)
	req("GET", "?start_date=2026-02-30", nil, 400)
	req("GET", "?start=2026-12-18T10:00:00Z", nil, 400)
	if d := req("GET", "?start=2026-12-18T10:00:00Z&end=2026-12-18T12:00:00Z&status=failed", nil, 200); d["total"] != float64(1) {
		t.Fatal(d)
	}
	page := req("GET", days+"&status=blocked&page_size=10&page=2", nil, 200)
	counts := page["counts"].(map[string]any)
	if counts["all"] != float64(15) || counts["failed"] != float64(1) || page["total"] != float64(13) || len(page["items"].([]any)) != 3 {
		t.Fatal(page)
	}
	set := req("POST", "/select", byDay, 200)
	if set["count"] != float64(13) {
		t.Fatal(set)
	}
	token := set["selection"].(string)
	save("late", "blocked", stamp.Add(-time.Minute))
	save("running", "blocked", stamp)
	view := req("GET", days+"&status=blocked&selection="+token, nil, 200)
	if len(view["selected_ids"].([]any)) != 13 || view["total"] != float64(15) {
		t.Fatal(view)
	}
	body := map[string]any{"selection": token, "excluded": []string{"blocked-00"}, "count": 12}
	req("POST", "/delete", body, 409)
	body["filter"] = byDay
	if d := req("POST", "/delete", body, 200); d["removed"] != float64(12) {
		t.Fatal(d)
	}
	req("POST", "/delete", body, 409)
	for _, id := range []string{"bad", "running", "blocked-00", "late", "yesterday"} {
		if _, err := repo.RequestLog(t.Context(), id); err != nil {
			t.Fatalf("lost %s: %v", id, err)
		}
	}
	save("active", "running", stamp)
	manual := map[string]any{"ids": []string{"active", "bad", "late", "yesterday"}, "filter": byDay}
	if d := req("POST", "/delete", manual, 200); d["removed"] != float64(1) {
		t.Fatal(d)
	}
	if d := req("POST", "/delete", map[string]any{"ids": []string{"active", "bad"}}, 200); d["removed"] != float64(1) {
		t.Fatal(d)
	}
	if d := req("POST", "/delete-range", map[string]any{"start_date": "2026-12-18", "end_date": "2026-12-18"}, 200); d["removed"] != float64(2) {
		t.Fatal(d)
	}
	if _, err := repo.RequestLog(t.Context(), "active"); err != nil {
		t.Fatal("running log removed", err)
	}
}
