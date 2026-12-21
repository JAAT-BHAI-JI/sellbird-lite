// Package gate enforces deterministic pre-send compliance, style, link/phone, and do-not-contact checks.
package gate

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
)

const (
	MaxSubjectLen = 90
	MaxBodyWords  = 220
	MaxLinks      = 1
)

var bannedPhrases = []string{
	"act now", "buy now", "click here", "click below", "limited time",
	"limited offer", "exclusive deal", "special offer", "risk-free",
	"no obligation", "no pressure", "100% free", "make money", "double your",
	"guaranteed results", "winner", "congratulations",
	"i hope this finds you well", "hope this email finds you well",
	"i hope this email finds you", "picture this", "what if i told you",
	"in today's fast-paced world", "game-changer", "game changer",
	"cutting-edge solution", "revolutionize your", "unlock your",
	"supercharge your", "as an ai", "i'm an ai", "i am an ai",
	"as a language model", "worth a quick", "just following up",
	"reaching out because", "i'd love to", "best-in-class",
	"synergy", "leverage your",
}

var (
	emailRe      = regexp.MustCompile(`^[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}$`)
	mergeTagRe   = regexp.MustCompile(`\{\{\s*\w+\s*\}\}|\{\s*\w+\s*\}`)
	urlRe        = regexp.MustCompile(`(?i)https?://\S+`)
	htmlRe       = regexp.MustCompile(`(?i)<\s*(html|body|div|table|img|a)\b`)
	domainRe     = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9-]{2,63}$`)
	phoneRe      = regexp.MustCompile(`\+?\d[\d\s\-().]{6,}\d`)
	bulletLineRe = regexp.MustCompile(`(?m)^\s*([-*•]|\d+\.)\s+`)
	markdownBold = regexp.MustCompile(`\*\*[^*]+\*\*`)
)

// Result summarizes whether an outgoing email passed all deterministic checks.
type Result struct {
	OK      bool     `json:"ok"`
	Reasons []string `json:"reasons"`
}

// CleanDoNotContactEntry normalizes URLs, mailto links, wildcards, and addresses into bare entries.
func CleanDoNotContactEntry(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.TrimPrefix(s, "mailto:")
	if idx := strings.Index(s, "://"); idx >= 0 {
		s = s[idx+3:]
	}
	if idx := strings.IndexAny(s, "/?#"); idx >= 0 {
		s = s[:idx]
	}
	s = strings.TrimPrefix(s, "*@")
	s = strings.TrimPrefix(s, "*.")
	s = strings.TrimPrefix(s, "@")
	if strings.Contains(s, "@") {
		parts := strings.Split(s, "@")
		local := parts[0]
		dom := cleanHost(parts[len(parts)-1])
		if dom == "" || local == "" {
			return ""
		}
		return local + "@" + dom
	}
	return cleanHost(s)
}

func cleanHost(v string) string {
	if host, _, err := net.SplitHostPort(v); err == nil {
		v = host
	}
	v = strings.Trim(strings.ToLower(strings.TrimSpace(v)), ".")
	v = strings.TrimPrefix(v, "www.")
	if !domainRe.MatchString(v) {
		return ""
	}
	return v
}

// DoNotContactMatch checks whether an email address matches any address or domain entry.
func DoNotContactMatch(toEmail string, entries []string) string {
	addr := strings.ToLower(strings.TrimSpace(toEmail))
	at := strings.LastIndex(addr, "@")
	if at <= 0 || len(entries) == 0 {
		return ""
	}
	local := addr[:at]
	host := cleanHost(addr[at+1:])
	baseLocal := strings.SplitN(local, "+", 2)[0]
	for _, raw := range entries {
		entry := CleanDoNotContactEntry(raw)
		if entry == "" {
			continue
		}
		if eAt := strings.LastIndex(entry, "@"); eAt > 0 {
			eLocal := entry[:eAt]
			eHost := entry[eAt+1:]
			if eHost == host && (eLocal == local || eLocal == baseLocal) {
				return entry
			}
		} else if host == entry || strings.HasSuffix(host, "."+entry) {
			return entry
		}
	}
	return ""
}

// DoNotContactDomainMatch checks whether a company domain matches any domain DNC entry.
func DoNotContactDomainMatch(domain string, entries []string) string {
	host := cleanHost(domain)
	if host == "" {
		return ""
	}
	for _, raw := range entries {
		entry := CleanDoNotContactEntry(raw)
		if entry == "" || strings.Contains(entry, "@") {
			continue
		}
		if host == entry || strings.HasSuffix(host, "."+entry) {
			return entry
		}
	}
	return ""
}

// PreSendCheck runs deterministic safety, compliance, and deliverability checks before sending.
func PreSendCheck(toEmail, subject, body, prospectEmail, emailStatus string, allowRisky bool, kind, postalAddr string, dnc []string) Result {
	var reasons []string
	subject = strings.TrimSpace(subject)
	body = strings.TrimSpace(body)
	toEmail = strings.ToLower(strings.TrimSpace(toEmail))

	if !emailRe.MatchString(toEmail) {
		reasons = append(reasons, fmt.Sprintf("invalid recipient address '%s'", toEmail))
	}
	if blocked := DoNotContactMatch(toEmail, dnc); blocked != "" {
		reasons = append(reasons, fmt.Sprintf("'%s' is on the do-not-contact list", blocked))
	}
	if prospectEmail != "" && strings.ToLower(strings.TrimSpace(prospectEmail)) != toEmail {
		reasons = append(reasons, "recipient does not match prospect record")
	}
	if kind == "sequence" {
		st := emailStatus
		if st == "" {
			st = "guess"
		}
		if st != "verified" && !(allowRisky && st == "risky") {
			reasons = append(reasons, fmt.Sprintf("email_status '%s' is not deliverable", st))
		}
	}
	if subject == "" {
		reasons = append(reasons, "empty subject")
	}
	if body == "" {
		reasons = append(reasons, "empty body")
	}
	if len(subject) > MaxSubjectLen {
		reasons = append(reasons, fmt.Sprintf("subject too long (%d > %d)", len(subject), MaxSubjectLen))
	}
	words := len(strings.Fields(body))
	if words > MaxBodyWords {
		reasons = append(reasons, fmt.Sprintf("body too long (%d words > %d)", words, MaxBodyWords))
	}
	if mergeTagRe.MatchString(subject + " " + body) {
		reasons = append(reasons, "unrendered merge tags remain")
	}
	lowered := strings.ToLower(subject + " " + body)
	for _, p := range bannedPhrases {
		if strings.Contains(lowered, p) {
			reasons = append(reasons, fmt.Sprintf("banned phrase: %s", p))
			break
		}
	}
	if links := urlRe.FindAllString(body, -1); len(links) > MaxLinks {
		reasons = append(reasons, fmt.Sprintf("too many links (%d > %d)", len(links), MaxLinks))
	}
	if kind == "sequence" && strings.TrimSpace(postalAddr) != "" && !strings.Contains(body, strings.TrimSpace(postalAddr)) {
		reasons = append(reasons, "postal address footer missing")
	}
	if htmlRe.MatchString(body) {
		reasons = append(reasons, "HTML markup in body (plain text only)")
	}
	return Result{OK: len(reasons) == 0, Reasons: reasons}
}

// AutopilotReview holds suspicious autopilot emails (unknown links or unapproved phone numbers) for human review.
func AutopilotReview(body string, allowedDomains, allowedPhones []string) string {
	allowed := make(map[string]bool)
	for _, d := range allowedDomains {
		if ch := cleanHost(d); ch != "" {
			allowed[ch] = true
		}
	}
	for _, rawURL := range urlRe.FindAllString(body, -1) {
		rawURL = strings.TrimRight(rawURL, ".,;:!?)\"'")
		u, err := url.Parse(rawURL)
		if err != nil {
			continue
		}
		host := cleanHost(u.Hostname())
		if host == "" {
			continue
		}
		ok := false
		for a := range allowed {
			if host == a || strings.HasSuffix(host, "."+a) {
				ok = true
				break
			}
		}
		if !ok {
			return fmt.Sprintf("link to unrecognized domain (%s) held for review", host)
		}
	}
	normAllowedPhones := make(map[string]bool)
	for _, p := range allowedPhones {
		d := digitsOnly(p)
		if d != "" {
			normAllowedPhones[d] = true
		}
	}
	for _, m := range phoneRe.FindAllString(body, -1) {
		d := digitsOnly(m)
		if len(d) >= 7 && !normAllowedPhones[d] {
			return "unrecognized phone number held for review"
		}
	}
	return ""
}

func digitsOnly(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Tidy normalizes common formatting/AI-tell quirks (em-dashes, spaced hyphens, smart quotes) in drafts.
func Tidy(s string) string {
	s = strings.ReplaceAll(s, "\u2014", ", ")
	s = strings.ReplaceAll(s, "\u2013", ", ")
	s = strings.ReplaceAll(s, " - ", ", ")
	s = strings.ReplaceAll(s, "\u2018", "'")
	s = strings.ReplaceAll(s, "\u2019", "'")
	s = strings.ReplaceAll(s, "\u201c", "\"")
	s = strings.ReplaceAll(s, "\u201d", "\"")
	return strings.TrimSpace(s)
}

// StyleProblems returns violations of Sellbird's email_frameworks.md and cold-email rules.
func StyleProblems(subject, body string, maxWords int) []string {
	var probs []string
	if strings.Contains(body, "!") {
		probs = append(probs, "contains exclamation mark")
	}
	if strings.Contains(body, "\u2014") || strings.Contains(body, " - ") {
		probs = append(probs, "contains dash between words")
	}
	if bulletLineRe.MatchString(body) || markdownBold.MatchString(body) {
		probs = append(probs, "contains markdown formatting or bullet list (plain text only)")
	}
	if strings.Count(body, "?") > 1 {
		probs = append(probs, "contains more than one question")
	}
	if maxWords > 0 && len(strings.Fields(body)) > maxWords {
		probs = append(probs, fmt.Sprintf("too long (%d > %d words)", len(strings.Fields(body)), maxWords))
	}
	if len(strings.TrimSpace(subject)) > MaxSubjectLen {
		probs = append(probs, "subject too long")
	}
	lowSubj := strings.ToLower(strings.TrimSpace(subject))
	if strings.HasPrefix(lowSubj, "re:") || strings.HasPrefix(lowSubj, "fwd:") {
		probs = append(probs, "deceptive Re:/Fwd: subject prefix")
	}
	return probs
}
