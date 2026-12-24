package handler

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func compressRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(Compress())
	router.GET("/api/json", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"items": strings.Repeat("account", 200)})
	})
	router.GET("/api/stream", func(c *gin.Context) {
		c.Header("Content-Type", "text/event-stream")
		c.Status(http.StatusOK)
		c.Writer.WriteString("data: a\n\n")
		c.Writer.Flush()
		c.Writer.WriteString("data: b\n\n")
		c.Writer.Flush()
	})
	router.GET("/api/plain", func(c *gin.Context) {
		c.String(http.StatusOK, "plain text")
	})
	return router
}

func request(router *gin.Engine, path string, headers map[string]string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	router.ServeHTTP(recorder, req)
	return recorder
}

func TestCompressEncodesJSON(t *testing.T) {
	router := compressRouter()
	recorder := request(router, "/api/json", map[string]string{"Accept-Encoding": "gzip"})
	if got := recorder.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	reader, err := gzip.NewReader(recorder.Body)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"items"`) {
		t.Fatalf("decoded body = %q", body)
	}
}

func TestCompressLeavesStreamsAlone(t *testing.T) {
	router := compressRouter()
	recorder := request(router, "/api/stream", map[string]string{"Accept-Encoding": "gzip"})
	if got := recorder.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("stream Content-Encoding = %q, want none", got)
	}
	if body := recorder.Body.String(); body != "data: a\n\ndata: b\n\n" {
		t.Fatalf("stream body = %q", body)
	}
}

func TestCompressSkipsWithoutAcceptEncoding(t *testing.T) {
	router := compressRouter()
	recorder := request(router, "/api/json", nil)
	if got := recorder.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("Content-Encoding = %q, want none", got)
	}
}

func TestCompressSkipsPlainText(t *testing.T) {
	router := compressRouter()
	recorder := request(router, "/api/plain", map[string]string{"Accept-Encoding": "gzip"})
	if got := recorder.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("Content-Encoding = %q, want none", got)
	}
}
