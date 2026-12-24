package handler

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

func TestA6AdminOnlyAndWriteOnlyKey(t *testing.T) {
	s := service.NewA6Service(filepath.Join(t.TempDir(), "a6.json"), &service.OverviewService{})
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		if c.GetHeader("Authorization") == "admin" {
			c.Set("identity", service.Identity{Role: "admin"})
		}
	})
	RegisterA6(engine.Group("/api", Admin), s)
	for method, path := range map[string]string{"GET": "/api/a6", "PUT": "/api/a6", "POST": "/api/a6/channels"} {
		if res := doJSONRequest(engine, method, path, "user", nil); res.Code != http.StatusForbidden {
			t.Fatalf("%s %s: %d", method, path, res.Code)
		}
	}
	key := "a6sk_" + strings.Repeat("t", 40)
	v, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"PUT", "GET"} {
		res := doJSONRequest(engine, method, "/api/a6", "admin", service.A6Update{Config: v.Config, Key: key})
		if res.Code != 200 || res.Header().Get("Cache-Control") != "no-store" || strings.Contains(res.Body.String(), key) || !strings.Contains(res.Body.String(), `"has_key":true`) {
			t.Fatalf("bad %s status or sensitive response", method)
		}
	}
}
