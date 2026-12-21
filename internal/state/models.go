package state

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"
)

// NewID generates a random 16-char hex identifier.
func NewID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

type Company struct {
	ID                 string           `json:"id"`
	Name               string           `json:"name"`
	Domain             string           `json:"domain"`
	Website            string           `json:"website"`
	Description        string           `json:"description"`
	Industry           string           `json:"industry"`
	CompanySize        string           `json:"company_size"`
	Location           string           `json:"location"`
	Phone              string           `json:"phone"`
	Source             string           `json:"source"`
	SourceURL          string           `json:"source_url"`
	ExternalID         string           `json:"external_id"`
	Notes              string           `json:"notes"`
	TechStack          []string         `json:"tech_stack"`
	Signals            []map[string]any `json:"signals"`
	ProfileCheckedAt   string           `json:"profile_checked_at,omitempty"`
	ProspectsCheckedAt string           `json:"prospects_checked_at,omitempty"`
	CreatedAt          string           `json:"created_at"`
	UpdatedAt          string           `json:"updated_at"`
}

type Prospect struct {
	ID                   string `json:"id"`
	CompanyID            string `json:"company_id"`
	FirstName            string `json:"first_name"`
	LastName             string `json:"last_name"`
	Email                string `json:"email"`
	EmailVerified        bool   `json:"email_verified"`
	EmailStatus          string `json:"email_status"`
	Phone                string `json:"phone"`
	PhoneVerified        bool   `json:"phone_verified"`
	LinkedInURL          string `json:"linkedin_url"`
	Title                string `json:"title"`
	Seniority            string `json:"seniority"`
	Department           string `json:"department"`
	Source               string `json:"source"`
	SourceURL            string `json:"source_url"`
	Status               string `json:"status"`
	Stage                string `json:"stage"`
	StageChangedAt       string `json:"stage_changed_at,omitempty"`
	LeadSource           string `json:"lead_source"`
	Score                int    `json:"score"`
	PersonalizationNotes string `json:"personalization_notes"`
	Timezone             string `json:"timezone"`
	Company              string `json:"company"`
	Industry             string `json:"industry"`
	CompanySize          string `json:"company_size"`
	DealValue            int    `json:"deal_value"`
	NextStep             string `json:"next_step"`
	DealNotes            string `json:"deal_notes"`
	CreatedAt            string `json:"created_at"`
	UpdatedAt            string `json:"updated_at"`
}

func (p Prospect) FullName() string {
	n := strings.TrimSpace(p.FirstName + " " + p.LastName)
	if n == "" && p.Source == "company_inbox" {
		if p.Company != "" {
			return p.Company + " team"
		}
		return "the team"
	}
	return n
}

func (p Prospect) IsWritableEmail() bool {
	return p.EmailStatus == "verified" || p.EmailStatus == "risky"
}

type EmailStep struct {
	Step      int    `json:"step"`
	Subject   string `json:"subject"`
	Body      string `json:"body"`
	DelayDays int    `json:"delay_days"`
}

type Campaign struct {
	ID                  string      `json:"id"`
	Name                string      `json:"name"`
	Channel             string      `json:"channel"`
	InstantlyCampaignID string      `json:"instantly_campaign_id"`
	Sequence            []EmailStep `json:"sequence"`
	ProspectIDs         []string    `json:"prospect_ids"`
	Status              string      `json:"status"`
	CreatedAt           string      `json:"created_at"`
}

type OutboxItem struct {
	ID             string `json:"id"`
	CampaignID     string `json:"campaign_id"`
	ProspectID     string `json:"prospect_id"`
	ConversationID string `json:"conversation_id"`
	MailboxID      string `json:"mailbox_id"`
	Step           int    `json:"step"`
	Kind           string `json:"kind"`
	ToEmail        string `json:"to_email"`
	Subject        string `json:"subject"`
	Body           string `json:"body"`
	Status         string `json:"status"`
	ApprovedBy     string `json:"approved_by"`
	SendAt         string `json:"send_at"`
	SentAt         string `json:"sent_at"`
	Provider       string `json:"provider"`
	MessageID      string `json:"message_id"`
	ThreadRef      string `json:"thread_ref"`
	InReplyTo      string `json:"in_reply_to"`
	Error          string `json:"error"`
	CreatedAt      string `json:"created_at"`
	UpdatedAt      string `json:"updated_at"`
	FirstName      string `json:"first_name,omitempty"`
	LastName       string `json:"last_name,omitempty"`
	Company        string `json:"company,omitempty"`
	Title          string `json:"title,omitempty"`
}

type Message struct {
	Sender    string `json:"sender"`
	Content   string `json:"content"`
	Timestamp string `json:"timestamp"`
}

type Conversation struct {
	ID         string    `json:"id"`
	ProspectID string    `json:"prospect_id"`
	CampaignID string    `json:"campaign_id"`
	Channel    string    `json:"channel"`
	MailboxID  string    `json:"mailbox_id"`
	Thread     []Message `json:"thread"`
	Intent     string    `json:"intent"`
	Stage      string    `json:"stage"`
	Status     string    `json:"status"`
	CreatedAt  string    `json:"created_at"`
	UpdatedAt  string    `json:"updated_at"`
	FirstName  string    `json:"first_name,omitempty"`
	LastName   string    `json:"last_name,omitempty"`
	Email      string    `json:"email,omitempty"`
	Company    string    `json:"company,omitempty"`
}

type SignalCode struct {
	Code            string  `json:"code"`
	Label           string  `json:"label"`
	Description     string  `json:"description"`
	Category        string  `json:"category"`
	ValueType       string  `json:"value_type"`
	Collector       string  `json:"collector"`
	CostNote        string  `json:"cost_note"`
	Status          string  `json:"status"`
	ConfidenceFloor float64 `json:"confidence_floor"`
}

type Observation struct {
	ID          string   `json:"id"`
	CompanyID   string   `json:"company_id"`
	ProspectID  string   `json:"prospect_id"`
	SignalCode  string   `json:"signal_code"`
	Collector   string   `json:"collector"`
	ValueNum    *float64 `json:"value_num"`
	ValueText   string   `json:"value_text"`
	Confidence  float64  `json:"confidence"`
	EvidenceURL string   `json:"evidence_url"`
	ObservedAt  string   `json:"observed_at"`
	RunID       string   `json:"run_id"`
}

type EmailPattern struct {
	Domain     string  `json:"domain"`
	Pattern    string  `json:"pattern"`
	Source     string  `json:"source"`
	Confidence float64 `json:"confidence"`
	MXType     string  `json:"mx_type"`
	IsCatchAll int     `json:"is_catch_all"`
	UpdatedAt  string  `json:"updated_at"`
}

type Mailbox struct {
	ID              string `json:"id"`
	Address         string `json:"address"`
	DisplayName     string `json:"display_name"`
	Provider        string `json:"provider"`
	Connection      string `json:"connection"`
	State           string `json:"state"`
	PausedReason    string `json:"paused_reason"`
	CapOverride     *int   `json:"cap_override"`
	CredentialRef   string `json:"credential_ref"`
	SettingsJSON    string `json:"settings_json"`
	WarmupStartedAt string `json:"warmup_started_at"`
	CreatedAt       string `json:"created_at"`
}

type Suppression struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Value     string `json:"value"`
	Reason    string `json:"reason"`
	Source    string `json:"source"`
	CreatedAt string `json:"created_at"`
}

type RunRecord struct {
	ID         string  `json:"id"`
	Stage      string  `json:"stage"`
	Status     string  `json:"status"`
	Provider   string  `json:"provider"`
	Records    int     `json:"records"`
	CostUSD    float64 `json:"cost_usd"`
	ParamsJSON string  `json:"params_json"`
	Error      string  `json:"error"`
	StartedAt  string  `json:"started_at"`
	EndedAt    string  `json:"ended_at"`
}

type Lead struct {
	ID             string `json:"id"`
	ProspectID     string `json:"prospect_id"`
	Source         string `json:"source"`
	Via            string `json:"via"`
	FormName       string `json:"form_name"`
	Email          string `json:"email"`
	Phone          string `json:"phone"`
	Name           string `json:"name"`
	Message        string `json:"message"`
	FieldsJSON     string `json:"fields_json"`
	Status         string `json:"status"`
	Note           string `json:"note"`
	OutboxID       string `json:"outbox_id"`
	ConversationID string `json:"conversation_id"`
	MailboxID      string `json:"mailbox_id"`
	DraftTries     int    `json:"draft_tries"`
	DedupKey       string `json:"dedup_key"`
	CreatedAt      string `json:"created_at"`
}

type MentionWatch struct {
	ID        string `json:"id"`
	Term      string `json:"term"`
	Kind      string `json:"kind"`
	Active    bool   `json:"active"`
	AddedBy   string `json:"added_by"`
	CreatedAt string `json:"created_at"`
}

type Mention struct {
	ID         string `json:"id"`
	WatchID    string `json:"watch_id"`
	Term       string `json:"term"`
	WatchKind  string `json:"watch_kind"`
	Source     string `json:"source"`
	URL        string `json:"url"`
	Title      string `json:"title"`
	Body       string `json:"body"`
	Author     string `json:"author"`
	PostedAt   string `json:"posted_at"`
	Hint       string `json:"hint"`
	Kind       string `json:"kind"`
	Status     string `json:"status"`
	Reply      string `json:"reply"`
	ReplyBy    string `json:"reply_by"`
	Note       string `json:"note"`
	ProspectID string `json:"prospect_id"`
	FoundAt    string `json:"found_at"`
}

type SocialPost struct {
	ID         string `json:"id"`
	Playbook   string `json:"playbook"`
	Platform   string `json:"platform"`
	Body       string `json:"body"`
	MediaNote  string `json:"media_note"`
	Status     string `json:"status"`
	DraftedBy  string `json:"drafted_by"`
	PostedURL  string `json:"posted_url"`
	CreatedAt  string `json:"created_at"`
	ApprovedAt string `json:"approved_at"`
	PostedAt   string `json:"posted_at"`
}

type UsageEvent struct {
	ID           string  `json:"id"`
	CreatedAt    string  `json:"created_at"`
	Agent        string  `json:"agent"`
	Task         string  `json:"task"`
	SessionID    string  `json:"session_id"`
	Provider     string  `json:"provider"`
	Model        string  `json:"model"`
	InputTokens  int     `json:"input_tokens"`
	OutputTokens int     `json:"output_tokens"`
	CostUSD      float64 `json:"cost_usd"`
	DurationMS   int     `json:"duration_ms"`
	NumTurns     int     `json:"num_turns"`
	IsError      bool    `json:"is_error"`
	Source       string  `json:"source"`
}

func nowUTC() string {
	return time.Now().UTC().Format("2006-01-02 15:04:05")
}

func parseJSON[T any](raw string, fallback T) T {
	if strings.TrimSpace(raw) == "" {
		return fallback
	}
	var out T
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return fallback
	}
	return out
}

func toJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}
