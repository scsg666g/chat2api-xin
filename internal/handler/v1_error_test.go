package handler

import (
	"context"
	"encoding/json"
	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/basketikun/chatgpt2api/internal/upstream"
	"github.com/gin-gonic/gin"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestV1ErrorResponses(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("CHATGPT2API_AUTH_KEY", "local-audit")
	dir := t.TempDir()
	cfg, err := config.Load(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	repo, err := repository.Open("sqlite:///" + filepath.ToSlash(filepath.Join(dir, "demo.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	r := gin.New()
	r.Use(CORS, LimitBody(cfg), Compress())
	g := r.Group("/v1", Identity(service.NewAuthService(repo, "local-audit")), LimitInferenceRequests(service.NewRequestLimiter(cfg)))
	logs := service.NewLogService(repo)
	accounts := service.NewAccountService(repo, nil)
	ai := service.NewAIService(accounts, service.NewCatalogService(accounts, nil, cfg), nil, logs, nil, cfg)
	NewAIHandler(ai, logs, nil, nil, cfg).RegisterRoutes(g)
	r.NoRoute(Static("../../web"))
	for _, tc := range []struct {
		method, path, payload string
		status                int
		code                  string
	}{
		{"GET", "/v1/nonexistent", "", 404, "upstream_model_or_endpoint_not_found"},
		{"POST", "/v1/nonexistent", "{}", 404, "upstream_model_or_endpoint_not_found"},
		{"POST", "/v1/chat/completions", "", 401, "invalid_api_key"},
		{"POST", "/v1/chat/completions", "{}", 400, "invalid_request"},
		{"POST", "/v1/responses", "null", 400, "invalid_request"},
		{"POST", "/v1/messages", "{", 400, "invalid_request"},
		{"POST", "/v1/images/generations", `{"model":"missing-model","prompt":"cloud","stream":true}`, 404, "upstream_model_or_endpoint_not_found"},
		{"POST", "/v1/chat/completions", `{"prompt":"cloud","stream":true,"stream_options":{"include_usage":true}}`, 503, "merchant_temporarily_unavailable"},
		{"POST", "/v1/responses", `{"input":"cloud","stream":true}`, 503, "merchant_temporarily_unavailable"},
		{"POST", "/v1/messages", `{"messages":[{"role":"user","content":"cloud"}],"stream":true}`, 503, "merchant_temporarily_unavailable"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.payload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept-Encoding", "gzip")
		if tc.payload != "" {
			req.Header.Set("Authorization", "Bearer local-audit")
		}
		res := httptest.NewRecorder()
		r.ServeHTTP(res, req)
		var body struct {
			Type  string
			Error struct{ Code, Type, Message string }
		}
		if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil || res.Code != tc.status || body.Error.Type != tc.code || body.Error.Message == "" || strings.Contains(res.Body.String(), "usage") {
			t.Errorf("%s %s: %d %s", tc.method, tc.path, res.Code, res.Body)
		} else if tc.path == "/v1/messages" {
			if body.Type != "error" || body.Error.Code != "" {
				t.Errorf("unexpected Messages format: %s", res.Body)
			}
		} else if body.Error.Code != tc.code {
			t.Errorf("unexpected error: %s", res.Body)
		}
	}
}

func TestV1StreamFailure(t *testing.T) {
	for _, path := range []string{"/v1/messages", "/v1/responses", "/v1/chat/completions"} {
		res := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(res)
		c.Request = httptest.NewRequest("POST", path, nil)
		startSSE(c)
		writeError(c, 502, context.DeadlineExceeded)
		data := res.Body.String()
		if res.Code != 200 || !strings.Contains(data, `"type":"upstream_timeout"`) || strings.Contains(data, "[DONE]") || !strings.Contains(data, "data: ") {
			t.Fatal(path, data)
		}
		if path == "/v1/messages" {
			if !strings.Contains(data, "event: error") {
				t.Fatal(data)
			}
		} else if !strings.Contains(data, `"code":"upstream_timeout"`) {
			t.Fatal(data)
		}
	}
}

func TestV1UpstreamFailurePrivacy(t *testing.T) {
	res := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(res)
	c.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
	writeError(c, 502, &upstream.UpstreamHTTPError{StatusCode: 429, Body: "private"})
	if res.Code != 429 || strings.Contains(res.Body.String(), "private") || !strings.Contains(res.Body.String(), `"code":"rate_limited"`) {
		t.Fatal(res.Code, res.Body)
	}
}
