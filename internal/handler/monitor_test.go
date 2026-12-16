package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

func TestMonitorClearBoundedByFilterAndSnapshot(t *testing.T) {
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "monitor.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	l := service.NewRequestLimiter(&config.Config{})
	router := gin.New()
	role := "admin"
	RegisterMonitor(router.Group("/api", func(c *gin.Context) { c.Set("identity", service.Identity{Role: role}) }, Admin), l, repo)
	call := func(method, path string, status int) *httptest.ResponseRecorder {
		t.Helper()
		res := httptest.NewRecorder()
		router.ServeHTTP(res, httptest.NewRequest(method, "/api/monitor/"+path, nil))
		if res.Code != status {
			t.Fatalf("%s %s: %d %s", method, path, res.Code, res.Body.String())
		}
		return res
	}
	slot, err := l.Reserve()
	if err != nil {
		t.Fatal(err)
	}
	defer slot.Release()
	cancelPath := "requests/" + slot.ID + "/cancel"
	role = "user"
	call("POST", cancelPath, 403)
	call("GET", "quality?period=1h", 403)
	call("GET", "logs/"+slot.ID, 403)
	call("GET", "live", 403)
	call("DELETE", "records?scope=all&through=10", 403)
	role = "admin"
	call("GET", "quality?period=1h", 200)
	call("GET", "quality?period=bad", 400)
	call("GET", "logs/"+slot.ID, 404)
	call("POST", cancelPath, 200)
	if context.Cause(slot.Context()) != service.ErrAdminCancelled {
		t.Fatal("cancel did not reach worker")
	}
	call("POST", cancelPath, 409)
	for _, q := range []string{"", "?scope=all", "?through=1", "?through=1&scope=filtered", "?scope=all&through=1&result=full", "?scope=filtered&through=1&result=bad", "?scope=filtered&through=1&start=2026-12-15"} {
		call("DELETE", "records"+q, 400)
	}
	ctx := context.Background()
	midnight := time.Date(2026, 12, 15, 0, 0, 0, 0, service.Beijing).UnixMilli()
	insert := func(rows ...repository.QueueRecord) {
		t.Helper()
		if err := repo.SaveQueue(ctx, nil, rows, 0); err != nil {
			t.Fatal(err)
		}
	}
	insert(repository.QueueRecord{Entered: midnight - 1, Result: "full"}, repository.QueueRecord{Entered: midnight, Result: "timeout"}, repository.QueueRecord{Entered: midnight, Result: "full"}, repository.QueueRecord{Entered: midnight + 1, Result: "full"})
	query := "records?start=2026-12-15&end=2026-12-15&result=full"
	read := func(path string) repository.QueuePage {
		var page repository.QueuePage
		if err := json.Unmarshal(call("GET", path, 200).Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		return page
	}
	page := read(query + "&size=1&page=2")
	if page.Total != 2 || len(page.Items) != 1 || page.Through != 4 {
		t.Fatalf("page: %+v", page)
	}
	insert(repository.QueueRecord{Entered: midnight + 2, Result: "full"})
	call("DELETE", query+fmt.Sprintf("&through=%d&scope=filtered", page.Through), 200)
	if p := read("records"); p.Total != 3 || p.Items[0].ID != 5 || p.Items[1].ID != 2 || p.Items[2].ID != 1 {
		t.Fatalf("wrong scope %+v", p)
	}
	call("DELETE", "records?through=5&scope=all", 200)
	if p := read("records"); p.Total != 0 || p.Through != 0 || p.Items == nil {
		t.Fatal(p)
	}
	for _, path := range []string{"count", "live", "trend?period=1h", "trend?period=24h", "trend?period=7d"} {
		call("GET", path, 200)
	}
	call("GET", "trend?period=bad", 400)
}
