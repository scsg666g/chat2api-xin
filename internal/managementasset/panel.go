package managementasset

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// Built from router-for-me/Cli-Proxy-API-Management-Center at dab02725b6e834b3a4a7235e40255c24fffc3550.
// Apply panel.patch, run bun install --frozen-lockfile and bun run build, then
// gzip -n -9 -c dist/index.html > management.html.gz. See panel.LICENSE.
//go:embed management.html.gz
var bundledPanel []byte

// UseBundledPanel lets an explicit static path or a custom release repository take precedence.
func UseBundledPanel(cfg *config.Config) bool {
	return cfg != nil && strings.TrimSpace(os.Getenv("MANAGEMENT_STATIC_PATH")) == "" &&
		cfg.RemoteManagement.PanelGitHubRepository == config.DefaultPanelGitHubRepository
}

// PanelHTML decompresses the bundled single-page application once on first use.
var PanelHTML = sync.OnceValues(func() ([]byte, error) {
	reader, err := gzip.NewReader(bytes.NewReader(bundledPanel))
	if err != nil {
		return nil, err
	}
	data, errRead := io.ReadAll(reader)
	if errClose := reader.Close(); errClose != nil && errRead == nil {
		return nil, errClose
	}
	return data, errRead
})
