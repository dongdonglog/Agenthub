// Package config 负责加载并校验运行配置。
//
// 优先级从高到低为环境变量、配置文件、内置默认值。加载失败时返回带字段名的错误，
// 错误信息不包含字段值，避免密钥进入日志。
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// ChannelMode 是消息通道模式。
type ChannelMode string

const (
	// ChannelOff 只启动服务骨架（健康检查、管理面），不接消息。
	ChannelOff ChannelMode = "off"
	// ChannelFeishu 接入飞书自建应用。
	ChannelFeishu ChannelMode = "feishu"
	// ChannelDingtalk 接入钉钉机器人（Stream 模式）。
	ChannelDingtalk ChannelMode = "dingtalk"
)

// Config 是服务的全部运行配置。
type Config struct {
	Env     string        `yaml:"env"`
	Channel ChannelMode   `yaml:"channel"`
	HTTP    HTTPConfig    `yaml:"http"`
	Search  SearchConfig  `yaml:"search"`
	Admin   AdminConfig   `yaml:"admin"`
	DB      DBConfig      `yaml:"db"`
	Storage StorageConfig `yaml:"storage"`
	// RetentionDays 是历史数据保留天数；0 表示不清理。
	RetentionDays int `yaml:"retention_days"`
	// MaxConcurrentRuns 是跨会话并发运行上限。
	MaxConcurrentRuns int `yaml:"max_concurrent_runs"`
	// RateLimitPerMin 是每会话每分钟消息上限；0 表示不限。
	RateLimitPerMin int `yaml:"rate_limit_per_min"`
	// QueueTTLSeconds 是消息在队列中的最长等待秒数；0 表示不限制。
	QueueTTLSeconds int `yaml:"queue_ttl_seconds"`
	// DeliveryLeaseSeconds 是投递领取租约，应大于单次通道调用可能耗时。
	DeliveryLeaseSeconds int `yaml:"delivery_lease_seconds"`
	// OutboundQPS 是跨会话共享的出站消息速率；0 表示不限。
	OutboundQPS int `yaml:"outbound_qps"`
	// BusinessTimezone 是跨天自动换代使用的业务时区，空表示 Asia/Shanghai。
	//
	// @remarks 容器默认 UTC，若直接按 UTC 切天，北京时间 08:00 前的消息
	// 仍算「昨天」，pi 会话文件会继续追加前一天的工具结果。
	BusinessTimezone string              `yaml:"business_timezone"`
	Webhook          WebhookConfig       `yaml:"webhook"`
	Feishu           FeishuConfig        `yaml:"feishu"`
	Dingtalk         DingtalkConfig      `yaml:"dingtalk"`
	Pi               PiConfig            `yaml:"pi"`
	Agent            AgentConfig         `yaml:"agent"`
	AIOps            AIOpsConfig         `yaml:"aiops"`
	HA               HAConfig            `yaml:"ha"`
	Support          SupportConfig       `yaml:"support"`
	Website          WebsiteConfig       `yaml:"website"`
	Skills           SkillUpdateConfig   `yaml:"skills"`
	Observability    ObservabilityConfig `yaml:"observability"`
	Log              LogConfig           `yaml:"log"`
}

// AIOpsConfig 是 Prometheus Alertmanager 告警接入配置。
type AIOpsConfig struct {
	Enabled        bool              `yaml:"enabled"`
	Token          string            `yaml:"token"`
	ChatID         string            `yaml:"chat_id"`
	RunbookDir     string            `yaml:"runbook_dir"`
	ServiceCatalog string            `yaml:"service_catalog"`
	MaxAlerts      int               `yaml:"max_alerts"`
	RatePerMin     int               `yaml:"rate_per_min"`
	SourceTokens   map[string]string `yaml:"source_tokens"`
}

// WebsiteConfig 是官网受控发布配置。
//
// @remarks 发布动作由 Go 执行（MCP 工具），模型只提交请求；权限以
// 平台事件里稳定的群/发送者 ID 为准，空清单表示全部拒绝（fail closed）。
type WebsiteConfig struct {
	// ReleaseChats 是允许发起发布的群 ID 白名单。
	ReleaseChats []string `yaml:"release_chats"`
	// ReleaseUsers 是允许发起发布的发送者 open_id 白名单。
	ReleaseUsers []string `yaml:"release_users"`
	// RollbackUsers 是允许发起恢复（回滚）的发送者 open_id 白名单。
	RollbackUsers []string `yaml:"rollback_users"`
	// RepoURL 固定为官网前端仓库地址。
	RepoURL string `yaml:"repo_url"`
	// Branch 固定为发布分支，默认 main。
	Branch string `yaml:"branch"`
	// JenkinsJob 是官网前端发布流水线作业名。
	JenkinsJob string `yaml:"jenkins_job"`
	// GitTokenEnv 是存放 GitLab 访问令牌的环境变量名。
	GitTokenEnv string `yaml:"git_token_env"`
	// WorkDir 是发布动作的隔离工作目录。
	WorkDir string `yaml:"work_dir"`
	// LiveURL 是官网正式入口，用于上线后核对页面摘要。
	LiveURL string `yaml:"live_url"`
}

// SkillUpdateConfig 是飞书聊天更新共享技能库的权限配置。
//
// @remarks 空清单表示全部拒绝（fail closed）；仅平台事件里的稳定群/发送者 ID 生效。
type SkillUpdateConfig struct {
	// UpdateChats 是允许发起技能更新的群/会话 ID 白名单。
	UpdateChats []string `yaml:"update_chats"`
	// UpdateUsers 是允许发起技能更新的发送者 open_id 白名单。
	UpdateUsers []string `yaml:"update_users"`
}

// HAConfig 是单活入口选主配置。
type HAConfig struct {
	Enabled bool `yaml:"enabled"`
}

// SupportConfig 是技术支持工单入口配置。
type SupportConfig struct {
	Enabled      bool   `yaml:"enabled"`
	Token        string `yaml:"token"`
	ChatID       string `yaml:"chat_id"`
	EmployeeID   string `yaml:"employee_id"`
	KnowledgeDir string `yaml:"knowledge_dir"`
	Team         string `yaml:"team"`
}

// ObservabilityConfig 是只读观测工具连接配置。
type ObservabilityConfig struct {
	PrometheusURL      string   `yaml:"prometheus_url"`
	PrometheusToken    string   `yaml:"prometheus_token"`
	PrometheusUser     string   `yaml:"prometheus_user"`
	PrometheusPassword string   `yaml:"prometheus_password"`
	LokiURL            string   `yaml:"loki_url"`
	LokiToken          string   `yaml:"loki_token"`
	LokiUser           string   `yaml:"loki_user"`
	LokiPassword       string   `yaml:"loki_password"`
	TempoURL           string   `yaml:"tempo_url"`
	TempoToken         string   `yaml:"tempo_token"`
	TempoUser          string   `yaml:"tempo_user"`
	TempoPassword      string   `yaml:"tempo_password"`
	K8sEnabled         bool     `yaml:"k8s_enabled"`
	KubectlBin         string   `yaml:"kubectl_bin"`
	K8sNamespaces      []string `yaml:"k8s_namespaces"`
	// OpsMCPBin 是内置 ops MCP server 路径；为空时自动查找可执行文件旁。
	OpsMCPBin string `yaml:"ops_mcp_bin"`
}

// HTTPConfig 是健康检查与指标监听配置。
type HTTPConfig struct {
	Addr string `yaml:"addr"`
}

// AdminConfig 是管理面监听配置。
//
// @remarks 管理面没有内置登录，部署时必须限制来源（内网或网关）。
type AdminConfig struct {
	Addr string `yaml:"addr"`
	// Token 非空时管理面要求 Bearer Token 或登录 Cookie；为空表示不鉴权。
	Token string `yaml:"token"`
	// OperatorToken 是可执行写操作（重置、审批、动作）的操作员令牌。
	OperatorToken string `yaml:"operator_token"`
	// ViewToken 是只读令牌。
	ViewToken string `yaml:"view_token"`
}

// DBConfig 是 PostgreSQL 连接配置。
type DBConfig struct {
	URL      string `yaml:"url"`
	MaxConns int32  `yaml:"max_conns"`
}

// StorageConfig 是附件与产物存储配置。
type StorageConfig struct {
	Dir string `yaml:"dir"`
	// ArtifactMaxBytes 是单个交付物大小上限，默认 20MB。
	ArtifactMaxBytes int64 `yaml:"artifact_max_bytes"`
	// ArtifactMaxCount 是单次运行最多交付的产物数量，默认 10。
	ArtifactMaxCount int `yaml:"artifact_max_count"`
	// ArtifactMaxTotal 是单次运行产物总量上限，默认 50MB。
	ArtifactMaxTotal int64 `yaml:"artifact_max_total"`
}

// WebhookConfig 是飞书事件回调监听配置。
//
// @remarks 该监听需要被飞书访问，部署时应前置网关并限制来源；
// 其余监听保持回环。
type WebhookConfig struct {
	Addr string `yaml:"addr"`
}

// FeishuConfig 是飞书通道配置。
type FeishuConfig struct {
	// Transport 是事件传输方式：websocket（长连接，默认）或 webhook（回调地址）。
	Transport string `yaml:"transport"`
	// Domain 是开放平台地址，Lark 海外部署可覆盖。
	Domain            string   `yaml:"domain"`
	AppID             string   `yaml:"app_id"`
	AppSecret         string   `yaml:"app_secret"`
	VerificationToken string   `yaml:"verification_token"`
	EncryptKey        string   `yaml:"encrypt_key"`
	BotOpenID         string   `yaml:"bot_open_id"`
	AllowedUsers      []string `yaml:"allowed_users"`
	AllowedChats      []string `yaml:"allowed_chats"`
	// AdminUsers 是允许跨会话干预的管理员 open_id。
	AdminUsers []string `yaml:"admin_users"`
	// RequireMention 为 true 时群聊必须 @机器人 才触发。
	RequireMention bool `yaml:"require_mention"`
	// MentionFreeChats 中的群聊不要求 @机器人（用于测试群）。
	MentionFreeChats []string `yaml:"mention_free_chats"`
	// CardActionEnabled 为 true 时卡片带停止按钮，并启用回调入口。
	CardActionEnabled bool `yaml:"card_action_enabled"`
}

// DingtalkConfig 是钉钉机器人配置。
type DingtalkConfig struct {
	ClientID     string `yaml:"client_id"`
	ClientSecret string `yaml:"client_secret"`
	// RequireMention 为 true 时群聊必须 @机器人。
	RequireMention bool     `yaml:"require_mention"`
	AllowedUsers   []string `yaml:"allowed_users"`
	AllowedChats   []string `yaml:"allowed_chats"`
	// GroupOpen 为 true 时群聊消息不再按用户白名单过滤。
	GroupOpen bool `yaml:"group_open"`
	// BotName 用于去掉文本开头的 @机器人。
	BotName string `yaml:"bot_name"`
}

// PiConfig 是 pi 运行时配置。
type PiConfig struct {
	Bin            string `yaml:"bin"`
	Tools          string `yaml:"tools"`
	AgentDir       string `yaml:"agent_dir"`
	SessionDir     string `yaml:"session_dir"`
	WorkspaceDir   string `yaml:"workspace_dir"`
	Isolation      string `yaml:"isolation"`
	TimeoutSeconds int    `yaml:"timeout_seconds"`
}

// AgentConfig 是模型与执行配置。
type AgentConfig struct {
	// 模型配置只走 <数据目录>/settings.yaml（providers/models/routes）；
	// 旧的单供应商字段（provider/model/base_url/api_key/fallback_model/vision_model）
	// 已随 v1 迁移路径一并删除，不要再加回来。
	// SystemPrompt 是基础系统提示词；技能内容会追加在其后。
	SystemPrompt string `yaml:"system_prompt"`
	// SkillsDir 是 Markdown 技能目录。
	SkillsDir string `yaml:"skills_dir"`
	// FirstByteTimeoutSeconds 是等待上游模型返回首字节的上限。
	//
	// @remarks 推理模型在「长系统提示 + 大量工具 + 图片」时首字节可能远超 90s，
	// 超时会被判为模型故障并触发熔断，表现为「pi 运行失败: error」。
	FirstByteTimeoutSeconds int `yaml:"first_byte_timeout_seconds"`
	// StreamIdleTimeoutSeconds 是流式响应「块间空闲」的上限。
	//
	// @remarks 上游吐完首块后卡死时，只靠总时长会让客户端干等十分钟。
	// 每收到一块就重新计时，超过该值判定上游失速并给客户端明确信令。
	StreamIdleTimeoutSeconds int `yaml:"stream_idle_timeout_seconds"`
}

// LogConfig 是日志配置。
type LogConfig struct {
	Level  string `yaml:"level"`
	Format string `yaml:"format"`
}

// Load 读取配置文件并应用环境变量覆盖。
//
// @param path 配置文件路径；为空或文件不存在时只使用默认值与环境变量。
// @returns 已校验的配置；校验失败时返回错误。
func Load(path string) (*Config, error) {
	cfg := defaults()
	if path != "" {
		raw, err := os.ReadFile(path)
		switch {
		case err == nil:
			if err := yaml.Unmarshal(raw, &cfg); err != nil {
				return nil, fmt.Errorf("配置文件解析失败 %s: %w", path, err)
			}
		case errors.Is(err, os.ErrNotExist):
			// 允许缺失：容器里常见只给环境变量。
		default:
			return nil, fmt.Errorf("配置文件读取失败 %s: %w", path, err)
		}
	}
	applyEnv(&cfg)
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func defaults() Config {
	return Config{
		Env:     "development",
		Channel: ChannelOff,
		HTTP:    HTTPConfig{Addr: "127.0.0.1:8787"},
		Search:  SearchConfig{Provider: "off", Limit: 5, TimeoutSeconds: 12, Summarize: true},
		Admin:   AdminConfig{Addr: "127.0.0.1:8788"},
		DB:      DBConfig{MaxConns: 10},
		Storage: StorageConfig{
			Dir:              "./data",
			ArtifactMaxBytes: 20 << 20,
			ArtifactMaxCount: 10,
			ArtifactMaxTotal: 50 << 20,
		},
		AIOps:                AIOpsConfig{MaxAlerts: 20, RatePerMin: 120},
		HA:                   HAConfig{},
		Support:              SupportConfig{EmployeeID: "tech-support"},
		Observability:        ObservabilityConfig{},
		RetentionDays:        90,
		MaxConcurrentRuns:    4,
		QueueTTLSeconds:      6 * 3600,
		DeliveryLeaseSeconds: 120,
		OutboundQPS:          0,
		BusinessTimezone:     "Asia/Shanghai",
		Webhook:              WebhookConfig{Addr: "127.0.0.1:8789"},
		Feishu: FeishuConfig{
			Transport:      "websocket",
			Domain:         "https://open.feishu.cn",
			RequireMention: true,
		},
		Pi: PiConfig{
			Bin:            "pi",
			Tools:          "read,bash,edit,write,grep,find,ls,tool_search",
			Isolation:      "namespace",
			TimeoutSeconds: 600,
		},
		Dingtalk: DingtalkConfig{
			RequireMention: true,
		},
		Agent: AgentConfig{
			FirstByteTimeoutSeconds:  300,
			StreamIdleTimeoutSeconds: 120,
		},
		Website: WebsiteConfig{
			RepoURL:     "https://gitlab.mango-robotics.com/official-website/frontend.git",
			Branch:      "main",
			JenkinsJob:  "pro-official-website-web",
			GitTokenEnv: "AGENTHUB_WEBSITE_GIT_TOKEN",
		},
		Log: LogConfig{Level: "info", Format: "json"},
	}
}

func applyEnv(cfg *Config) {
	setStr(&cfg.Env, "AGENTHUB_ENV")
	setStr((*string)(&cfg.Channel), "AGENTHUB_CHANNEL")
	setStr(&cfg.HTTP.Addr, "AGENTHUB_HTTP_ADDR")
	setStr(&cfg.Search.Provider, "AGENTHUB_SEARCH_PROVIDER")
	setStr(&cfg.Search.Endpoint, "AGENTHUB_SEARCH_ENDPOINT")
	setStr(&cfg.Search.APIKey, "AGENTHUB_SEARCH_API_KEY")
	setStr(&cfg.Search.Proxy, "AGENTHUB_SEARCH_PROXY")
	setInt(&cfg.Search.Limit, "AGENTHUB_SEARCH_LIMIT")
	setInt(&cfg.Search.TimeoutSeconds, "AGENTHUB_SEARCH_TIMEOUT_SECONDS")
	setBool(&cfg.Search.Summarize, "AGENTHUB_SEARCH_SUMMARIZE")
	setStr(&cfg.Admin.Addr, "AGENTHUB_ADMIN_ADDR")
	setStr(&cfg.Admin.Token, "AGENTHUB_ADMIN_TOKEN")
	setStr(&cfg.Admin.OperatorToken, "AGENTHUB_ADMIN_OPERATOR_TOKEN")
	setStr(&cfg.Admin.ViewToken, "AGENTHUB_ADMIN_VIEW_TOKEN")
	setStr(&cfg.DB.URL, "AGENTHUB_DB_URL")
	setInt32(&cfg.DB.MaxConns, "AGENTHUB_DB_MAX_CONNS")
	setStr(&cfg.Storage.Dir, "AGENTHUB_DATA_DIR")
	setInt64(&cfg.Storage.ArtifactMaxBytes, "AGENTHUB_ARTIFACT_MAX_BYTES")
	setInt(&cfg.Storage.ArtifactMaxCount, "AGENTHUB_ARTIFACT_MAX_COUNT")
	setInt64(&cfg.Storage.ArtifactMaxTotal, "AGENTHUB_ARTIFACT_MAX_TOTAL")
	setInt(&cfg.RetentionDays, "AGENTHUB_RETENTION_DAYS")
	setInt(&cfg.MaxConcurrentRuns, "AGENTHUB_MAX_CONCURRENT_RUNS")
	setInt(&cfg.RateLimitPerMin, "AGENTHUB_RATE_LIMIT_PER_MIN")
	setInt(&cfg.QueueTTLSeconds, "AGENTHUB_QUEUE_TTL_SECONDS")
	setInt(&cfg.DeliveryLeaseSeconds, "AGENTHUB_DELIVERY_LEASE_SECONDS")
	setInt(&cfg.OutboundQPS, "AGENTHUB_OUTBOUND_QPS")
	setStr(&cfg.BusinessTimezone, "AGENTHUB_BUSINESS_TIMEZONE")
	setStr(&cfg.Webhook.Addr, "AGENTHUB_WEBHOOK_ADDR")
	setStr(&cfg.Feishu.Transport, "FEISHU_TRANSPORT")
	setStr(&cfg.Feishu.Domain, "FEISHU_DOMAIN")
	setStr(&cfg.Feishu.BotOpenID, "FEISHU_BOT_OPEN_ID")
	setStr(&cfg.Feishu.AppID, "FEISHU_APP_ID")
	setStr(&cfg.Feishu.AppSecret, "FEISHU_APP_SECRET")
	setStr(&cfg.Feishu.VerificationToken, "FEISHU_VERIFICATION_TOKEN")
	setStr(&cfg.Feishu.EncryptKey, "FEISHU_ENCRYPT_KEY")
	setList(&cfg.Feishu.AllowedUsers, "FEISHU_ALLOWED_USERS")
	setList(&cfg.Feishu.AllowedChats, "FEISHU_ALLOWED_CHATS")
	setList(&cfg.Feishu.AdminUsers, "FEISHU_ADMIN_OPEN_IDS")
	setBool(&cfg.Feishu.RequireMention, "FEISHU_REQUIRE_MENTION")
	setList(&cfg.Feishu.MentionFreeChats, "FEISHU_MENTION_FREE_CHATS")
	setBool(&cfg.Feishu.CardActionEnabled, "FEISHU_CARD_ACTION")
	setStr(&cfg.Pi.Bin, "PI_BIN")
	setStr(&cfg.Pi.Tools, "PI_TOOLS")
	setStr(&cfg.Pi.AgentDir, "PI_AGENT_DIR")
	setStr(&cfg.Pi.SessionDir, "PI_SESSION_DIR")
	setStr(&cfg.Pi.WorkspaceDir, "PI_WORKSPACE_DIR")
	setStr(&cfg.Pi.Isolation, "PI_ISOLATION")
	setList(&cfg.Website.ReleaseChats, "AGENTHUB_WEBSITE_RELEASE_CHATS")
	setList(&cfg.Website.ReleaseUsers, "AGENTHUB_WEBSITE_RELEASE_USERS")
	setList(&cfg.Website.RollbackUsers, "AGENTHUB_WEBSITE_ROLLBACK_USERS")
	setStr(&cfg.Website.RepoURL, "AGENTHUB_WEBSITE_REPO_URL")
	setStr(&cfg.Website.Branch, "AGENTHUB_WEBSITE_BRANCH")
	setStr(&cfg.Website.JenkinsJob, "AGENTHUB_WEBSITE_JENKINS_JOB")
	setStr(&cfg.Website.GitTokenEnv, "AGENTHUB_WEBSITE_GIT_TOKEN_ENV")
	setStr(&cfg.Website.WorkDir, "AGENTHUB_WEBSITE_WORK_DIR")
	setStr(&cfg.Website.LiveURL, "AGENTHUB_WEBSITE_LIVE_URL")
	setList(&cfg.Skills.UpdateChats, "AGENTHUB_SKILL_UPDATE_CHATS")
	setList(&cfg.Skills.UpdateUsers, "AGENTHUB_SKILL_UPDATE_USERS")
	setInt(&cfg.Pi.TimeoutSeconds, "PI_TIMEOUT_SECONDS")
	setStr(&cfg.Dingtalk.ClientID, "DINGTALK_CLIENT_ID")
	setStr(&cfg.Dingtalk.ClientSecret, "DINGTALK_CLIENT_SECRET")
	setBool(&cfg.Dingtalk.RequireMention, "DINGTALK_REQUIRE_MENTION")
	setList(&cfg.Dingtalk.AllowedUsers, "DINGTALK_ALLOWED_USERS")
	setList(&cfg.Dingtalk.AllowedChats, "DINGTALK_ALLOWED_CHATS")
	setBool(&cfg.Dingtalk.GroupOpen, "DINGTALK_GROUP_OPEN")
	setStr(&cfg.Dingtalk.BotName, "DINGTALK_BOT_NAME")
	setBool(&cfg.AIOps.Enabled, "AGENTHUB_AIOPS_ENABLED")
	setBool(&cfg.HA.Enabled, "AGENTHUB_HA_ENABLED")
	setBool(&cfg.Support.Enabled, "AGENTHUB_SUPPORT_ENABLED")
	setStr(&cfg.Support.Token, "AGENTHUB_SUPPORT_TOKEN")
	setStr(&cfg.Support.ChatID, "AGENTHUB_SUPPORT_CHAT_ID")
	setStr(&cfg.Support.EmployeeID, "AGENTHUB_SUPPORT_EMPLOYEE_ID")
	setStr(&cfg.Support.KnowledgeDir, "AGENTHUB_KNOWLEDGE_DIR")
	setStr(&cfg.Support.Team, "AGENTHUB_SUPPORT_TEAM")
	setStr(&cfg.AIOps.Token, "AGENTHUB_AIOPS_TOKEN")
	setStr(&cfg.AIOps.ChatID, "AGENTHUB_AIOPS_CHAT_ID")
	setStr(&cfg.AIOps.RunbookDir, "AGENTHUB_AIOPS_RUNBOOK_DIR")
	setStr(&cfg.AIOps.ServiceCatalog, "AGENTHUB_SERVICE_CATALOG")
	setStr(&cfg.Observability.PrometheusURL, "AGENTHUB_PROMETHEUS_URL")
	setStr(&cfg.Observability.PrometheusToken, "AGENTHUB_PROMETHEUS_TOKEN")
	setStr(&cfg.Observability.PrometheusUser, "AGENTHUB_PROMETHEUS_USER")
	setStr(&cfg.Observability.PrometheusPassword, "AGENTHUB_PROMETHEUS_PASSWORD")
	setStr(&cfg.Observability.LokiURL, "AGENTHUB_LOKI_URL")
	setStr(&cfg.Observability.LokiToken, "AGENTHUB_LOKI_TOKEN")
	setStr(&cfg.Observability.LokiUser, "AGENTHUB_LOKI_USER")
	setStr(&cfg.Observability.LokiPassword, "AGENTHUB_LOKI_PASSWORD")
	setStr(&cfg.Observability.TempoURL, "AGENTHUB_TEMPO_URL")
	setStr(&cfg.Observability.TempoToken, "AGENTHUB_TEMPO_TOKEN")
	setStr(&cfg.Observability.TempoUser, "AGENTHUB_TEMPO_USER")
	setStr(&cfg.Observability.TempoPassword, "AGENTHUB_TEMPO_PASSWORD")
	setBool(&cfg.Observability.K8sEnabled, "AGENTHUB_K8S_ENABLED")
	setStr(&cfg.Observability.KubectlBin, "AGENTHUB_KUBECTL_BIN")
	setList(&cfg.Observability.K8sNamespaces, "AGENTHUB_K8S_NAMESPACES")
	setStr(&cfg.Observability.OpsMCPBin, "AGENTHUB_OPS_MCP_BIN")
	setInt(&cfg.AIOps.MaxAlerts, "AGENTHUB_AIOPS_MAX_ALERTS")
	setInt(&cfg.AIOps.RatePerMin, "AGENTHUB_AIOPS_RATE_PER_MIN")
	if raw := os.Getenv("AGENTHUB_AIOPS_SOURCE_TOKENS"); raw != "" {
		_ = json.Unmarshal([]byte(raw), &cfg.AIOps.SourceTokens)
	}
	setStr(&cfg.Agent.SystemPrompt, "AGENTHUB_AGENT_SYSTEM_PROMPT")
	setStr(&cfg.Agent.SkillsDir, "AGENTHUB_AGENT_SKILLS_DIR")
	setInt(&cfg.Agent.FirstByteTimeoutSeconds, "AGENTHUB_MODEL_FIRST_BYTE_TIMEOUT_SECONDS")
	setInt(&cfg.Agent.StreamIdleTimeoutSeconds, "AGENTHUB_MODEL_STREAM_IDLE_TIMEOUT_SECONDS")
	setStr(&cfg.Log.Level, "AGENTHUB_LOG_LEVEL")
	setStr(&cfg.Log.Format, "AGENTHUB_LOG_FORMAT")
}

// Validate 校验配置的必要字段与取值范围。
//
// @throws 字段缺失或取值非法时返回错误，错误只包含字段名与原因。
func (c *Config) Validate() error {
	if err := c.Search.Validate(); err != nil {
		return err
	}
	if c.HTTP.Addr == "" {
		return errors.New("http.addr 不能为空")
	}
	if c.Admin.Addr == "" {
		return errors.New("admin.addr 不能为空")
	}
	if c.Webhook.Addr == "" {
		return errors.New("webhook.addr 不能为空")
	}
	if c.Storage.Dir == "" {
		return errors.New("storage.dir 不能为空")
	}
	if c.DB.URL != "" && !strings.HasPrefix(c.DB.URL, "postgres://") && !strings.HasPrefix(c.DB.URL, "postgresql://") {
		return errors.New("db.url 必须是 postgres:// 或 postgresql:// 连接串")
	}
	if c.DB.MaxConns <= 0 {
		return errors.New("db.max_conns 必须为正整数")
	}
	if !validLevel(c.Log.Level) {
		return fmt.Errorf("log.level 非法：%s", c.Log.Level)
	}
	if c.Log.Format != "json" && c.Log.Format != "text" {
		return fmt.Errorf("log.format 非法：%s", c.Log.Format)
	}
	switch c.Channel {
	case ChannelOff:
	case ChannelFeishu:
		if c.Feishu.AppID == "" {
			return errors.New("feishu.app_id 不能为空")
		}
		if c.Feishu.AppSecret == "" {
			return errors.New("feishu.app_secret 不能为空")
		}
		if c.Feishu.Transport != "websocket" && c.Feishu.Transport != "webhook" {
			return fmt.Errorf("feishu.transport 非法：%s", c.Feishu.Transport)
		}
		if c.Feishu.Transport == "websocket" && c.Feishu.Domain == "" {
			return errors.New("feishu.domain 不能为空")
		}
	case ChannelDingtalk:
		if c.Dingtalk.ClientID == "" {
			return errors.New("dingtalk.client_id 不能为空")
		}
		if c.Dingtalk.ClientSecret == "" {
			return errors.New("dingtalk.client_secret 不能为空")
		}
	default:
		return fmt.Errorf("channel 非法：%s", c.Channel)
	}
	if c.MaxConcurrentRuns <= 0 {
		c.MaxConcurrentRuns = 4
	}
	// 生产环境必须配管理面令牌。
	//
	// @remarks 管理面有 69 条路由，其中包含 K8s scale/restart 这类写操作。
	// 令牌全空等于完全放行，只在内网且前置网关时才是可接受的噪声级风险；
	// 生产环境直接拒绝启动，避免「忘了配」变成「默认不设防」。
	if c.Env == "production" &&
		c.Admin.Token == "" && c.Admin.OperatorToken == "" && c.Admin.ViewToken == "" {
		return errors.New("production 环境必须设置 AGENTHUB_ADMIN_TOKEN（或 operator/view 令牌），管理面不能无鉴权对外")
	}
	if c.RateLimitPerMin < 0 {
		return errors.New("rate_limit_per_min 不能为负数")
	}
	if c.QueueTTLSeconds < 0 {
		return errors.New("queue_ttl_seconds 不能为负数")
	}
	if c.DeliveryLeaseSeconds < 0 {
		return errors.New("delivery_lease_seconds 不能为负数")
	}
	if c.DeliveryLeaseSeconds == 0 {
		c.DeliveryLeaseSeconds = 120
	}
	if c.OutboundQPS < 0 {
		return errors.New("outbound_qps 不能为负数")
	}
	if c.Agent.FirstByteTimeoutSeconds < 0 {
		return errors.New("first_byte_timeout_seconds 不能为负数")
	}
	if c.Agent.StreamIdleTimeoutSeconds < 0 {
		return errors.New("stream_idle_timeout_seconds 不能为负数")
	}
	if c.Website.RepoURL == "" {
		c.Website.RepoURL = "https://gitlab.mango-robotics.com/official-website/frontend.git"
	}
	if c.Website.Branch == "" {
		c.Website.Branch = "main"
	}
	if c.Website.JenkinsJob == "" {
		c.Website.JenkinsJob = "pro-official-website-web"
	}
	if c.Website.GitTokenEnv == "" {
		c.Website.GitTokenEnv = "AGENTHUB_WEBSITE_GIT_TOKEN"
	}
	if c.BusinessTimezone != "" {
		if _, err := time.LoadLocation(c.BusinessTimezone); err != nil {
			return fmt.Errorf("business_timezone 不是合法时区: %s", c.BusinessTimezone)
		}
	}
	if c.Storage.ArtifactMaxBytes < 0 || c.Storage.ArtifactMaxCount < 0 || c.Storage.ArtifactMaxTotal < 0 {
		return errors.New("artifact 大小与数量上限不能为负数")
	}
	if c.Storage.ArtifactMaxBytes == 0 {
		c.Storage.ArtifactMaxBytes = 20 << 20
	}
	if c.Storage.ArtifactMaxCount == 0 {
		c.Storage.ArtifactMaxCount = 10
	}
	if c.Storage.ArtifactMaxTotal == 0 {
		c.Storage.ArtifactMaxTotal = 50 << 20
	}
	if c.RetentionDays < 0 {
		return errors.New("retention_days 不能为负数")
	}
	if c.AIOps.MaxAlerts <= 0 {
		c.AIOps.MaxAlerts = 20
	}
	if c.AIOps.RatePerMin <= 0 {
		c.AIOps.RatePerMin = 120
	}
	if c.AIOps.Enabled {
		if c.AIOps.Token == "" {
			return errors.New("aiops.token 不能为空")
		}
		if c.AIOps.ChatID == "" {
			return errors.New("aiops.chat_id 不能为空")
		}
	}
	if c.Support.EmployeeID == "" {
		c.Support.EmployeeID = "tech-support"
	}
	if c.Support.Enabled {
		if c.Support.Token == "" {
			return errors.New("support.token 不能为空")
		}
		if c.Support.ChatID == "" {
			return errors.New("support.chat_id 不能为空")
		}
	}
	return nil
}

func validLevel(level string) bool {
	switch level {
	case "debug", "info", "warn", "error":
		return true
	}
	return false
}

func setStr(dst *string, key string) {
	if v := os.Getenv(key); v != "" {
		*dst = v
	}
}

func setInt(dst *int, key string) {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			*dst = n
		}
	}
}

func setInt64(dst *int64, key string) {
	raw := os.Getenv(key)
	if raw == "" {
		return
	}
	if value, err := strconv.ParseInt(raw, 10, 64); err == nil {
		*dst = value
	}
}

func setInt32(dst *int32, key string) {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			*dst = int32(n)
		}
	}
}

func setBool(dst *bool, key string) {
	if v := os.Getenv(key); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			*dst = b
		}
	}
}

func setList(dst *[]string, key string) {
	if v := os.Getenv(key); v != "" {
		parts := strings.Split(v, ",")
		out := make([]string, 0, len(parts))
		for _, part := range parts {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		*dst = out
	}
}
