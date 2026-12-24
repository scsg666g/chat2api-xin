package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

func TestImageMultipartCleanup(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{"TMPDIR", "TEMP", "TMP"} {
		t.Setenv(key, dir)
	}
	for _, count := range []string{"1", "invalid", "11", "0", " 10 "} {
		var body bytes.Buffer
		w := multipart.NewWriter(&body)
		w.WriteField("prompt", "test")
		w.WriteField("n", count)
		for _, field := range []string{"image", "mask"} {
			part, err := w.CreateFormFile(field, field+".png")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := part.Write([]byte(field)); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/images/edits", &body)
		req.Header.Set("Content-Type", w.FormDataContentType())
		got, err := parseImageRequest(testContext(req.WithContext(t.Context())))
		want := map[string]int{"1": 1, "0": 1, " 10 ": 10}[count]
		if (err == nil) != (want != 0) || (err == nil && got.Count != want) {
			t.Fatalf("n=%s: %v", count, err)
		}
		if err == nil && (string(got.Images[0]) != "image" || string(got.Masks[0]) != "mask") {
			t.Fatal("missing image or mask")
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Fatalf("n=%s: leftover uploads %v, err=%v", count, entries, err)
		}
	}
}

func TestCompatibleImageCounts(t *testing.T) {
	for _, tc := range []struct {
		raw  any
		want int
	}{
		{nil, 1}, {0, 1}, {"0", 1}, {"", 1}, {" 02 ", 2}, {5, 5}, {10, 10}, {"10", 10},
		{-1, 0}, {11, 0}, {1.5, 0}, {"2.5", 0}, {false, 0}, {[]int{1}, 0}, {map[string]int{"n": 2}, 0},
		{"private-value", 0}, {"999999999999999999999999", 0},
	} {
		req, err := parseJSONImageRequest(t, "/v1/images/generations", map[string]any{"prompt": "test", "n": tc.raw})
		if tc.want == 0 {
			if err == nil || strings.Contains(err.Error(), "private-value") || imageParseError(nil, err).Param != "n" {
				t.Fatalf("n=%v: %v", tc.raw, err)
			}
		} else if err != nil || req.Count != tc.want {
			t.Fatalf("n=%v: got %d, %v", tc.raw, req.Count, err)
		}
	}
	if _, err := parseJSONImageRequest(t, "/v1/images/generations", map[string]any{"prompt": "test", "output_format": "svg", "n": 2}); err == nil {
		t.Fatal("multiple SVG outputs accepted")
	}
}

func TestImageInputErrors(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{&os.PathError{Path: "private-path", Err: syscall.ENOSPC}, 507, "image_temp_storage_full"},
		{&os.PathError{Path: "private-path", Err: os.ErrPermission}, 500, "image_temp_storage_error"},
		{&http.MaxBytesError{Limit: 10}, 413, "image_upload_too_large"},
		{errors.New("malformed private-path"), 400, "invalid_image_request"},
	} {
		got := imageParseError(nil, tc.err)
		if got.Status != tc.status || got.Code != tc.code || strings.Contains(got.Error(), "private-path") {
			t.Fatalf("%+v: %v", tc, got)
		}
	}
}

func TestRejectedImageRecordedOnce(t *testing.T) {
	t.Setenv("CHATGPT2API_AUTH_KEY", "test-key")
	dir := t.TempDir()
	cfg, err := config.Load(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	repo, err := repository.Open("sqlite:///" + filepath.ToSlash(filepath.Join(dir, "input.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	router := gin.New()
	group := router.Group("/v1", func(c *gin.Context) { c.Set("identity", service.Identity{}) }, LimitInferenceRequests(service.NewRequestLimiter(cfg)))
	NewAIHandler(nil, service.NewLogService(repo), nil, nil, &config.Config{}).RegisterRoutes(group)
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"prompt":"private","n":11}`))
	req.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, req)
	if response.Code != 400 {
		t.Fatal(response.Code, response.Body)
	}
	var body struct {
		Error  struct{ Param, Message string }
		Detail struct{ Error string }
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || body.Error.Param != "n" || !strings.Contains(body.Error.Message, "n=11") || body.Detail.Error != body.Error.Message {
		t.Fatal(response.Body)
	}
	item, err := repo.RequestLog(t.Context(), response.Header().Get("X-Request-ID"))
	if item.Detail["stage"] != body.Error.Message || item.Detail["error_param"] != "n" {
		t.Fatal(item.Detail)
	}
	if err != nil || item.Detail["status"] != "invalid" || item.Detail["error_code"] != "invalid_image_request" || item.Detail["request_text"] != nil {
		t.Fatal(err, item.Detail)
	}
	rows, err := repo.ImageMetrics(t.Context(), 0)
	if err != nil || len(rows) != 1 || rows[0].GenerationAttempts != 0 || rows[0].Reason != "invalid_image_request" {
		t.Fatal(err, rows)
	}
}

func TestImageValidationErrorEnvelope(t *testing.T) {
	dir := t.TempDir()
	repo, err := repository.Open("sqlite:///" + filepath.ToSlash(filepath.Join(dir, "validation.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	router := gin.New()
	group := router.Group("/v1", func(c *gin.Context) { c.Set("identity", service.Identity{}) })
	NewAIHandler(nil, service.NewLogService(repo), nil, nil, &config.Config{}).RegisterRoutes(group)
	for _, tc := range []struct{ path, body, code, param string }{
		{"generations", `{"prompt":"  "}`, "invalid_image_prompt", "prompt"},
		{"edits", `{"prompt":"private"}`, "invalid_image_reference", "image"},
		{"generations", `{"prompt":"private","stream":"yes"}`, "invalid_image_request", "stream"},
		{"generations", `{"private":`, "invalid_image_request", ""},
	} {
		req := httptest.NewRequest(http.MethodPost, "/v1/images/"+tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		var body struct {
			Error  struct{ Code, Type, Param, Message string }
			Detail struct{ Error string }
		}
		if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil || res.Code != 400 || body.Error.Code != tc.code || body.Error.Param != tc.param || body.Error.Type != "invalid_request_error" || body.Detail.Error != body.Error.Message || strings.Contains(res.Body.String(), "private") {
			t.Fatalf("unexpected HTTP %d %s", res.Code, res.Body)
		}
	}
}
