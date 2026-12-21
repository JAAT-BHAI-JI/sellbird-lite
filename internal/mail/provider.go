// Package mail implements native and legacy email providers (SMTP/IMAP, Gmail, Microsoft 365, Instantly),
// warmup status (TrulyInbox), and compliance verification (Precleared).
package mail

import (
	"context"
	"encoding/base64"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"sellbird/internal/config"
)

// SendResult captures the outcome of sending one email.
type SendResult struct {
	OK        bool   `json:"ok"`
	MessageID string `json:"message_id"`
	ThreadRef string `json:"thread_ref"`
	Error     string `json:"error"`
	Uncertain bool   `json:"uncertain"`
}

// InboundMessage represents one unread reply or bounce message fetched from an inbox.
type InboundMessage struct {
	ID         string
	FromEmail  string
	FromName   string
	ToEmail    string
	Subject    string
	Body       string
	MessageID  string
	InReplyTo  string
	ThreadRef  string
	IsBounce   bool
	IsAuto     bool
	MailboxID  string
}

// Provider sends outbound emails and reads inbound replies.
type Provider interface {
	Name() string
	IsConfigured() bool
	SendEmail(ctx context.Context, toEmail, subject, body, threadRef, inReplyTo string) SendResult
	FetchReplies(ctx context.Context) ([]InboundMessage, error)
}

// NormalizeProvider maps provider aliases (e.g. "zoho mail") to their canonical transport key.
func NormalizeProvider(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "smtp", "zoho", "zoho mail", "zohomail":
		return "smtp"
	case "gmail":
		return "gmail"
	case "microsoft", "microsoft 365", "m365", "outlook":
		return "microsoft"
	default:
		return strings.ToLower(strings.TrimSpace(name))
	}
}

// GetProvider constructs the configured mail provider.
func GetProvider(home string, cfg config.SellbirdConfig, env config.EnvConfig) Provider {
	switch NormalizeProvider(cfg.Channels.Email.Provider) {
	case "smtp":
		return NewSMTPProvider(home, cfg, env)
	case "gmail":
		return NewGmailProvider(home, cfg, env)
	case "microsoft":
		return NewMicrosoftProvider(home, cfg, env)
	default:
		return nil
	}
}

var (
	replySplitRe = regexp.MustCompile(`(?im)^(?:On .+ wrote:|From:\s|-----Original Message-----|_____+)`)
	bounceFromRe = regexp.MustCompile(`(?i)(mailer-daemon|postmaster|mail delivery|bounce)`)
	bounceSubjRe = regexp.MustCompile(`(?i)(undeliverable|delivery status notification|returned mail|failure notice|mail delivery failed|address not found)`)
)

// StripQuotedReply removes quoted original messages below a prospect'\''s reply.
func StripQuotedReply(body string) string {
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	var kept []string
	for _, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), ">") {
			continue
		}
		if replySplitRe.MatchString(strings.TrimSpace(line)) {
			break
		}
		kept = append(kept, line)
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

// LooksLikeBounce reports whether an inbound message is a DSN bounce notification.
func LooksLikeBounce(from, subject, body string) bool {
	if bounceFromRe.MatchString(from) && bounceSubjRe.MatchString(subject) {
		return true
	}
	low := strings.ToLower(subject + "\n" + body)
	return strings.Contains(low, "550 5.1.1") || strings.Contains(low, "address rejected") || strings.Contains(low, "user unknown")
}

// BuildHTMLWithSignature builds a simple HTML body with embedded base64 logo when configured.
func BuildHTMLWithSignature(home, body string, sig config.SignatureConfig, companyName string) (string, bool) {
	if strings.TrimSpace(sig.Logo) == "" {
		return "", false
	}
	p := sig.Logo
	if !filepath.IsAbs(p) {
		p = filepath.Join(home, p)
	}
	raw, err := os.ReadFile(p)
	if err != nil || len(raw) > 150*1024 {
		return "", false
	}
	mime := "image/png"
	low := strings.ToLower(p)
	if strings.HasSuffix(low, ".jpg") || strings.HasSuffix(low, ".jpeg") {
		mime = "image/jpeg"
	} else if strings.HasSuffix(low, ".gif") {
		mime = "image/gif"
	}
	b64 := base64.StdEncoding.EncodeToString(raw)
	alt := sig.Alt
	if alt == "" {
		alt = companyName
	}
	w := sig.Width
	if w <= 0 {
		w = 120
	}
	escaped := strings.ReplaceAll(html.EscapeString(body), "\n", "<br>\n")
	img := fmt.Sprintf(`<img src="data:%s;base64,%s" width="%d" alt="%s" style="display:block;border:0;margin-top:12px;">`,
		mime, b64, w, html.EscapeString(alt))
	if sig.Link != "" {
		img = fmt.Sprintf(`<a href="%s">%s</a>`, html.EscapeString(sig.Link), img)
	}
	dir := ""
	if sig.Direction == "rtl" {
		dir = ` dir="rtl"`
	}
	return fmt.Sprintf(`<html><body%s style="font-family:sans-serif;font-size:14px;line-height:1.5;">%s<br>%s</body></html>`, dir, escaped, img), true
}
