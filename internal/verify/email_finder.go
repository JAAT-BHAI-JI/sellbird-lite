// Package verify implements MX classification, email pattern inference/caching,
// and single-candidate email verification (Reoon, ZeroBounce, Hunter, and optional SMTP probe).
package verify

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/smtp"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"sellbird/internal/config"
	"sellbird/internal/state"
)

// Result represents the honest deliverability verdict for one email address.
type Result struct {
	Email   string `json:"email"`
	Status  string `json:"status"` // verified | risky | guess | invalid
	Pattern string `json:"pattern"`
	MXType  string `json:"mx_type"`
}

var nonAlpha = regexp.MustCompile(`[^a-z]`)

var roleLocals = map[string]bool{
	"info": true, "office": true, "contact": true, "hello": true, "hi": true,
	"team": true, "admin": true, "support": true, "sales": true, "service": true,
	"billing": true, "careers": true, "jobs": true, "marketing": true, "press": true,
	"noreply": true, "no-reply": true, "donotreply": true,
}

var patternNames = []string{
	"{f}.{l}", "{f}{l}", "{fi}{l}", "{f}", "{fi}.{l}", "{f}_{l}", "{l}", "{l}.{f}", "{f}-{l}", "{l}{fi}",
}

// IsRoleAddress reports whether the local part is a generic role inbox (info@, sales@, etc.).
func IsRoleAddress(email string) bool {
	at := strings.IndexByte(email, '@')
	if at <= 0 {
		return false
	}
	return roleLocals[strings.ToLower(email[:at])]
}

// ClassifyMX maps an MX hostname into google, microsoft, gateway, other, or none.
func ClassifyMX(mxHost string) string {
	if mxHost == "" {
		return "none"
	}
	h := strings.ToLower(mxHost)
	switch {
	case strings.Contains(h, "google") || strings.Contains(h, "aspmx.l"):
		return "google"
	case strings.Contains(h, "outlook") || strings.Contains(h, "microsoft"):
		return "microsoft"
	case strings.Contains(h, "pphosted") || strings.Contains(h, "mimecast") || strings.Contains(h, "barracuda") || strings.Contains(h, "proofpoint"):
		return "gateway"
	default:
		return "other"
	}
}

// LookupMX returns the lowest-preference MX host for domain.
func LookupMX(domain string) string {
	recs, err := net.LookupMX(strings.TrimSpace(strings.ToLower(domain)))
	if err != nil || len(recs) == 0 {
		return ""
	}
	sort.Slice(recs, func(i, j int) bool { return recs[i].Pref < recs[j].Pref })
	return strings.TrimSuffix(recs[0].Host, ".")
}

// BuildEmail renders a named pattern into an address.
func BuildEmail(pattern, first, last, domain string) string {
	f := nonAlpha.ReplaceAllString(strings.ToLower(first), "")
	l := nonAlpha.ReplaceAllString(strings.ToLower(last), "")
	d := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(domain)), "www.")
	if f == "" || l == "" || d == "" {
		return ""
	}
	local := pattern
	local = strings.ReplaceAll(local, "{fi}", f[:1])
	local = strings.ReplaceAll(local, "{li}", l[:1])
	local = strings.ReplaceAll(local, "{f}", f)
	local = strings.ReplaceAll(local, "{l}", l)
	if local == "" || strings.Contains(local, "{") {
		return ""
	}
	return local + "@" + d
}

// InferPattern deduces which named pattern produced a known address.
func InferPattern(email, first, last string) string {
	at := strings.IndexByte(email, '@')
	if at <= 0 {
		return ""
	}
	local := strings.ToLower(email[:at])
	dom := strings.ToLower(email[at+1:])
	for _, p := range patternNames {
		if BuildEmail(p, first, last, dom) == local+"@"+dom {
			return p
		}
	}
	return ""
}

// FindAndVerifyEmail derives the domain's pattern once and verifies one candidate address.
func FindAndVerifyEmail(ctx context.Context, store *state.Store, env config.EnvConfig, first, last, domain string, siteEmails []string) Result {
	domain = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(domain)), "www.")
	if domain == "" {
		return Result{Status: "invalid"}
	}
	mxHost := LookupMX(domain)
	mxType := ClassifyMX(mxHost)
	if mxHost == "" {
		return Result{Status: "invalid", MXType: "none"}
	}

	// 1. Check direct match from siteEmails
	for _, em := range siteEmails {
		if !IsRoleAddress(em) {
			if pat := InferPattern(em, first, last); pat != "" {
				_ = store.SaveEmailPattern(state.EmailPattern{
					Domain: domain, Pattern: pat, Source: "site_direct", Confidence: 0.95, MXType: mxType, IsCatchAll: -1,
				})
				status := VerifyAddress(ctx, env, em, mxHost, mxType)
				return Result{Email: em, Status: status, Pattern: pat, MXType: mxType}
			}
		}
	}

	// 2. Check cached pattern or Hunter domain lookup
	pattern := "{f}.{l}"
	if ep, err := store.GetEmailPattern(domain); err == nil && ep != nil && ep.Pattern != "" {
		pattern = ep.Pattern
	} else if env.HunterAPIKey != "" {
		if hPat := hunterDomainPattern(ctx, env.HunterAPIKey, domain); hPat != "" {
			pattern = hPat
			_ = store.SaveEmailPattern(state.EmailPattern{
				Domain: domain, Pattern: pattern, Source: "hunter", Confidence: 0.85, MXType: mxType, IsCatchAll: -1,
			})
		}
	}

	candidate := BuildEmail(pattern, first, last, domain)
	if candidate == "" {
		return Result{Status: "invalid", MXType: mxType}
	}
	status := VerifyAddress(ctx, env, candidate, mxHost, mxType)
	return Result{Email: candidate, Status: status, Pattern: pattern, MXType: mxType}
}

// VerifyAddress verifies one address via Reoon, ZeroBounce, Hunter, or safe SMTP probe (for non-big-tech MX).
func VerifyAddress(ctx context.Context, env config.EnvConfig, email, mxHost, mxType string) string {
	client := &http.Client{Timeout: 15 * time.Second}
	if env.ReoonAPIKey != "" {
		if st, ok := verifyReoon(ctx, client, env.ReoonAPIKey, email); ok {
			return st
		}
	}
	if env.ZeroBounceAPIKey != "" {
		if st, ok := verifyZeroBounce(ctx, client, env.ZeroBounceAPIKey, email); ok {
			return st
		}
	}
	if env.HunterAPIKey != "" {
		if st, ok := verifyHunter(ctx, client, env.HunterAPIKey, email); ok {
			return st
		}
	}
	if mxType == "other" && mxHost != "" {
		if st, ok := probeSMTP(mxHost, email); ok {
			return st
		}
	}
	return "guess"
}

func hunterDomainPattern(ctx context.Context, key, domain string) string {
	client := &http.Client{Timeout: 12 * time.Second}
	u := "https://api.hunter.io/v2/domain-search?domain=" + url.QueryEscape(domain) + "&limit=1&api_key=" + url.QueryEscape(key)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var parsed struct {
		Data struct {
			Pattern string `json:"pattern"`
		} `json:"data"`
	}
	if json.NewDecoder(resp.Body).Decode(&parsed) == nil && parsed.Data.Pattern != "" {
		return strings.ReplaceAll(strings.ReplaceAll(parsed.Data.Pattern, "{first}", "{f}"), "{last}", "{l}")
	}
	return ""
}

func verifyReoon(ctx context.Context, client *http.Client, key, email string) (string, bool) {
	u := fmt.Sprintf("https://emailverifier.reoon.com/api/v1/verify?email=%s&key=%s&mode=power", url.QueryEscape(email), url.QueryEscape(key))
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	resp, err := client.Do(req)
	if err != nil || resp.StatusCode >= 400 {
		return "", false
	}
	defer resp.Body.Close()
	var parsed struct {
		Status string `json:"status"`
	}
	if json.NewDecoder(resp.Body).Decode(&parsed) != nil {
		return "", false
	}
	switch strings.ToLower(parsed.Status) {
	case "safe", "valid":
		return "verified", true
	case "catch_all", "role_account", "unknown":
		return "risky", true
	case "invalid", "disabled", "disposable", "spamtrap":
		return "invalid", true
	}
	return "", false
}

func verifyZeroBounce(ctx context.Context, client *http.Client, key, email string) (string, bool) {
	u := fmt.Sprintf("https://api.zerobounce.net/v2/validate?api_key=%s&email=%s", url.QueryEscape(key), url.QueryEscape(email))
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	resp, err := client.Do(req)
	if err != nil || resp.StatusCode >= 400 {
		return "", false
	}
	defer resp.Body.Close()
	var parsed struct {
		Status string `json:"status"`
	}
	if json.NewDecoder(resp.Body).Decode(&parsed) != nil {
		return "", false
	}
	switch strings.ToLower(parsed.Status) {
	case "valid":
		return "verified", true
	case "catch-all", "unknown":
		return "risky", true
	case "invalid", "spamtrap", "abuse", "do_not_mail":
		return "invalid", true
	}
	return "", false
}

func verifyHunter(ctx context.Context, client *http.Client, key, email string) (string, bool) {
	u := fmt.Sprintf("https://api.hunter.io/v2/email-verifier?email=%s&api_key=%s", url.QueryEscape(email), url.QueryEscape(key))
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	resp, err := client.Do(req)
	if err != nil || resp.StatusCode >= 400 {
		return "", false
	}
	defer resp.Body.Close()
	var parsed struct {
		Data struct {
			Status string `json:"status"`
		} `json:"data"`
	}
	if json.NewDecoder(resp.Body).Decode(&parsed) != nil {
		return "", false
	}
	switch strings.ToLower(parsed.Data.Status) {
	case "valid":
		return "verified", true
	case "accept_all", "webmail", "unknown":
		return "risky", true
	case "invalid", "disposable":
		return "invalid", true
	}
	return "", false
}

func probeSMTP(mxHost, email string) (string, bool) {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(mxHost, "25"), 6*time.Second)
	if err != nil {
		return "", false
	}
	c, err := smtp.NewClient(conn, mxHost)
	if err != nil {
		_ = conn.Close()
		return "", false
	}
	defer c.Close()
	if err := c.Hello("localhost"); err != nil {
		return "", false
	}
	if err := c.Mail("verify@localhost"); err != nil {
		return "", false
	}
	if err := c.Rcpt(email); err != nil {
		if strings.Contains(err.Error(), "550") || strings.Contains(err.Error(), "553") {
			return "invalid", true
		}
		return "", false
	}
	return "verified", true
}
