// Package config loads and persists Sellbird configuration (sellbird.yaml / sellbird.local.yaml) and .env secrets.
package config

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const DefaultOptOutLine = "Not interested? Just let me know and I won't email you again."

// PreclearedSenderCountries lists countries supported by Precleared compliance checks.
var PreclearedSenderCountries = []string{
	"GB", "US", "CA", "DE", "FR", "AU", "IE", "NL", "ES", "IT", "LV", "AE", "EG", "QA",
}

var countryAliases = map[string]string{
	"UK":  "GB",
	"USA": "US",
	"UAE": "AE",
}

// PersonaConfig defines the outbound sender identity.
type PersonaConfig struct {
	Name     string `yaml:"name" json:"name"`
	Company  string `yaml:"company" json:"company"`
	Role     string `yaml:"role" json:"role"`
	Email    string `yaml:"email" json:"email"`
	LinkedIn string `yaml:"linkedin" json:"linkedin"`
	Tone     string `yaml:"tone" json:"tone"`
}

// OfferConfig defines the primary and first-email entry offers plus booking preferences.
type OfferConfig struct {
	Primary         string   `yaml:"primary" json:"primary"`
	Entry           string   `yaml:"entry" json:"entry"`
	EntryIdeas      []string `yaml:"entry_ideas,omitempty" json:"entry_ideas"`
	Goal            string   `yaml:"goal" json:"goal"`
	BookingMethod   string   `yaml:"booking_method" json:"booking_method"`
	BookingURL      string   `yaml:"booking_url" json:"booking_url"`
	MeetingDuration string   `yaml:"meeting_duration" json:"meeting_duration"`
	MeetingOwner    string   `yaml:"meeting_owner" json:"meeting_owner"`
}

// ProductConfig describes what Sellbird is selling.
type ProductConfig struct {
	Name               string            `yaml:"name" json:"name"`
	Description        string            `yaml:"description" json:"description"`
	Pricing            string            `yaml:"pricing" json:"pricing"`
	KeyBenefits        []string          `yaml:"key_benefits" json:"key_benefits"`
	ObjectionResponses map[string]string `yaml:"objection_responses" json:"objection_responses"`
	Offer              OfferConfig       `yaml:"offer" json:"offer"`
}

// ICPConfig defines the ideal customer profile and discovery targeting.
type ICPConfig struct {
	Industries      []string            `yaml:"industries" json:"industries"`
	CompanySize     string              `yaml:"company_size" json:"company_size"`
	Titles          []string            `yaml:"titles" json:"titles"`
	Geography       []string            `yaml:"geography" json:"geography"`
	HiringSignals   []string            `yaml:"hiring_signals,omitempty" json:"hiring_signals"`
	GeoCoordinates  map[string]string   `yaml:"geo_coordinates,omitempty" json:"geo_coordinates"`
	KeywordVariants map[string][]string `yaml:"keyword_variants,omitempty" json:"keyword_variants"`
}

// WarmupConfig controls the daily cold-send ramp for a new domain or mailbox.
type WarmupConfig struct {
	StartDate     string `yaml:"start_date" json:"start_date"`
	MinDays       int    `yaml:"min_days" json:"min_days"`
	StartSends    int    `yaml:"start_sends" json:"start_sends"`
	DailyIncrease int    `yaml:"daily_increase" json:"daily_increase"`
	DKIMSelector  string `yaml:"dkim_selector,omitempty" json:"dkim_selector"`
}

// DaysIn returns days elapsed since StartDate, or -1 if no warmup is configured.
func (w WarmupConfig) DaysIn(today time.Time) int {
	if strings.TrimSpace(w.StartDate) == "" {
		return -1
	}
	t, err := time.Parse("2006-01-02", strings.TrimSpace(w.StartDate))
	if err != nil {
		return -1
	}
	cur := time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.UTC)
	return int(cur.Sub(t).Hours() / 24)
}

// DailyCap calculates today's cold-email cap under the warmup ramp.
func (w WarmupConfig) DailyCap(ceiling int, today time.Time) int {
	days := w.DaysIn(today)
	if days < 0 {
		return ceiling
	}
	if days < w.MinDays {
		return 0
	}
	capVal := w.StartSends + (days-w.MinDays)*w.DailyIncrease
	if capVal < 0 {
		capVal = 0
	}
	if capVal > ceiling {
		return ceiling
	}
	return capVal
}

// SendWindowConfig restricts cold sends to office hours in each recipient's timezone.
type SendWindowConfig struct {
	Start             string `yaml:"start" json:"start"`
	End               string `yaml:"end" json:"end"`
	WeekdaysOnly      bool   `yaml:"weekdays_only" json:"weekdays_only"`
	RecipientTimezone bool   `yaml:"recipient_timezone" json:"recipient_timezone"`
}

// SignatureConfig defines an optional embedded email signature image.
type SignatureConfig struct {
	Logo      string `yaml:"logo" json:"logo"`
	Width     int    `yaml:"width" json:"width"`
	Alt       string `yaml:"alt" json:"alt"`
	Link      string `yaml:"link" json:"link"`
	Direction string `yaml:"direction" json:"direction"`
}

// EmailChannelConfig configures outbound email delivery and safety limits.
type EmailChannelConfig struct {
	Enabled          bool              `yaml:"enabled" json:"enabled"`
	Provider         string            `yaml:"provider" json:"provider"`
	MaxDailySends    int               `yaml:"max_daily_sends" json:"max_daily_sends"`
	PerInboxDailyCap int               `yaml:"per_inbox_daily_cap,omitempty" json:"per_inbox_daily_cap"`
	SendToRisky      bool              `yaml:"send_to_risky" json:"send_to_risky"`
	MinWriteScore    int               `yaml:"min_write_score,omitempty" json:"min_write_score"`
	RequireApproval  bool              `yaml:"require_approval" json:"require_approval"`
	LinkDomains      []string          `yaml:"link_domains,omitempty" json:"link_domains"`
	PhoneNumbers     []string          `yaml:"phone_numbers,omitempty" json:"phone_numbers"`
	MaxBounceRate    float64           `yaml:"max_bounce_rate" json:"max_bounce_rate"`
	FollowUps        *bool             `yaml:"follow_ups,omitempty" json:"follow_ups"`
	Warmup           WarmupConfig      `yaml:"warmup,omitempty" json:"warmup"`
	SendWindow       *SendWindowConfig `yaml:"send_window,omitempty" json:"send_window"`
	Signature        SignatureConfig   `yaml:"signature,omitempty" json:"signature"`
}

// FollowUpsEnabled reports whether multi-step follow-ups are enabled (defaults to true).
func (e EmailChannelConfig) FollowUpsEnabled() bool {
	if e.FollowUps == nil {
		return true
	}
	return *e.FollowUps
}

// ColdDailyCap returns today's cold email cap factoring in warmup.
func (e EmailChannelConfig) ColdDailyCap(today time.Time) int {
	return e.Warmup.DailyCap(e.MaxDailySends, today)
}

// LinkedInChannelConfig configures LinkedIn automation limits.
type LinkedInChannelConfig struct {
	Enabled             bool `yaml:"enabled" json:"enabled"`
	MaxDailyConnections int  `yaml:"max_daily_connections" json:"max_daily_connections"`
	MaxDailyMessages    int  `yaml:"max_daily_messages" json:"max_daily_messages"`
}

// ChannelsConfig groups communication channels.
type ChannelsConfig struct {
	Email    EmailChannelConfig    `yaml:"email" json:"email"`
	LinkedIn LinkedInChannelConfig `yaml:"linkedin" json:"linkedin"`
}

// QuietHoursConfig specifies when Sellbird pauses prospecting and writing.
type QuietHoursConfig struct {
	Start    string `yaml:"start" json:"start"`
	End      string `yaml:"end" json:"end"`
	Timezone string `yaml:"timezone" json:"timezone"`
}

// UsageConfig controls loop interval, budget limits, and quiet hours.
type UsageConfig struct {
	MaxDailyClaudePercent    int              `yaml:"max_daily_claude_percent" json:"max_daily_claude_percent"`
	HeartbeatIntervalMinutes int              `yaml:"heartbeat_interval_minutes" json:"heartbeat_interval_minutes"`
	QuietHours               QuietHoursConfig `yaml:"quiet_hours" json:"quiet_hours"`
}

// PreclearedConfig configures optional precleared.dev compliance checking.
type PreclearedConfig struct {
	Enabled         bool   `yaml:"enabled" json:"enabled"`
	SenderCountry   string `yaml:"sender_country" json:"sender_country"`
	AddressSource   string `yaml:"address_source" json:"address_source"`
	ProspectCountry string `yaml:"prospect_country" json:"prospect_country"`
}

// ComplianceConfig holds postal address, opt-out footer, DNC list, and Precleared settings.
type ComplianceConfig struct {
	Precleared    PreclearedConfig `yaml:"precleared" json:"precleared"`
	PostalAddress string           `yaml:"postal_address" json:"postal_address"`
	OptOutLine    string           `yaml:"opt_out_line" json:"opt_out_line"`
	DoNotContact  []string         `yaml:"do_not_contact" json:"do_not_contact"`
}

// WriterConfig customizes sequence length and email rules.
type WriterConfig struct {
	EmailRules     string `yaml:"email_rules,omitempty" json:"email_rules"`
	SequenceLength int    `yaml:"sequence_length,omitempty" json:"sequence_length"`
	RequireTip     bool   `yaml:"require_tip,omitempty" json:"require_tip"`
}

// BrainConfig selects the AI backend (pi, omp, opencode, antigravity, claude, codex, openai, anthropic, openrouter, ollama).
type BrainConfig struct {
	Provider        string `yaml:"provider" json:"provider"`
	Model           string `yaml:"model,omitempty" json:"model"`
	ReasoningEffort string `yaml:"reasoning_effort,omitempty" json:"reasoning_effort"`
	BaseURL         string `yaml:"base_url,omitempty" json:"base_url"`
	APIKeyEnv       string `yaml:"api_key_env,omitempty" json:"api_key_env"`
	Command         string `yaml:"command,omitempty" json:"command"`
}

// TextingConfig configures optional Twilio SMS support.
type TextingConfig struct {
	Enabled    bool             `yaml:"enabled" json:"enabled"`
	QuietHours QuietHoursConfig `yaml:"quiet_hours" json:"quiet_hours"`
}

// InboundConfig configures inbound web-form lead email parsing.
type InboundConfig struct {
	FormSenders []string `yaml:"form_senders" json:"form_senders"`
}

// MentionsConfig configures brand-mention monitoring.
type MentionsConfig struct {
	Sources         []string `yaml:"sources" json:"sources"`
	CheckEveryHours int      `yaml:"check_every_hours" json:"check_every_hours"`
}

// WebhookConfig configures outbound event delivery endpoints.
type WebhookConfig struct {
	URL       string   `yaml:"url" json:"url"`
	SecretEnv string   `yaml:"secret_env" json:"secret_env"`
	Events    []string `yaml:"events,omitempty" json:"events"`
}

// HandoffConfig configures optional MCP handoff on accepted offers.
type HandoffConfig struct {
	MCPURL    string            `yaml:"mcp_url" json:"mcp_url"`
	TokenEnv  string            `yaml:"token_env" json:"token_env"`
	Tool      string            `yaml:"tool" json:"tool"`
	Arguments map[string]string `yaml:"arguments" json:"arguments"`
}

// SellbirdConfig is the root configuration loaded from sellbird.local.yaml or sellbird.yaml.
type SellbirdConfig struct {
	Persona    PersonaConfig    `yaml:"persona" json:"persona"`
	Product    ProductConfig    `yaml:"product" json:"product"`
	ICP        ICPConfig        `yaml:"icp" json:"icp"`
	Channels   ChannelsConfig   `yaml:"channels" json:"channels"`
	Usage      UsageConfig      `yaml:"usage" json:"usage"`
	Compliance ComplianceConfig `yaml:"compliance" json:"compliance"`
	Writer     WriterConfig     `yaml:"writer,omitempty" json:"writer"`
	Brain      BrainConfig      `yaml:"brain,omitempty" json:"brain"`
	Texting    TextingConfig    `yaml:"texting,omitempty" json:"texting"`
	Inbound    InboundConfig    `yaml:"inbound,omitempty" json:"inbound"`
	Mentions   MentionsConfig   `yaml:"mentions,omitempty" json:"mentions"`
	Webhooks   []WebhookConfig  `yaml:"webhooks,omitempty" json:"webhooks"`
	Handoff    *HandoffConfig   `yaml:"handoff,omitempty" json:"handoff"`
}

// EnvConfig holds secret keys and provider credentials from .env and the environment.
type EnvConfig struct {
	GmailClientID         string
	GmailClientSecret     string
	M365ClientID          string
	M365TenantID          string
	SMTPHost              string
	SMTPPort              int
	SMTPUsername          string
	SMTPPassword          string
	IMAPHost              string
	IMAPPort              int
	IMAPUsername          string
	IMAPPassword          string
	InstantlyAPIKey       string
	ReoonAPIKey           string
	ZeroBounceAPIKey      string
	HunterAPIKey          string
	DataForSEOLogin       string
	DataForSEOPassword    string
	DataForSEOSandbox     string
	SerperAPIKey          string
	TinyFishAPIKey        string
	FirecrawlAPIKey       string
	FirecrawlAPIURL       string
	PreclearedAPIKey      string
	TrulyInboxAPIKey      string
	TrulyInboxWorkspaceID string
	TwilioAccountSID      string
	TwilioAuthToken       string
	TwilioFromNumber      string
	RedditClientID        string
	RedditClientSecret    string
	YouTubeAPIKey         string
	CloudflareAccountID   string
	CloudflareAPIToken    string
	LinkedInEmail         string
	LinkedInPassword      string
	ObscuraCDPURL         string
	OpenAIAPIKey          string
	AnthropicAPIKey       string
	OpenRouterAPIKey      string
	LLMAPIKey             string
	LLMBaseURL            string
	LLMModel              string
}

// HomeDir returns the active Sellbird workspace directory.
func HomeDir() string {
	if v := strings.TrimSpace(os.Getenv("SELLBIRD_HOME")); v != "" {
		return v
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "."
	}
	if _, err := os.Stat(filepath.Join(cwd, "sellbird.local.yaml")); err == nil {
		return cwd
	}
	if home, herr := os.UserHomeDir(); herr == nil && cwd == home {
		sbDir := filepath.Join(home, "sellbird")
		if _, err := os.Stat(filepath.Join(sbDir, "sellbird.local.yaml")); err == nil {
			return sbDir
		}
	}
	return cwd
}

// DBPath returns the SQLite database path under HomeDir.
func DBPath(home string) string {
	if p := strings.TrimSpace(os.Getenv("SELLBIRD_DB")); p != "" {
		return p
	}
	return filepath.Join(home, "data", "sellbird.db")
}

// ResolveConfigFile returns sellbird.local.yaml if present, otherwise sellbird.yaml.
func ResolveConfigFile(home string) string {
	local := filepath.Join(home, "sellbird.local.yaml")
	if _, err := os.Stat(local); err == nil {
		return local
	}
	return filepath.Join(home, "sellbird.yaml")
}

// DefaultConfig returns a valid baseline configuration with safe defaults.
func DefaultConfig() SellbirdConfig {
	followUps := true
	return SellbirdConfig{
		Persona: PersonaConfig{
			Name:    "Alex",
			Company: "Your Company",
			Role:    "Business Development",
			Email:   "alex@yourcompany.com",
			Tone:    "professional, consultative, confident",
		},
		Product: ProductConfig{
			Name:        "Your Product",
			Description: "Describe what your product does and who it's for",
			Pricing:     "Starting at $X/mo",
			KeyBenefits: []string{"Benefit 1", "Benefit 2"},
			Offer: OfferConfig{
				Goal:            "book_call",
				BookingMethod:   "calendar_link",
				MeetingDuration: "15 minutes",
			},
		},
		ICP: ICPConfig{
			Industries:  []string{"SaaS"},
			CompanySize: "10-200 employees",
			Titles:      []string{"Founder", "CEO"},
			Geography:   []string{"United States"},
		},
		Channels: ChannelsConfig{
			Email: EmailChannelConfig{
				Enabled:          true,
				Provider:         "gmail",
				MaxDailySends:    50,
				PerInboxDailyCap: 30,
				RequireApproval:  true,
				MaxBounceRate:    0.05,
				FollowUps:        &followUps,
				Warmup: WarmupConfig{
					MinDays:       14,
					StartSends:    5,
					DailyIncrease: 3,
				},
				Signature: SignatureConfig{
					Width:     120,
					Direction: "auto",
				},
			},
			LinkedIn: LinkedInChannelConfig{
				MaxDailyConnections: 20,
				MaxDailyMessages:    10,
			},
		},
		Usage: UsageConfig{
			MaxDailyClaudePercent:    80,
			HeartbeatIntervalMinutes: 15,
			QuietHours: QuietHoursConfig{
				Start:    "22:00",
				End:      "07:00",
				Timezone: "America/New_York",
			},
		},
		Compliance: ComplianceConfig{
			OptOutLine: DefaultOptOutLine,
			Precleared: PreclearedConfig{
				AddressSource: "unknown",
			},
		},
		Writer: WriterConfig{
			SequenceLength: 3,
		},
		Brain: BrainConfig{
			Provider: "auto",
		},
		Mentions: MentionsConfig{
			Sources:         []string{"hackernews", "news", "reddit", "youtube"},
			CheckEveryHours: 6,
		},
	}
}

// LoadConfig reads sellbird.local.yaml (or sellbird.yaml) and applies defaults.
func LoadConfig(home string) (SellbirdConfig, error) {
	cfg := DefaultConfig()
	path := ResolveConfigFile(home)
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, fmt.Errorf("read config %s: %w", path, err)
	}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("parse config %s: %w", path, err)
	}
	if cfg.Channels.Email.MaxDailySends < 0 {
		cfg.Channels.Email.MaxDailySends = 0
	}
	if cfg.Channels.Email.PerInboxDailyCap <= 0 {
		cfg.Channels.Email.PerInboxDailyCap = 30
	}
	if cfg.Usage.HeartbeatIntervalMinutes <= 0 {
		cfg.Usage.HeartbeatIntervalMinutes = 15
	}
	if cfg.Usage.QuietHours.Timezone == "" {
		cfg.Usage.QuietHours.Timezone = "UTC"
	}
	if cfg.Writer.SequenceLength <= 0 {
		cfg.Writer.SequenceLength = 3
	}
	if cfg.Brain.Provider == "" {
		cfg.Brain.Provider = "auto"
	}
	if cfg.Compliance.Precleared.SenderCountry != "" {
		upper := strings.ToUpper(strings.TrimSpace(cfg.Compliance.Precleared.SenderCountry))
		if alias, ok := countryAliases[upper]; ok {
			upper = alias
		}
		cfg.Compliance.Precleared.SenderCountry = upper
	}
	return cfg, nil
}

// SaveConfig writes cfg atomically to targetPath (usually sellbird.local.yaml).
func SaveConfig(path string, cfg SellbirdConfig) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	out, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, out, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ReadEnvMap parses a .env file into a key-value map.
func ReadEnvMap(home string) map[string]string {
	res := make(map[string]string)
	f, err := os.Open(filepath.Join(home, ".env"))
	if err != nil {
		return res
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		idx := strings.IndexByte(line, '=')
		if idx <= 0 {
			continue
		}
		k := strings.TrimSpace(line[:idx])
		v := strings.TrimSpace(line[idx+1:])
		if len(v) >= 2 && ((v[0] == '\'' && v[len(v)-1] == '\'') || (v[0] == '"' && v[len(v)-1] == '"')) {
			v = v[1 : len(v)-1]
		}
		res[k] = v
	}
	return res
}

// LoadEnv loads .env into EnvConfig (process environment variables override .env).
func LoadEnv(home string) EnvConfig {
	m := ReadEnvMap(home)
	get := func(k string) string {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
		return strings.TrimSpace(m[k])
	}
	getInt := func(k string, def int) int {
		if v := get(k); v != "" {
			if n, err := strconv.Atoi(v); err == nil {
				return n
			}
		}
		return def
	}
	fcKey, fcURL := get("FIRECRAWL_API_KEY"), get("FIRECRAWL_API_URL")
	if fcKey == "" || fcURL == "" {
		cliKey, cliURL := readFirecrawlCLICreds()
		if fcKey == "" {
			fcKey = cliKey
		}
		if fcURL == "" {
			fcURL = cliURL
		}
	}
	if fcURL == "" {
		fcURL = "https://api.firecrawl.dev"
	}
	return EnvConfig{
		GmailClientID:         get("GMAIL_CLIENT_ID"),
		GmailClientSecret:     get("GMAIL_CLIENT_SECRET"),
		M365ClientID:          get("M365_CLIENT_ID"),
		M365TenantID:          get("M365_TENANT_ID"),
		SMTPHost:              get("SMTP_HOST"),
		SMTPPort:              getInt("SMTP_PORT", 587),
		SMTPUsername:          get("SMTP_USERNAME"),
		SMTPPassword:          get("SMTP_PASSWORD"),
		IMAPHost:              get("IMAP_HOST"),
		IMAPPort:              getInt("IMAP_PORT", 993),
		IMAPUsername:          get("IMAP_USERNAME"),
		IMAPPassword:          get("IMAP_PASSWORD"),
		InstantlyAPIKey:       get("INSTANTLY_API_KEY"),
		ReoonAPIKey:           get("REOON_API_KEY"),
		ZeroBounceAPIKey:      get("ZEROBOUNCE_API_KEY"),
		HunterAPIKey:          get("HUNTER_API_KEY"),
		DataForSEOLogin:       get("DATAFORSEO_LOGIN"),
		DataForSEOPassword:    get("DATAFORSEO_PASSWORD"),
		DataForSEOSandbox:     get("DATAFORSEO_SANDBOX"),
		SerperAPIKey:          get("SERPER_API_KEY"),
		TinyFishAPIKey:        get("TINYFISH_API_KEY"),
		FirecrawlAPIKey:       fcKey,
		FirecrawlAPIURL:       fcURL,
		PreclearedAPIKey:      get("PRECLEARED_API_KEY"),
		TrulyInboxAPIKey:      get("TRULYINBOX_API_KEY"),
		TrulyInboxWorkspaceID: get("TRULYINBOX_WORKSPACE_ID"),
		TwilioAccountSID:      get("TWILIO_ACCOUNT_SID"),
		TwilioAuthToken:       get("TWILIO_AUTH_TOKEN"),
		TwilioFromNumber:      get("TWILIO_FROM_NUMBER"),
		RedditClientID:        get("REDDIT_CLIENT_ID"),
		RedditClientSecret:    get("REDDIT_CLIENT_SECRET"),
		YouTubeAPIKey:         get("YOUTUBE_API_KEY"),
		CloudflareAccountID:   get("CLOUDFLARE_ACCOUNT_ID"),
		CloudflareAPIToken:    get("CLOUDFLARE_API_TOKEN"),
		LinkedInEmail:         get("LINKEDIN_EMAIL"),
		LinkedInPassword:      get("LINKEDIN_PASSWORD"),
		ObscuraCDPURL:         get("OBSCURA_CDP_URL"),
		OpenAIAPIKey:          get("OPENAI_API_KEY"),
		AnthropicAPIKey:       get("ANTHROPIC_API_KEY"),
		OpenRouterAPIKey:      get("OPENROUTER_API_KEY"),
		LLMAPIKey:             get("LLM_API_KEY"),
		LLMBaseURL:            get("LLM_BASE_URL"),
		LLMModel:              get("LLM_MODEL"),
	}
}

func readFirecrawlCLICreds() (string, string) {
	cfgDir := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME"))
	if cfgDir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			cfgDir = filepath.Join(home, ".config")
		}
	}
	if cfgDir == "" {
		return "", ""
	}
	raw, err := os.ReadFile(filepath.Join(cfgDir, "firecrawl-cli", "credentials.json"))
	if err != nil {
		return "", ""
	}
	var parsed struct {
		APIKey string `json:"apiKey"`
		APIURL string `json:"apiUrl"`
	}
	if json.Unmarshal(raw, &parsed) != nil {
		return "", ""
	}
	return strings.TrimSpace(parsed.APIKey), strings.TrimSpace(parsed.APIURL)
}

var validEnvKeyRe = regexp.MustCompile(`^[A-Z0-9_]+$`)

// SaveEnvUpdates updates keys in <home>/.env while preserving unrelated lines and comments.
func SaveEnvUpdates(home string, updates map[string]string) error {
	path := filepath.Join(home, ".env")
	var lines []string
	if data, err := os.ReadFile(path); err == nil {
		lines = strings.Split(strings.TrimRight(string(data), "\r\n"), "\n")
	}
	seen := make(map[string]bool)
	for i, line := range lines {
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		idx := strings.IndexByte(trim, '=')
		if idx <= 0 {
			continue
		}
		k := strings.TrimSpace(strings.TrimPrefix(trim[:idx], "export "))
		if val, ok := updates[k]; ok {
			lines[i] = fmt.Sprintf("%s=%s", k, formatEnvValue(val))
			seen[k] = true
		}
	}
	var extra []string
	for k := range updates {
		if !seen[k] && validEnvKeyRe.MatchString(k) {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	for _, k := range extra {
		lines = append(lines, fmt.Sprintf("%s=%s", k, formatEnvValue(updates[k])))
	}
	content := strings.Join(lines, "\n") + "\n"
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func formatEnvValue(v string) string {
	v = strings.ReplaceAll(v, "\n", "")
	v = strings.ReplaceAll(v, "\r", "")
	if strings.ContainsAny(v, " #\t\"'") {
		return `"` + strings.ReplaceAll(v, `"`, `\"`) + `"`
	}
	return v
}

// ComplianceFooterLines returns the CAN-SPAM footer lines appended to cold emails.
func ComplianceFooterLines(cfg SellbirdConfig) []string {
	var out []string
	if line := strings.TrimSpace(cfg.Compliance.OptOutLine); line != "" {
		out = append(out, line)
	}
	if addr := strings.TrimSpace(cfg.Compliance.PostalAddress); addr != "" {
		out = append(out, addr)
	}
	return out
}

// AppendComplianceFooter appends opt-out and postal address lines when absent.
func AppendComplianceFooter(body string, cfg SellbirdConfig) string {
	lines := ComplianceFooterLines(cfg)
	if len(lines) == 0 {
		return body
	}
	trimmed := strings.TrimRight(body, "\r\n ")
	var toAdd []string
	for _, l := range lines {
		if !strings.Contains(trimmed, l) {
			toAdd = append(toAdd, l)
		}
	}
	if len(toAdd) == 0 {
		return trimmed
	}
	return trimmed + "\n\n--\n" + strings.Join(toAdd, "\n")
}
