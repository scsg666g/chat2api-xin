package service

import (
	"path/filepath"
	"testing"

	"github.com/basketikun/chatgpt2api/internal/config"
)

func TestPromptSettingsIsolation(t *testing.T) {
	t.Setenv("CHATGPT2API_AUTH_KEY", "test-only")
	path := filepath.Join(t.TempDir(), "config.yaml")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Update(map[string]any{"global_system_prompt": "对话指令"}); err != nil {
		t.Fatal(err)
	}
	s := &AIService{config: cfg}
	messages := []map[string]any{{"role": "system", "content": "客户端指令"}, {"role": "user", "content": "画海景"}}
	if got := s.PrepareMessages(messages, false); len(got) != 3 || got[0]["role"] != "system" || got[0]["content"] != "对话指令" || got[1]["content"] != "客户端指令" {
		t.Fatalf("ordinary chat lost the original instructions: %v", got)
	}
	if got := s.PrepareMessages(messages, true); len(got) != 2 || got[0]["content"] != "客户端指令" {
		t.Fatalf("chat image mode must only skip the server's chat instruction: %v", got)
	}
	plain := ImageRequest{Prompt: "画海景", Count: 2}
	edit := ImageRequest{Prompt: "修改背景", Images: [][]byte{{1}}}
	before := imagePlan{settings: cfg.ImageSnapshot()}
	if before.upstreamPrompt(plain) != plain.Prompt || before.upstreamPrompt(edit) != edit.Prompt {
		t.Fatal("legacy configuration changed unconfigured image prompts")
	}
	_, err = cfg.Update(map[string]any{
		"image_generation_prompt": "使用水彩\n保留留白",
		"image_edit_prompt":       "保留主体",
	})
	if err != nil {
		t.Fatal(err)
	}
	inFlight := imagePlan{settings: cfg.ImageSnapshot()}
	if _, err = cfg.Update(map[string]any{"image_edit_prompt": ""}); err != nil {
		t.Fatal(err)
	}
	// Repeated workers must use the same pinned settings, not the most recent save.
	for range 3 {
		if got := inFlight.upstreamPrompt(plain); got != "使用水彩\n保留留白\n\n画海景" {
			t.Fatalf("generation: %q", got)
		}
		if got := inFlight.upstreamPrompt(edit); got != "保留主体\n\n修改背景" {
			t.Fatalf("edit: %q", got)
		}
	}
	reloaded, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []*config.Config{cfg, reloaded} {
		pub := c.Public()
		if pub["global_system_prompt"] != "对话指令" || pub["image_edit_prompt"] != "" || pub["image_generation_prompt"] != "使用水彩\n保留留白" {
			t.Fatal("partial save did not preserve other settings")
		}
		current := imagePlan{settings: c.ImageSnapshot()}
		if current.upstreamPrompt(edit) != edit.Prompt {
			t.Fatal("clearing the edit instruction must not fall back to generation or chat")
		}
	}
}
