package app

// 平台配置:单一 YAML 覆盖 mode/storage/watch/incident/diagnosis/llm/executor/server。
// 未知字段拒绝;路径相对配置文件目录解析;校验拒绝负值、零 worker、未知模式与重复来源;
// 凭据不写入配置,由运行时从环境读取(见 Credentials)。

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"akira/internal/diagnosis"
	"akira/internal/model"

	"gopkg.in/yaml.v3"
)

// Config 是 start 命令的全部输入(手册 §6.3 目标配置)。
type Config struct {
	Mode    string `yaml:"mode"` // lite | full
	Storage struct {
		Path string `yaml:"path"`
	} `yaml:"storage"`
	Watch struct {
		Paths          []string `yaml:"paths"`
		PollIntervalMS int      `yaml:"poll_interval_ms"`
		MaxLineBytes   int      `yaml:"max_line_bytes"`
		FromStart      bool     `yaml:"from_start"`
		K8s            K8sWatch `yaml:"k8s"`
	} `yaml:"watch"`
	Incident struct {
		AggregateWindowSeconds int `yaml:"aggregate_window_seconds"`
	} `yaml:"incident"`
	Diagnosis struct {
		Mode string `yaml:"mode"` // react | workflow | plan
		// 指针区分"缺省(回填默认)"与"显式 0(拒绝)";手册要求拒绝零 worker 等非法值
		Workers        *int `yaml:"workers"`
		QueueCapacity  *int `yaml:"queue_capacity"`
		TimeoutSeconds *int `yaml:"timeout_seconds"`
		MaxAttempts    *int `yaml:"max_attempts"`
		// A09 迭代:单次尝试的调用预算(所有模式共用);缺省 8/16
		MaxLLMCalls  *int `yaml:"max_llm_calls"`
		MaxToolCalls *int `yaml:"max_tool_calls"`
		// 进程内令牌桶限流(每次 LLM/工具调用前消耗一个令牌);0 = 不限流(默认)
		RateLimitPerSec *int `yaml:"rate_limit_per_sec"`
		RateLimitBurst  *int `yaml:"rate_limit_burst"`
	} `yaml:"diagnosis"`
	LLM struct {
		Provider  string `yaml:"provider"` // mock | real
		Model     string `yaml:"model"`
		BaseURL   string `yaml:"base_url"`
		Embedding struct {
			Enabled bool    `yaml:"enabled"`
			Model   string  `yaml:"model"`
			Alpha   float64 `yaml:"alpha"` // 向量分权重 0-1,默认 0.6
		} `yaml:"embedding"`
	} `yaml:"llm"`
	Executor struct {
		Type                  string `yaml:"type"` // mock | docker
		Image                 string `yaml:"image"`
		OutputLimitBytes      int    `yaml:"output_limit_bytes"`
		CommandTimeoutSeconds int    `yaml:"command_timeout_seconds"`
		CPUs                  string `yaml:"cpus"` // CPU 配额,如 0.5(上限 2)
	} `yaml:"executor"`
	Server struct {
		Enabled     bool   `yaml:"enabled"`
		Addr        string `yaml:"addr"`
		AuthToken   string `yaml:"auth_token"`   // operator 级:查询+审批/写操作
		ViewerToken string `yaml:"viewer_token"` // viewer 级:仅查询(D03)
	} `yaml:"server"`
	Notifications struct {
		Enabled        bool   `yaml:"enabled"`
		WebhookURL     string `yaml:"webhook_url"`
		TimeoutSeconds int    `yaml:"timeout_seconds"`
		// 告警/诊断解耦:事件持久化成功立即发"已检测"通知,诊断终态再发报告通知;
		// AI 积压不拖累值班知悉时效。默认关闭,开启后同一事件会先后收到两条消息。
		AlertOnDetect bool `yaml:"alert_on_detect"`
	} `yaml:"notifications"`
	Rules []model.Rule `yaml:"rules"`

	// 解析后的派生值(非 YAML 字段)
	configDir string `yaml:"-"`
}

// K8sWatch 是 K8s 采集器的配置(阶段7独立里程碑)。
// 声明的真实资源与权限:kubectl --namespace <ns> get events / get pods,只读;
// 需要本机 kubeconfig 具备目标命名空间 events/pods 的读权限。
type K8sWatch struct {
	Enabled        bool   `yaml:"enabled"`
	Namespace      string `yaml:"namespace"`
	Context        string `yaml:"context"`
	PollIntervalMS int    `yaml:"poll_interval_ms"`
}

// Credentials 是运行时凭据:只从环境读取后显式传入,不落配置文件。
type Credentials struct {
	BaseURL string
	APIKey  string
	Model   string
}

// LoadConfig 读取并校验平台配置;所有相对路径按配置文件所在目录解析。
func LoadConfig(path string) (*Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("读配置失败: %w", err)
	}
	defer f.Close()

	dec := yaml.NewDecoder(f)
	dec.KnownFields(true) // 未知字段直接报错,不静默忽略拼错的键
	cfg := &Config{}
	if err := dec.Decode(cfg); err != nil {
		return nil, fmt.Errorf("解析配置 %s 失败: %w", path, err)
	}
	cfg.configDir, _ = filepath.Abs(filepath.Dir(path))
	applyDefaults(cfg)
	if err := validateConfig(cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Dir 返回配置文件目录(相对路径解析基准)。
func (c *Config) Dir() string { return c.configDir }

// resolve 相对路径 → 配置目录为基准的绝对路径;已是绝对路径原样返回。
func (c *Config) resolve(p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(c.configDir, p)
}

func applyDefaults(cfg *Config) {
	if cfg.Mode == "" {
		cfg.Mode = "lite"
	}
	if cfg.Storage.Path == "" {
		cfg.Storage.Path = "data/akira.db"
	}
	if len(cfg.Watch.Paths) == 0 {
		cfg.Watch.Paths = []string{"app.log"}
	}
	if cfg.Watch.PollIntervalMS == 0 {
		cfg.Watch.PollIntervalMS = 500
	}
	if cfg.Watch.MaxLineBytes == 0 {
		cfg.Watch.MaxLineBytes = 65536
	}
	if cfg.Incident.AggregateWindowSeconds == 0 {
		cfg.Incident.AggregateWindowSeconds = 2
	}
	if cfg.Diagnosis.Mode == "" {
		cfg.Diagnosis.Mode = "workflow"
	}
	if cfg.LLM.Provider == "" {
		cfg.LLM.Provider = "mock"
	}
	if cfg.Executor.Type == "" {
		cfg.Executor.Type = "mock"
	}
	if cfg.Executor.OutputLimitBytes == 0 {
		cfg.Executor.OutputLimitBytes = 65536
	}
	if cfg.Executor.CommandTimeoutSeconds == 0 {
		cfg.Executor.CommandTimeoutSeconds = 15
	}
	if cfg.Executor.CPUs == "" {
		cfg.Executor.CPUs = "0.5"
	}
	if cfg.Notifications.TimeoutSeconds == 0 {
		cfg.Notifications.TimeoutSeconds = 10
	}
	if cfg.Watch.K8s.Namespace == "" {
		cfg.Watch.K8s.Namespace = "default"
	}
	if cfg.Watch.K8s.PollIntervalMS == 0 {
		cfg.Watch.K8s.PollIntervalMS = 3000
	}
}

// 诊断段取值:缺省回填默认;显式 0/负值由 validateConfig 拒绝。
func (c *Config) DiagWorkers() int {
	if c.Diagnosis.Workers != nil {
		return *c.Diagnosis.Workers
	}
	return 1
}

func (c *Config) DiagQueueCapacity() int {
	if c.Diagnosis.QueueCapacity != nil {
		return *c.Diagnosis.QueueCapacity
	}
	return 64
}

func (c *Config) DiagTimeoutSeconds() int {
	if c.Diagnosis.TimeoutSeconds != nil {
		return *c.Diagnosis.TimeoutSeconds
	}
	return 120
}

func (c *Config) DiagMaxAttempts() int {
	if c.Diagnosis.MaxAttempts != nil {
		return *c.Diagnosis.MaxAttempts
	}
	return 3
}

// DiagMaxLLMCalls 单次尝试的 LLM 调用预算(A09 迭代);缺省 8,显式 0/负值拒绝。
func (c *Config) DiagMaxLLMCalls() int {
	if c.Diagnosis.MaxLLMCalls != nil {
		return *c.Diagnosis.MaxLLMCalls
	}
	return int(diagnosis.DefaultBudget.MaxLLMCalls)
}

func (c *Config) DiagMaxToolCalls() int {
	if c.Diagnosis.MaxToolCalls != nil {
		return *c.Diagnosis.MaxToolCalls
	}
	return int(diagnosis.DefaultBudget.MaxToolCalls)
}

// DiagRateLimitPerSec 诊断调用限速(令牌/秒);0 = 不限流。
func (c *Config) DiagRateLimitPerSec() int {
	if c.Diagnosis.RateLimitPerSec != nil {
		return *c.Diagnosis.RateLimitPerSec
	}
	return 0
}

func (c *Config) DiagRateLimitBurst() int {
	if c.Diagnosis.RateLimitBurst != nil {
		return *c.Diagnosis.RateLimitBurst
	}
	return 0
}

func validateConfig(cfg *Config) error {
	switch strings.ToLower(cfg.Mode) {
	case "lite", "full":
		cfg.Mode = strings.ToLower(cfg.Mode)
	default:
		return fmt.Errorf("mode 必须是 lite|full, got %q", cfg.Mode)
	}
	if cfg.Storage.Path == "" {
		return fmt.Errorf("storage.path 不能为空")
	}
	if len(cfg.Watch.Paths) == 0 {
		return fmt.Errorf("watch.paths 至少需要一个日志文件")
	}
	seen := map[string]bool{}
	for _, p := range cfg.Watch.Paths {
		if seen[p] {
			return fmt.Errorf("watch.paths 存在重复来源: %s", p)
		}
		seen[p] = true
	}
	if cfg.Watch.PollIntervalMS < 0 || cfg.Watch.MaxLineBytes < 0 {
		return fmt.Errorf("watch 轮询间隔/行字节上限不能为负")
	}
	if cfg.Watch.PollIntervalMS > 0 && cfg.Watch.PollIntervalMS < 50 {
		return fmt.Errorf("watch.poll_interval_ms 过低(>=50), 会空转 CPU")
	}
	if cfg.Incident.AggregateWindowSeconds < 0 {
		return fmt.Errorf("incident.aggregate_window_seconds 不能为负")
	}
	switch cfg.Diagnosis.Mode {
	case "react", "workflow", "plan":
	default:
		return fmt.Errorf("diagnosis.mode 必须是 react|workflow|plan, got %q", cfg.Diagnosis.Mode)
	}
	if cfg.Diagnosis.Workers != nil && *cfg.Diagnosis.Workers <= 0 {
		return fmt.Errorf("diagnosis.workers 必须 >= 1, got %d", *cfg.Diagnosis.Workers)
	}
	if cfg.Diagnosis.QueueCapacity != nil && *cfg.Diagnosis.QueueCapacity <= 0 {
		return fmt.Errorf("diagnosis.queue_capacity 必须 >= 1, got %d", *cfg.Diagnosis.QueueCapacity)
	}
	if cfg.Diagnosis.TimeoutSeconds != nil && *cfg.Diagnosis.TimeoutSeconds <= 0 {
		return fmt.Errorf("diagnosis.timeout_seconds 必须 >= 1, got %d", *cfg.Diagnosis.TimeoutSeconds)
	}
	if cfg.Diagnosis.MaxAttempts != nil && *cfg.Diagnosis.MaxAttempts <= 0 {
		return fmt.Errorf("diagnosis.max_attempts 必须 >= 1, got %d", *cfg.Diagnosis.MaxAttempts)
	}
	if cfg.Diagnosis.MaxLLMCalls != nil && *cfg.Diagnosis.MaxLLMCalls <= 0 {
		return fmt.Errorf("diagnosis.max_llm_calls 必须 >= 1, got %d", *cfg.Diagnosis.MaxLLMCalls)
	}
	if cfg.Diagnosis.MaxToolCalls != nil && *cfg.Diagnosis.MaxToolCalls <= 0 {
		return fmt.Errorf("diagnosis.max_tool_calls 必须 >= 1, got %d", *cfg.Diagnosis.MaxToolCalls)
	}
	if cfg.Diagnosis.RateLimitPerSec != nil && *cfg.Diagnosis.RateLimitPerSec < 0 {
		return fmt.Errorf("diagnosis.rate_limit_per_sec 不能为负, got %d", *cfg.Diagnosis.RateLimitPerSec)
	}
	if cfg.Diagnosis.RateLimitBurst != nil && *cfg.Diagnosis.RateLimitBurst < 0 {
		return fmt.Errorf("diagnosis.rate_limit_burst 不能为负, got %d", *cfg.Diagnosis.RateLimitBurst)
	}
	switch cfg.LLM.Provider {
	case "mock", "real":
	default:
		return fmt.Errorf("llm.provider 必须是 mock|real, got %q", cfg.LLM.Provider)
	}
	switch cfg.Executor.Type {
	case "mock", "docker":
	default:
		return fmt.Errorf("executor.type 必须是 mock|docker, got %q", cfg.Executor.Type)
	}
	if cfg.Executor.OutputLimitBytes < 0 || cfg.Executor.CommandTimeoutSeconds < 0 {
		return fmt.Errorf("executor 限额不能为负")
	}
	if v, err := strconv.ParseFloat(cfg.Executor.CPUs, 64); err != nil || v < 0.1 || v > 2 {
		return fmt.Errorf("executor.cpus 必须在 0.1-2 之间, got %q", cfg.Executor.CPUs)
	}
	if cfg.Server.Enabled && cfg.Server.Addr == "" {
		return fmt.Errorf("server.enabled=true 时必须提供 server.addr")
	}
	if cfg.LLM.Embedding.Enabled {
		switch {
		case cfg.LLM.Provider != "real":
			return fmt.Errorf("llm.embedding.enabled 需要真实模型链路(llm.provider=real)")
		case cfg.LLM.Embedding.Model == "":
			return fmt.Errorf("llm.embedding.enabled 时必须提供 embedding 模型名")
		case cfg.LLM.Embedding.Alpha < 0 || cfg.LLM.Embedding.Alpha > 1:
			return fmt.Errorf("llm.embedding.alpha 必须在 0-1 之间, got %v", cfg.LLM.Embedding.Alpha)
		}
	}
	if err := validateRules(cfg.Rules); err != nil {
		return err
	}
	// 任务7:配置声明 Lite 同样受离线约束 —— 网络选项与 lite 模式互斥
	if cfg.Mode == "lite" {
		if cfg.LLM.Provider == "real" {
			return fmt.Errorf("mode=lite 禁止 llm.provider=real")
		}
		if cfg.Executor.Type == "docker" {
			return fmt.Errorf("mode=lite 禁止 executor.type=docker")
		}
		if cfg.Server.Enabled {
			return fmt.Errorf("mode=lite 禁止 server.enabled")
		}
		if cfg.Notifications.WebhookURL != "" {
			return fmt.Errorf("mode=lite 禁止 notifications.webhook_url")
		}
		if cfg.Watch.K8s.Enabled {
			return fmt.Errorf("mode=lite 禁止 watch.k8s.enabled")
		}
		if cfg.LLM.Embedding.Enabled {
			return fmt.Errorf("mode=lite 禁止 llm.embedding.enabled")
		}
	}
	return nil
}

// validateRules 校验自定义规则:ID 唯一、组件非空、severity 非空、模式非空(编译校验在启动时由 detector 完成)。
func validateRules(rules []model.Rule) error {
	seen := map[string]bool{}
	for _, r := range rules {
		if r.ID == "" {
			return fmt.Errorf("规则缺少 id")
		}
		if seen[r.ID] {
			return fmt.Errorf("规则 id 重复: %s", r.ID)
		}
		seen[r.ID] = true
		if r.Pattern == "" {
			return fmt.Errorf("规则 %s 缺少 pattern", r.ID)
		}
		if r.Component == "" || r.Severity == "" {
			return fmt.Errorf("规则 %s 缺少 component/severity", r.ID)
		}
	}
	return nil
}

// EnforceLite 应用 --lite 硬策略:拒绝真实模型、Docker 执行器、外部通知渠道与
// K8s 采集,Lite 必须零网络(手册 §6.3)。
func (c *Config) EnforceLite() error {
	c.Mode = "lite"
	if c.LLM.Provider == "real" {
		return fmt.Errorf("lite 硬策略禁止真实模型(llm.provider=real);如需真实模型请用 full 模式")
	}
	if c.Executor.Type == "docker" {
		return fmt.Errorf("lite 硬策略禁止 Docker(executor.type=docker);如需容器取证请用 full 模式")
	}
	if c.Server.Enabled {
		return fmt.Errorf("lite 硬策略禁止启用外部服务端(server.enabled=true)")
	}
	if c.Notifications.WebhookURL != "" {
		return fmt.Errorf("lite 硬策略禁止外部通知渠道(notifications.webhook_url);Lite 下通知只记账不发送")
	}
	if c.Watch.K8s.Enabled {
		return fmt.Errorf("lite 硬策略禁止 K8s 采集(watch.k8s.enabled=true);kubectl 会访问集群网络")
	}
	if c.LLM.Embedding.Enabled {
		return fmt.Errorf("lite 硬策略禁止 embedding 检索(llm.embedding.enabled=true);embedding 会外呼 API")
	}
	c.LLM.Provider = "mock"
	c.Executor.Type = "mock"
	return nil
}

// StoragePath / WatchAbsPaths 返回解析后的绝对路径。
func (c *Config) StoragePath() string { return c.resolve(c.Storage.Path) }
func (c *Config) DataDir() string     { return filepath.Dir(c.StoragePath()) }
func (c *Config) WatchAbsPaths() []string {
	out := make([]string, 0, len(c.Watch.Paths))
	for _, p := range c.Watch.Paths {
		out = append(out, c.resolve(p))
	}
	return out
}
