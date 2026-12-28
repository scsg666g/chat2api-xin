package config

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

type Config struct {
	APIKey         string            `yaml:"api-key" json:"-"`
	DatabaseURL    string            `yaml:"-" json:"-"`
	BaseURL        string            `yaml:"base_url" json:"base_url"`
	Proxy          string            `yaml:"proxy" json:"proxy"`
	SystemPrompt   string            `yaml:"global_system_prompt" json:"global_system_prompt"`
	DefaultModel   string            `yaml:"default_upstream_model_name" json:"default_upstream_model_name"`
	ThinkingEffort string            `yaml:"default_thinking_effort" json:"default_thinking_effort"`
	ImageModelName string            `yaml:"image_model_name" json:"image_model_name"`
	ModelAliases   map[string]string `yaml:"model_aliases" json:"model_aliases"`
	Account        AccountSettings   `yaml:"account" json:"account"`
	Image          ImageSettings     `yaml:"image" json:"image"`
	ProxyRuntime   ProxyRuntime      `yaml:"proxy_runtime" json:"proxy_runtime"`
	Cache          CacheSettings     `yaml:"chat_completion_cache" json:"chat_completion_cache"`
	MaxUploadMB    int64             `yaml:"max_upload_mb" json:"max_upload_mb"`
	Port           string            `yaml:"-" json:"-"`
	Bind           string            `yaml:"-" json:"-"`
	Version        string            `yaml:"-" json:"-"`
	path           string
	raw            map[string]any
	mu             sync.RWMutex

	RequestLimits `yaml:",inline"`
}

type RequestLimits struct {
	RequestConcurrency  int `yaml:"request_concurrency" json:"request_concurrency"`
	QueueSize           int `yaml:"request_queue_size" json:"request_queue_size"`
	QueueTimeoutSeconds int `yaml:"request_queue_timeout_secs" json:"request_queue_timeout_secs"`
}

var ErrInvalidRequestConcurrency = errors.New("项目请求总并发必须是大于或等于 0 的整数")

var ErrInvalidQueueSize = errors.New("最大排队数量必须是大于或等于 0 的整数")
var ErrInvalidQueueTimeout = errors.New("排队超时时间必须是 1 至 3600 之间的整数秒")

// 未配置对外生图模型名称时使用的名称
const defaultImageModelName = "gpt-image-2.6"

// ResolveImageModel returns the configured image model and whether it accepts this name.
func (c *Config) ResolveImageModel(model string) (string, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	primary := c.ImageModelName
	target, alias := c.ModelAliases[model]
	return primary, model == "" || model == "auto" || model == primary || (alias && target == primary)
}

func (c *Config) ImageModelNames() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	names := []string{c.ImageModelName}
	for alias, target := range c.ModelAliases {
		if target == c.ImageModelName {
			names = append(names, alias)
		}
	}
	return names
}

var ErrModelMapping = errors.New("模型映射无效")

func validModelName(name string) bool {
	return name != "" && name != "auto" && utf8.RuneCountInString(name) <= 255 &&
		strings.IndexFunc(name, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) < 0
}

// Only aliases of the current public image model follow a rename. Keep
// unrelated legacy entries intact, but don't accept new inactive targets.
func (c *Config) prepareModelMappings(values map[string]any) error {
	primary := c.ImageModelName
	model, rename := values["image_model_name"]
	input, edit := values["model_aliases"]
	if !rename && !edit {
		return nil
	}
	if rename {
		name, ok := model.(string)
		if !ok || (name != "" && !validModelName(name)) {
			return fmt.Errorf("%w：请检查生图模型名称", ErrModelMapping)
		}
		primary = name
		if primary == "" {
			primary = defaultImageModelName
		}
	}
	aliases := maps.Clone(c.ModelAliases)
	if edit {
		items, ok := input.(map[string]any)
		if !ok {
			return fmt.Errorf("%w：请提交别名与目标模型的对应表", ErrModelMapping)
		}
		aliases = make(map[string]string, len(items))
		for alias, value := range items {
			target, ok := value.(string)
			if !ok || target == "" || (target != primary && target != c.ImageModelName && target != c.ModelAliases[alias]) {
				return fmt.Errorf("%w：别名「%s」须指向当前生图模型", ErrModelMapping, alias)
			}
			aliases[alias] = target
		}
	}
	for alias, target := range aliases {
		if !validModelName(alias) || alias == primary {
			return fmt.Errorf("%w：别名不能与主模型同名、使用 auto、包含空白或超过 255 个字符", ErrModelMapping)
		}
		if target == c.ImageModelName {
			aliases[alias] = primary
		}
	}
	if edit || len(aliases) > 0 {
		values["model_aliases"] = aliases
	}
	return nil
}

type AccountSettings struct {
	RefreshIntervalMinute int  `yaml:"refresh_interval_minute" json:"refresh_interval_minute"`
	AutoRemoveInvalid     bool `yaml:"auto_remove_invalid" json:"auto_remove_invalid"`
	RemoveConversation    bool `yaml:"remove_conversation_after_result" json:"remove_conversation_after_result"`
}

const (
	ImageErrorSmart           = "smart"
	ImageErrorStandard        = "standard"
	ImageErrorRedacted        = "redacted"
	ImagePolicyStandard       = "standard"
	ImagePolicyReason         = "reason"
	ImagePolicyAdvice         = "advice"
	DefaultImageErrorMaxChars = 300
)

type ImageSettings struct {
	APIBudget          int  `yaml:"api_budget_secs" json:"api_budget_secs"`
	TaskBudget         int  `yaml:"task_budget_secs" json:"task_budget_secs"`
	ResultReserve      int  `yaml:"result_reserve_secs" json:"result_reserve_secs"`
	RetryMinimum       int  `yaml:"retry_min_secs" json:"retry_min_secs"`
	PollRetries        int  `yaml:"poll_retries" json:"poll_retries"`
	AdaptivePoll       bool `yaml:"adaptive_poll_enabled" json:"adaptive_poll_enabled"`
	ActivePollExtend   int  `yaml:"active_poll_extend_secs" json:"active_poll_extend_secs"`
	RetryPollExtend    int  `yaml:"retry_poll_extend_secs" json:"retry_poll_extend_secs"`
	Async4QuickConfirm bool `yaml:"async_4_quick_confirm" json:"async_4_quick_confirm"`
	PollRecheck        bool `yaml:"poll_recheck" json:"poll_recheck"`
	RecheckWait        int  `yaml:"recheck_wait_secs" json:"recheck_wait_secs"`
	SharedRetries      bool `yaml:"shared_retries" json:"shared_retries"`
	MultiRetries       int  `yaml:"multi_retries" json:"multi_retries"`
	DownloadRetries    int  `yaml:"download_retries" json:"download_retries"`
	SaveRetries        int  `yaml:"save_retries" json:"save_retries"`
	APIPartial         bool `yaml:"api_partial" json:"api_partial"`
	TaskPartial        bool `yaml:"task_partial" json:"task_partial"`

	RetentionDays          int          `yaml:"retention_days" json:"retention_days"`
	PollTimeoutSeconds     int          `yaml:"poll_timeout_secs" json:"poll_timeout_secs"`
	PollIntervalSeconds    float64      `yaml:"poll_interval_secs" json:"poll_interval_secs"`
	PollInitialWaitSeconds float64      `yaml:"poll_initial_wait_secs" json:"poll_initial_wait_secs"`
	AccountConcurrency     int          `yaml:"account_concurrency" json:"account_concurrency"`
	AccountRetries         int          `yaml:"account_retries" json:"account_retries"`
	QuotaCooldownSecs      int          `yaml:"quota_cooldown_secs" json:"quota_cooldown_secs"`
	AccountDailyLimit      int          `yaml:"account_daily_limit" json:"account_daily_limit"`
	CodexModel             string       `yaml:"codex_model" json:"codex_model"`
	CodexImageModel        string       `yaml:"codex_image_model" json:"codex_image_model"`
	GenerationPrompt       string       `yaml:"generation_prompt" json:"generation_prompt"`
	EditPrompt             string       `yaml:"edit_prompt" json:"edit_prompt"`
	PolicyKeywords         string       `yaml:"policy_keywords" json:"policy_keywords"`
	PolicyGroups           string       `yaml:"policy_groups" json:"policy_groups"`
	PolicyExclusions       string       `yaml:"policy_exclusions" json:"policy_exclusions"`
	ReplyRules             string       `yaml:"reply_rules" json:"reply_rules"`
	BlockReplyRules        bool         `yaml:"block_reply_rules" json:"block_reply_rules"`
	ErrorMode              string       `yaml:"error_mode" json:"error_mode"`
	ModelExplanation       bool         `yaml:"model_explanation" json:"model_explanation"`
	PolicyHint             string       `yaml:"policy_hint" json:"policy_hint"`
	ErrorMaxChars          int          `yaml:"error_max_chars" json:"error_max_chars"`
	LogReplies             bool         `yaml:"log_replies" json:"log_replies"`
	MinFreeMB              int          `yaml:"min_free_mb" json:"min_free_mb"`
	CleanupMB              int          `yaml:"cleanup_mb" json:"cleanup_mb"`
	Storage                ImageStorage `yaml:"storage" json:"storage"`
}

type ImageStorage struct {
	Enabled        bool   `yaml:"enabled" json:"enabled"`
	Mode           string `yaml:"mode" json:"mode"`
	WebDAVURL      string `yaml:"webdav_url" json:"webdav_url"`
	WebDAVUsername string `yaml:"webdav_username" json:"webdav_username"`
	WebDAVPassword string `yaml:"webdav_password" json:"-"`
	WebDAVRootPath string `yaml:"webdav_root_path" json:"webdav_root_path"`
	PublicBaseURL  string `yaml:"public_base_url" json:"public_base_url"`
}

type ProxyRuntime struct {
	Enabled          bool              `yaml:"enabled" json:"enabled"`
	EgressMode       string            `yaml:"egress_mode" json:"egress_mode"`
	ProxyURL         string            `yaml:"proxy_url" json:"proxy_url"`
	ResourceProxyURL string            `yaml:"resource_proxy_url" json:"resource_proxy_url"`
	Clearance        ClearanceSettings `yaml:"clearance" json:"clearance"`
}

type ClearanceSettings struct {
	Mode            string `yaml:"mode" json:"mode"`
	CFCookies       string `yaml:"cf_cookies" json:"-"`
	CFClearance     string `yaml:"cf_clearance" json:"-"`
	UserAgent       string `yaml:"user_agent" json:"user_agent"`
	FlareSolverrURL string `yaml:"flaresolverr_url" json:"flaresolverr_url"`
	TimeoutSeconds  int    `yaml:"timeout_sec" json:"timeout_sec"`
	RefreshInterval int    `yaml:"refresh_interval" json:"refresh_interval"`
}

type CacheSettings struct {
	Enabled                bool `yaml:"enabled" json:"enabled"`
	TTLSeconds             int  `yaml:"ttl_seconds" json:"ttl_seconds"`
	MaxEntries             int  `yaml:"max_entries" json:"max_entries"`
	StreamCache            bool `yaml:"stream_cache" json:"stream_cache"`
	NormalizeMessages      bool `yaml:"normalize_messages" json:"normalize_messages"`
	DropAdjacentDuplicates bool `yaml:"drop_adjacent_duplicates" json:"drop_adjacent_duplicates"`
	DropAssistantHistory   bool `yaml:"drop_assistant_history" json:"drop_assistant_history"`
}

func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	cfg := &Config{
		DefaultModel: "auto", ThinkingEffort: "auto", MaxUploadMB: 50, Port: "3000", Version: "0.0.0", path: path, raw: map[string]any{},
		Account: AccountSettings{RefreshIntervalMinute: 5, AutoRemoveInvalid: true},
		Image: ImageSettings{
			ErrorMode: ImageErrorSmart, PolicyHint: ImagePolicyAdvice, ModelExplanation: true,
			ErrorMaxChars: DefaultImageErrorMaxChars, LogReplies: true,
			APIBudget: 240, TaskBudget: 360, ResultReserve: 10,
			AdaptivePoll: true, ActivePollExtend: 15, Async4QuickConfirm: true,
			PollRecheck: true, RecheckWait: 3, SharedRetries: true,
			RetryMinimum: 60, PollRetries: 1, DownloadRetries: 2, SaveRetries: 1,
			APIPartial: false, TaskPartial: true, RetentionDays: 30,
			PollTimeoutSeconds: 100, PollIntervalSeconds: 5, PollInitialWaitSeconds: 10,
			AccountConcurrency: 3, AccountRetries: 3,
			CodexModel: "gpt-6-luna", CodexImageModel: "gpt-image-2.6", MinFreeMB: 500,
			Storage: ImageStorage{Mode: "local", WebDAVRootPath: "chatgpt2api/images"},
		},
		Cache: CacheSettings{Enabled: true, TTLSeconds: 60, MaxEntries: 256, StreamCache: true, NormalizeMessages: true, DropAdjacentDuplicates: true},
	}
	cfg.QueueTimeoutSeconds = 30
	if len(data) > 0 {
		if err := yaml.Unmarshal(data, cfg); err != nil {
			return nil, err
		}
		if err := yaml.Unmarshal(data, &cfg.raw); err != nil {
			return nil, err
		}
	}
	if err := cfg.Image.validateSchedule(); err != nil {
		return nil, err
	}
	if err := cfg.RequestLimits.apply(cfg.raw); err != nil {
		return nil, err
	}
	if cfg.ImageModelName == "" {
		cfg.ImageModelName = defaultImageModelName
	}
	cfg.DatabaseURL = os.Getenv("DATABASE_URL")
	if cfg.DatabaseURL == "" {
		cfg.DatabaseURL = "sqlite:///" + filepath.Join("data", "chatgpt2api.db")
	}
	if value := os.Getenv("CHATGPT2API_AUTH_KEY"); value != "" {
		cfg.APIKey = value
	}
	if value := os.Getenv("PORT"); value != "" {
		cfg.Port = value
	}
	// 监听地址。默认空 = 监听全部网卡(0.0.0.0)，与历史行为一致。
	// 需要收紧到回环时设 BIND_ADDR=127.0.0.1；端口仍由 PORT 决定，不要写进 BIND_ADDR。
	if value := strings.TrimSpace(os.Getenv("BIND_ADDR")); value != "" {
		if err := validateBind(value); err != nil {
			return nil, err
		}
		cfg.Bind = value
	}
	if data, err := os.ReadFile("VERSION"); err == nil && strings.TrimSpace(string(data)) != "" {
		cfg.Version = strings.TrimSpace(string(data))
	}
	if cfg.APIKey == "" {
		return nil, errors.New("请先在 config.yaml 或 CHATGPT2API_AUTH_KEY 中设置管理员密钥")
	}
	return cfg, nil
}

// validateBind 只接受裸的监听地址（IP 或主机名），端口必须通过 PORT 配置。
// 否则 net.JoinHostPort 会把 "127.0.0.1:8080" 当成主机名，启动时只报难以理解的解析错误。
func validateBind(value string) error {
	if _, err := netip.ParseAddr(value); err == nil {
		return nil
	}
	if strings.ContainsAny(value, ":/[]") {
		return fmt.Errorf("BIND_ADDR 只填写监听地址（IP 或主机名），不要包含端口或方括号；端口请用 PORT 配置：%q", value)
	}
	if strings.ContainsAny(value, " \t\r\n%") {
		return fmt.Errorf("BIND_ADDR 不是合法的监听地址：%q", value)
	}
	return nil
}

func (c *Config) Public() map[string]any {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.publicLocked()
}

func (c *Config) RequestConcurrencyLimit() int {
	return c.Limits().RequestConcurrency
}

func (c *Config) Limits() RequestLimits {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.RequestLimits
}

var ErrImageSchedule = errors.New("图片调度设置无效")

// Keep the first spelling for diagnostics, but match without regard to case.
func normalizePolicyKeywords(raw string, grouped bool) (string, error) {
	if len(raw) > 128*1024 {
		return "", fmt.Errorf("%w：违规词文本过长", ErrImageSchedule)
	}
	seen := make(map[string]bool)
	var words []string
	for index, line := range strings.Split(raw, "\n") {
		word := strings.TrimSpace(line)
		if grouped && word != "" {
			parts := strings.Split(strings.ReplaceAll(word, "＋", "+"), "+")
			terms := make(map[string]bool)
			for i, part := range parts {
				parts[i] = strings.TrimSpace(part)
				key := strings.ToLower(parts[i])
				if key == "" || terms[key] {
					return "", fmt.Errorf("%w：组合词第 %d 行含空词或重复词", ErrImageSchedule, index+1)
				}
				terms[key] = true
			}
			if len(parts) < 2 {
				return "", fmt.Errorf("%w：组合词第 %d 行请用 + 连接至少两个词", ErrImageSchedule, index+1)
			}
			word = strings.Join(parts, "+")
		}
		key := strings.ToLower(word)
		if word == "" || seen[key] {
			continue
		}
		if n := utf8.RuneCountInString(word); n < 2 || n > 128 || strings.ContainsAny(word, "\r\x00") {
			return "", fmt.Errorf("%w：每条违规词须为 2 至 128 个字符，不能包含换行或空字符", ErrImageSchedule)
		}
		if len(words) >= 200 {
			return "", fmt.Errorf("%w：最多保存 200 条违规词", ErrImageSchedule)
		}
		seen[key] = true
		words = append(words, word)
	}
	return strings.Join(words, "\n"), nil
}

func (s *ImageSettings) validateSchedule() error {
	switch s.ErrorMode {
	case ImageErrorSmart, ImageErrorStandard, ImageErrorRedacted:
	default:
		return fmt.Errorf("%w：请选择有效的错误响应模式", ErrImageSchedule)
	}
	switch s.PolicyHint {
	case ImagePolicyStandard, ImagePolicyReason, ImagePolicyAdvice:
	default:
		return fmt.Errorf("%w：请选择有效的安全拒绝提示", ErrImageSchedule)
	}
	switch {
	case s.CleanupMB < 0 || int64(s.CleanupMB) > math.MaxInt64>>20:
		return fmt.Errorf("%w：本机图片清理阈值超出范围", ErrImageSchedule)
	case s.ErrorMaxChars < 64 || s.ErrorMaxChars > 2048:
		return fmt.Errorf("%w：调用者提示长度须为 64 至 2048 个字符", ErrImageSchedule)
	case s.APIBudget < 1 || s.TaskBudget < 1 || s.APIBudget > 3600 || s.TaskBudget > 3600:
		return fmt.Errorf("%w：总预算须为 1 至 3600 秒", ErrImageSchedule)
	case s.ResultReserve < 0 || s.ResultReserve >= min(s.APIBudget, s.TaskBudget) || s.RetryMinimum < 0 || s.RetryMinimum > 3600:
		return fmt.Errorf("%w：预留时间须小于两项预算，重试门槛须为 0 至 3600 秒", ErrImageSchedule)
	case s.PollTimeoutSeconds < 1 || s.PollIntervalSeconds <= 0 || s.PollInitialWaitSeconds < 0:
		return fmt.Errorf("%w：轮询时间与间隔须为正数，首次等待不能为负", ErrImageSchedule)
	case min(s.ActivePollExtend, s.RetryPollExtend) < 0 || max(s.ActivePollExtend, s.RetryPollExtend) > 60:
		return fmt.Errorf("%w：轮询延长时间须为 0 至 60 秒", ErrImageSchedule)
	case s.RecheckWait < 0 || s.RecheckWait > 30:
		return fmt.Errorf("%w：原会话复查等待须为 0 至 30 秒", ErrImageSchedule)
	case min(s.MultiRetries, s.PollRetries, s.DownloadRetries, s.SaveRetries, s.AccountRetries) < 0 || max(s.MultiRetries, s.PollRetries, s.DownloadRetries, s.SaveRetries, s.AccountRetries) > 100:
		return fmt.Errorf("%w：重试次数须为 0 至 100 的整数", ErrImageSchedule)
	}
	return s.NormalizePolicyRules()
}

// NormalizePolicyRules applies the same validation to saved rules and drafts.
func (s *ImageSettings) NormalizePolicyRules() error {
	for _, field := range []*string{&s.PolicyKeywords, &s.PolicyGroups, &s.PolicyExclusions} {
		words, err := normalizePolicyKeywords(*field, field == &s.PolicyGroups)
		if err != nil {
			return err
		}
		*field = words
	}
	rules, err := normalizeReplyRules(s.ReplyRules)
	if err != nil {
		return err
	}
	s.ReplyRules = rules
	count := 0
	for _, list := range []string{s.ReplyRules, s.PolicyKeywords, s.PolicyGroups} {
		if list != "" {
			count += strings.Count(list, "\n") + 1
		}
	}
	if count > 600 {
		return fmt.Errorf("%w：最多保存 600 条回复分类规则", ErrImageSchedule)
	}
	return nil
}

// MessageSettings keeps normalization and the system prompt from the same settings update.
func (c *Config) MessageSettings() (string, CacheSettings) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.SystemPrompt, c.Cache
}

// ImageSnapshot pins scheduling settings for the whole request, including queue time.
func (c *Config) ImageSnapshot() ImageSettings {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.Image
}

func (c *Config) ImageCleanupBytes() int64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return int64(c.Image.CleanupMB) << 20
}

func (c *Config) ImageAccountRetries() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return max(0, c.Image.AccountRetries)
}

func (c *Config) ImageQuotaCooldownSeconds() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.Image.QuotaCooldownSecs > 0 {
		return c.Image.QuotaCooldownSecs
	}
	return 1800
}

func (c *Config) Update(values map[string]any) (map[string]any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.prepareModelMappings(values); err != nil {
		return nil, err
	}
	raw := maps.Clone(c.raw)
	limits := c.RequestLimits
	if err := limits.apply(values); err != nil {
		return nil, err
	}
	for _, key := range []string{"request_concurrency", "request_queue_size", "request_queue_timeout_secs"} {
		if value, ok := values[key]; ok {
			raw[key] = value
			delete(values, key)
		}
	}
	if len(values) == 0 {
		// Queue-only saves must not rewrite unrelated live settings.
		if err := writeSettings(c.path, raw); err != nil {
			return nil, err
		}
		c.raw, c.RequestLimits = raw, limits
		return c.publicLocked(), nil
	}
	image, _ := raw["image"].(map[string]any)
	image = maps.Clone(image)
	if image == nil {
		image = map[string]any{}
	}
	account, _ := raw["account"].(map[string]any)
	account = maps.Clone(account)
	if account == nil {
		account = map[string]any{}
	}
	imageFields := map[string]string{
		"image_account_daily_limit":     "account_daily_limit",
		"image_api_budget_secs":         "api_budget_secs",
		"image_task_budget_secs":        "task_budget_secs",
		"image_result_reserve_secs":     "result_reserve_secs",
		"image_retry_min_secs":          "retry_min_secs",
		"image_poll_retries":            "poll_retries",
		"image_adaptive_poll_enabled":   "adaptive_poll_enabled",
		"image_active_poll_extend_secs": "active_poll_extend_secs",
		"image_retry_poll_extend_secs":  "retry_poll_extend_secs",
		"image_async_4_quick_confirm":   "async_4_quick_confirm",
		"image_poll_recheck":            "poll_recheck",
		"image_recheck_wait_secs":       "recheck_wait_secs",
		"image_shared_retries":          "shared_retries",
		"image_multi_retries":           "multi_retries",
		"image_download_retries":        "download_retries",
		"image_save_retries":            "save_retries",
		"image_api_partial":             "api_partial",
		"image_task_partial":            "task_partial",
		"image_retention_days":          "retention_days",
		"image_poll_timeout_secs":       "poll_timeout_secs",
		"image_poll_interval_secs":      "poll_interval_secs",
		"image_poll_initial_wait_secs":  "poll_initial_wait_secs",
		"image_account_concurrency":     "account_concurrency",
		"image_account_retries":         "account_retries",
		"image_codex_model":             "codex_model",
		"image_codex_image_model":       "codex_image_model",
		"image_generation_prompt":       "generation_prompt",
		"image_edit_prompt":             "edit_prompt",
		"image_policy_keywords":         "policy_keywords",
		"image_policy_groups":           "policy_groups",
		"image_policy_exclusions":       "policy_exclusions",
		"image_reply_rules":             "reply_rules",
		"image_block_reply_rules":       "block_reply_rules",
		"image_model_explanation":       "model_explanation",
		"image_policy_hint":             "policy_hint",
		"image_error_mode":              "error_mode",
		"image_error_max_chars":         "error_max_chars",
		"image_log_replies":             "log_replies",
		"image_min_free_mb":             "min_free_mb",
		"image_cleanup_mb":              "cleanup_mb",
	}
	accountFields := map[string]string{"refresh_account_interval_minute": "refresh_interval_minute", "auto_remove_invalid_accounts": "auto_remove_invalid", "remove_conversation_after_result": "remove_conversation_after_result"}
	for _, key := range []string{"global_system_prompt", "image_generation_prompt", "image_edit_prompt"} {
		if value, ok := values[key]; ok {
			if _, valid := value.(string); !valid {
				return nil, fmt.Errorf("%w：附加指令必须是文本", ErrImageSchedule)
			}
		}
	}
	for field, key := range imageFields {
		if value, ok := values[field]; ok {
			switch key {
			case "error_mode", "policy_hint":
				if _, ok := value.(string); !ok {
					return nil, fmt.Errorf("%w：请选择有效的错误响应模式", ErrImageSchedule)
				}
			case "error_max_chars":
				if _, ok := nonNegativeInteger(value); !ok {
					return nil, fmt.Errorf("%w：调用者提示长度须为整数", ErrImageSchedule)
				}
			case "log_replies", "model_explanation", "block_reply_rules":
				if _, ok := value.(bool); !ok {
					return nil, fmt.Errorf("%w：模型回复开关必须为布尔值", ErrImageSchedule)
				}
			case "reply_rules":
				rawRules, ok := value.(string)
				if !ok {
					return nil, fmt.Errorf("%w：回复分类规则必须是文本", ErrImageSchedule)
				}
				rules, err := normalizeReplyRules(rawRules)
				if err != nil {
					return nil, err
				}
				value = rules
			case "policy_keywords", "policy_groups", "policy_exclusions":
				rawWords, ok := value.(string)
				if !ok {
					return nil, fmt.Errorf("%w：违规词必须是文本", ErrImageSchedule)
				}
				words, err := normalizePolicyKeywords(rawWords, key == "policy_groups")
				if err != nil {
					return nil, err
				}
				value = words
			case "cleanup_mb", "account_daily_limit", "api_budget_secs", "task_budget_secs", "result_reserve_secs", "retry_min_secs", "poll_retries", "multi_retries", "active_poll_extend_secs", "retry_poll_extend_secs", "recheck_wait_secs", "download_retries", "save_retries", "account_retries", "poll_timeout_secs":
				if _, ok := nonNegativeInteger(value); !ok {
					return nil, fmt.Errorf("%w：请输入非负整数", ErrImageSchedule)
				}
			case "api_partial", "task_partial", "adaptive_poll_enabled", "async_4_quick_confirm", "poll_recheck", "shared_retries":
				if _, ok := value.(bool); !ok {
					return nil, ErrImageSchedule
				}
			case "poll_initial_wait_secs", "poll_interval_secs":
				if value == nil {
					return nil, ErrImageSchedule
				}
			}
			image[key] = value
			delete(values, field)
		}
	}
	for field, key := range accountFields {
		if value, ok := values[field]; ok {
			account[key] = value
			delete(values, field)
		}
	}
	if value, ok := values["image_storage"]; ok {
		if storage, ok := value.(map[string]any); ok {
			previous, _ := image["storage"].(map[string]any)
			if storage["webdav_password"] == nil || storage["webdav_password"] == "" {
				storage["webdav_password"] = previous["webdav_password"]
			}
			delete(storage, "has_webdav_password")
		}
		image["storage"] = value
		delete(values, "image_storage")
	}
	raw["image"], raw["account"] = image, account
	for key, value := range values {
		if key != "api-key" {
			if key == "proxy_runtime" {
				value = preserveClearance(raw[key], value)
			}
			raw[key] = value
		}
	}
	data, err := yaml.Marshal(raw)
	if err != nil {
		return nil, err
	}
	current := Config{Image: c.Image, Account: c.Account, DefaultModel: c.DefaultModel, ThinkingEffort: c.ThinkingEffort, Cache: c.Cache}
	if err := yaml.Unmarshal(data, &current); err != nil {
		return nil, fmt.Errorf("%w：请检查字段类型", ErrImageSchedule)
	}
	if err := current.Image.validateSchedule(); err != nil {
		return nil, err
	}
	if err := replaceSettings(c.path, data); err != nil {
		return nil, err
	}
	c.raw, c.RequestLimits = raw, limits
	c.Proxy, c.BaseURL, c.SystemPrompt, c.DefaultModel, c.ThinkingEffort, c.Account, c.Image, c.ProxyRuntime, c.Cache = current.Proxy, current.BaseURL, current.SystemPrompt, current.DefaultModel, current.ThinkingEffort, current.Account, current.Image, current.ProxyRuntime, current.Cache
	c.ImageModelName = current.ImageModelName
	c.ModelAliases = current.ModelAliases
	if current.MaxUploadMB > 0 {
		c.MaxUploadMB = current.MaxUploadMB
	}
	if c.ImageModelName == "" {
		c.ImageModelName = defaultImageModelName
	}
	return c.publicLocked(), nil
}

func (l *RequestLimits) apply(values map[string]any) error {
	for _, field := range []struct {
		key     string
		target  *int
		invalid error
	}{
		{"request_concurrency", &l.RequestConcurrency, ErrInvalidRequestConcurrency},
		{"request_queue_size", &l.QueueSize, ErrInvalidQueueSize},
		{"request_queue_timeout_secs", &l.QueueTimeoutSeconds, ErrInvalidQueueTimeout},
	} {
		if value, ok := values[field.key]; ok {
			number, valid := nonNegativeInteger(value)
			if !valid {
				return field.invalid
			}
			*field.target = number
		}
	}
	if l.QueueTimeoutSeconds < 1 || l.QueueTimeoutSeconds > 3600 {
		return ErrInvalidQueueTimeout
	}
	return nil
}

func nonNegativeInteger(value any) (int, bool) {
	switch number := value.(type) {
	case int:
		return number, number >= 0
	case float64:
		limit := int(number)
		return limit, limit >= 0 && float64(limit) == number
	default:
		return 0, false
	}
}

func writeSettings(path string, raw map[string]any) error {
	data, err := yaml.Marshal(raw)
	if err != nil {
		return err
	}
	return replaceSettings(path, data)
}

func replaceSettings(path string, data []byte) error {
	// Keep a deployment's config symlink intact and write next to its target.
	info, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if info != nil && info.Mode()&os.ModeSymlink != 0 {
		path, err = filepath.EvalSymlinks(path)
		if err != nil {
			return err
		}
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".chatgpt2api-config-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func (c *Config) publicLocked() map[string]any {
	result := publicCopy(c.raw)
	delete(result, "image")
	delete(result, "account")
	result["request_concurrency"] = c.RequestConcurrency
	result["request_queue_size"] = c.QueueSize
	result["request_queue_timeout_secs"] = c.QueueTimeoutSeconds
	result["image_model_name"] = c.ImageModelName
	aliases := maps.Clone(c.ModelAliases)
	if aliases == nil {
		aliases = map[string]string{}
	}
	result["model_aliases"] = aliases
	result["global_system_prompt"] = c.SystemPrompt
	result["image_generation_prompt"] = c.Image.GenerationPrompt
	result["image_edit_prompt"] = c.Image.EditPrompt
	result["image_policy_keywords"] = c.Image.PolicyKeywords
	result["image_policy_groups"] = c.Image.PolicyGroups
	result["image_policy_exclusions"] = c.Image.PolicyExclusions
	result["image_reply_rules"] = c.Image.ReplyRules
	result["image_block_reply_rules"] = c.Image.BlockReplyRules
	result["image_reply_rule_version"] = c.Image.ReplyRuleVersion()
	result["image_model_explanation"] = c.Image.ModelExplanation
	result["image_policy_hint"] = c.Image.PolicyHint
	result["image_error_mode"] = c.Image.ErrorMode
	result["image_error_max_chars"] = c.Image.ErrorMaxChars
	result["image_log_replies"] = c.Image.LogReplies
	result["image_retention_days"] = c.Image.RetentionDays
	result["image_poll_timeout_secs"] = c.Image.PollTimeoutSeconds
	result["image_poll_interval_secs"] = c.Image.PollIntervalSeconds
	result["image_poll_initial_wait_secs"] = c.Image.PollInitialWaitSeconds
	result["image_account_concurrency"] = c.Image.AccountConcurrency
	result["image_account_retries"] = c.Image.AccountRetries
	result["image_api_budget_secs"] = c.Image.APIBudget
	result["image_task_budget_secs"] = c.Image.TaskBudget
	result["image_result_reserve_secs"] = c.Image.ResultReserve
	result["image_retry_min_secs"] = c.Image.RetryMinimum
	result["image_poll_retries"] = c.Image.PollRetries
	result["image_adaptive_poll_enabled"] = c.Image.AdaptivePoll
	result["image_active_poll_extend_secs"] = c.Image.ActivePollExtend
	result["image_retry_poll_extend_secs"] = c.Image.RetryPollExtend
	result["image_async_4_quick_confirm"] = c.Image.Async4QuickConfirm
	result["image_poll_recheck"] = c.Image.PollRecheck
	result["image_recheck_wait_secs"] = c.Image.RecheckWait
	result["image_shared_retries"] = c.Image.SharedRetries
	result["image_multi_retries"] = c.Image.MultiRetries
	result["image_download_retries"] = c.Image.DownloadRetries
	result["image_save_retries"] = c.Image.SaveRetries
	result["image_api_partial"] = c.Image.APIPartial
	result["image_task_partial"] = c.Image.TaskPartial

	result["image_account_daily_limit"] = c.Image.AccountDailyLimit
	result["image_codex_model"] = c.Image.CodexModel
	result["image_codex_image_model"] = c.Image.CodexImageModel
	result["image_min_free_mb"] = c.Image.MinFreeMB
	result["image_cleanup_mb"] = c.Image.CleanupMB
	result["refresh_account_interval_minute"] = c.Account.RefreshIntervalMinute
	result["auto_remove_invalid_accounts"] = c.Account.AutoRemoveInvalid
	result["remove_conversation_after_result"] = c.Account.RemoveConversation
	storage := map[string]any{}
	data, _ := yaml.Marshal(c.Image.Storage)
	yaml.Unmarshal(data, &storage)
	storage["has_webdav_password"] = c.Image.Storage.WebDAVPassword != ""
	delete(storage, "webdav_password")
	result["image_storage"] = storage
	maskSecrets(result)
	return result
}
func publicCopy(values map[string]any) map[string]any {
	data, _ := yaml.Marshal(values)
	result := map[string]any{}
	yaml.Unmarshal(data, &result)
	delete(result, "api-key")
	return result
}
func maskSecrets(values map[string]any) {
	if runtime, ok := values["proxy_runtime"].(map[string]any); ok {
		if clearance, ok := runtime["clearance"].(map[string]any); ok {
			cookies, _ := clearance["cf_cookies"].(string)
			token, _ := clearance["cf_clearance"].(string)
			clearance["has_cf_cookies"] = cookies != ""
			clearance["has_cf_clearance"] = token != ""
			delete(clearance, "cf_cookies")
			delete(clearance, "cf_clearance")
		}
	}
}
func preserveClearance(current any, incoming any) any {
	next, ok := incoming.(map[string]any)
	if !ok {
		return incoming
	}
	previous, _ := current.(map[string]any)
	previousClearance, _ := previous["clearance"].(map[string]any)
	clearance, _ := next["clearance"].(map[string]any)
	if clearance == nil {
		return incoming
	}
	if clearance["has_cf_cookies"] == true && clearance["cf_cookies"] == nil {
		clearance["cf_cookies"] = previousClearance["cf_cookies"]
	}
	if clearance["has_cf_clearance"] == true && clearance["cf_clearance"] == nil {
		clearance["cf_clearance"] = previousClearance["cf_clearance"]
	}
	delete(clearance, "has_cf_cookies")
	delete(clearance, "has_cf_clearance")
	return next
}
