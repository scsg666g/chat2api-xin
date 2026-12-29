package handler

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

func TestRequestConcurrencyChangesWhileRequestsRun(t *testing.T) {
	t.Setenv("CHATGPT2API_AUTH_KEY", "test-key")
	path := filepath.Join(t.TempDir(), "config.yaml")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	limiter := service.NewRequestLimiter(cfg)
	router := gin.New()
	admin := router.Group("/api")
	NewSystemHandler(cfg, nil, limiter).RegisterRoutes(admin)
	tasks := service.NewTaskService(nil, nil, cfg, limiter)
	api := router.Group("/api", func(c *gin.Context) {
		c.Set("identity", service.Identity{})
	})
	NewTaskHandler(tasks, nil, nil, cfg).RegisterRoutes(api)
	inference := router.Group("/v1", LimitInferenceRequests(limiter))
	started := make(chan struct{}, 4)
	release := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
	inference.POST("/hold", func(c *gin.Context) {
		c.Header("Content-Type", "text/event-stream")
		c.Status(http.StatusOK)
		c.Writer.Flush()
		started <- struct{}{}
		if c.Query("which") == "second" {
			<-release[1]
		} else {
			<-release[0]
		}
	})
	inference.POST("/check", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	router.GET("/version", func(c *gin.Context) { c.Status(http.StatusOK) })

	request := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		return res
	}
	set := func(value string, want int) {
		t.Helper()
		res := request(http.MethodPost, "/api/settings", `{"request_concurrency":`+value+`}`)
		if res.Code != want {
			t.Fatalf("save %s: got %d, want %d (%s)", value, res.Code, want, res.Body.String())
		}
	}
	wait := func(ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(3 * time.Second):
			t.Fatal("request did not reach the expected stage")
		}
	}
	var released [2]bool
	finish := func(i int) {
		if !released[i] {
			close(release[i])
			released[i] = true
		}
	}
	defer finish(0)
	defer finish(1)
	done := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
	if cfg.RequestConcurrencyLimit() != 0 {
		t.Fatal("an existing deployment without the setting should be unlimited")
	}
	go func() {
		request(http.MethodPost, "/v1/hold", "")
		close(done[0])
	}()
	wait(started)
	go func() {
		request(http.MethodPost, "/v1/hold?which=second", "")
		close(done[1])
	}()
	wait(started)

	set("1", http.StatusOK)
	for _, probe := range []struct{ path, body string }{
		{"/v1/check", ""}, {"/api/tasks/image-generation", `{"prompt":"draw"}`},
	} {
		res := request(http.MethodPost, probe.path, probe.body)
		wantCode := "project_concurrency_limit"
		if strings.HasPrefix(probe.path, "/v1/") {
			wantCode = "rate_limited"
		}
		if res.Code != http.StatusTooManyRequests || !strings.Contains(res.Body.String(), wantCode) || !strings.Contains(res.Body.String(), "请求总并发已达上限，请稍后重试") {
			t.Fatalf("project limit not enforced on %s: %d %s", probe.path, res.Code, res.Body.String())
		}
	}
	if res := request(http.MethodGet, "/version", ""); res.Code != http.StatusOK {
		t.Fatal("project limit blocked a health check")
	}

	finish(0)
	wait(done[0])
	if res := request(http.MethodPost, "/v1/check", ""); res.Code != http.StatusTooManyRequests {
		t.Fatal("new work was admitted while the reduced limit was still reached")
	}
	set("2", http.StatusOK)
	if res := request(http.MethodPost, "/v1/check", ""); res.Code != http.StatusNoContent {
		t.Fatal("new work was rejected after raising the limit")
	}
	for _, invalid := range []string{"-1", "1.5", "null", `"2"`} {
		set(invalid, http.StatusBadRequest)
	}
	if cfg.RequestConcurrencyLimit() != 2 {
		t.Fatal("invalid settings changed the live limit")
	}
	reloaded, err := config.Load(path)
	if err != nil || reloaded.RequestConcurrencyLimit() != 2 {
		t.Fatalf("settings did not persist: %v", err)
	}
	set("0", http.StatusOK)
	finish(1)
	wait(done[1])
}

func TestQueueSettingsAndHTTPTimeout(t *testing.T) {
	t.Setenv("CHATGPT2API_AUTH_KEY", "test-only")
	path := filepath.Join(t.TempDir(), "config.yaml")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	l := service.NewRequestLimiter(cfg)
	router := gin.New()
	NewSystemHandler(cfg, nil, l).RegisterRoutes(router.Group("/api"))
	router.POST("/hold", LimitInferenceRequests(l), func(c *gin.Context) { c.Status(http.StatusNoContent) })
	post := func(path, body string) *httptest.ResponseRecorder {
		res := httptest.NewRecorder()
		router.ServeHTTP(res, httptest.NewRequest("POST", path, strings.NewReader(body)))
		return res
	}
	if r := post("/api/settings", `{"request_concurrency":1,"request_queue_size":1,"request_queue_timeout_secs":1}`); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	for _, body := range []string{`{"request_queue_size":-1}`, `{"request_queue_size":1.1}`, `{"request_queue_size":null}`, `{"request_queue_timeout_secs":3601}`, `{"request_concurrency":5,"request_queue_timeout_secs":0}`} {
		if r := post("/api/settings", body); r.Code != 400 {
			t.Fatal(body, r.Code)
		}
	}
	disk, err := config.Load(path)
	if err != nil || disk.Limits() != cfg.Limits() || cfg.Limits().RequestConcurrency != 1 {
		t.Fatal("invalid settings persisted", err)
	}
	initial, err := l.Reserve()
	if err != nil {
		t.Fatal(err)
	}
	defer initial.Release()
	if r := post("/hold", ""); r.Code != 429 || !strings.Contains(r.Body.String(), "project_queue_timeout") {
		t.Fatal(r.Code, r.Body.String())
	}
	result := make(chan int, 1)
	reader, writer := io.Pipe()
	go func() {
		res := httptest.NewRecorder()
		router.ServeHTTP(res, httptest.NewRequest("POST", "/hold", reader))
		result <- res.Code
	}()
	// A pipe write completes only after the handler reserves its queue position.
	if _, err := writer.Write([]byte("body")); err != nil {
		t.Fatal(err)
	}
	writer.Close()
	if r := post("/hold", ""); r.Code != 429 || !strings.Contains(r.Body.String(), "project_queue_full") || !strings.Contains(r.Body.String(), "请求总并发已达上限，请稍后重试") {
		t.Fatal(r.Code, r.Body.String())
	}
	if r := post("/api/settings", `{"request_concurrency":2}`); r.Code != 200 {
		t.Fatal(r.Code)
	}
	if code := <-result; code != 204 {
		t.Fatal("hot reload did not wake queued request", code)
	}
}
