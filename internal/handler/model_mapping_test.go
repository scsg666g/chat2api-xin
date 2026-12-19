package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

func TestModelMappingSettings(t *testing.T) {
	t.Setenv("CHATGPT2API_AUTH_KEY", "test-key")
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("image_model_name: primary\nmodel_aliases:\n  studio: primary\n  old: retired\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	NewSystemHandler(cfg, nil, service.NewRequestLimiter(cfg)).RegisterRoutes(router.Group("/api"))
	request := func(body string, want int) map[string]string {
		t.Helper()
		method := http.MethodPost
		if body == "" {
			method = http.MethodGet
		}
		req := httptest.NewRequest(method, "/api/settings", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("settings status %d, want %d: %s", rec.Code, want, rec.Body.String())
		}
		if want != 200 {
			return nil
		}
		var response struct {
			Config struct {
				Aliases map[string]string `json:"model_aliases"`
			} `json:"config"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || response.Config.Aliases == nil {
			t.Fatalf("missing model_aliases: %v", err)
		}
		return response.Config.Aliases
	}
	if a := request("", 200); a["studio"] != "primary" || a["old"] != "retired" {
		t.Fatal(a)
	}
	request(`{"model_aliases":{"new":"primary","old":"retired"}}`, 200)
	if _, ok := cfg.ResolveImageModel("studio"); ok {
		t.Fatal("removed alias still accepted")
	}
	if target, ok := cfg.ResolveImageModel("new"); !ok || target != "primary" {
		t.Fatal("new alias not active")
	}
	for _, invalid := range []string{
		`{"model_aliases":null}`, `{"model_aliases":{"auto":"primary"}}`,
		`{"model_aliases":{"primary":"primary"}}`, `{"model_aliases":{"x":"new"}}`,
		`{"model_aliases":{"bad name":"primary"}}`, `{"model_aliases":{"bad":42}}`,
		`{"image_model_name":"new"}`,
	} {
		request(invalid, 400)
	}
	if a := request(`{"image_model_name":"next"}`, 200); a["new"] != "next" || a["old"] != "retired" {
		t.Fatal("rename lost existing entries", a)
	}
	if a := request(`{"image_model_name":"final","model_aliases":{"new":"next","extra":"final"}}`, 200); a["new"] != "final" || a["extra"] != "final" {
		t.Fatal("combined save", a)
	}
	reloaded, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if target, ok := reloaded.ResolveImageModel("extra"); !ok || target != "final" {
		t.Fatal("mapping not persisted")
	}
	if a := request(`{"model_aliases":{}}`, 200); len(a) != 0 || len(cfg.ImageModelNames()) != 1 {
		t.Fatal("failed to clear aliases", a)
	}
}
