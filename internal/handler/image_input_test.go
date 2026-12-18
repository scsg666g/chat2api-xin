package handler

import (
	"bytes"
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
	for _, count := range []string{"1", "invalid", "5"} {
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
		if (err == nil) != (count == "1") {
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
	NewAIHandler(nil, service.NewLogService(repo)).RegisterRoutes(group)
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"prompt":"private","n":1.5}`))
	req.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, req)
	if response.Code != 400 {
		t.Fatal(response.Code, response.Body)
	}
	item, err := repo.RequestLog(t.Context(), response.Header().Get("X-Request-ID"))
	if err != nil || item.Detail["status"] != "failed" || item.Detail["error_code"] != "invalid_image_request" || item.Detail["request_text"] != nil {
		t.Fatal(err, item.Detail)
	}
	rows, err := repo.ImageMetrics(t.Context(), 0)
	if err != nil || len(rows) != 1 || rows[0].GenerationAttempts != 0 || rows[0].Reason != "invalid_image_request" {
		t.Fatal(err, rows)
	}
}
