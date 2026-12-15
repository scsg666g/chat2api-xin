package handler

import (
	"context"
	"encoding/json"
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
	NewLogHandler(service.NewLogService(repo)).RegisterRoutes(router.Group("/api"))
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
