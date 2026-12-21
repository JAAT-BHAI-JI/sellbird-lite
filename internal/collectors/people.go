package collectors

import (
	"context"
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	xhtml "golang.org/x/net/html"
	"sellbird/internal/config"
)

// ExtractedPerson is a decision-maker or published contact found on a company site.
type ExtractedPerson struct {
	FirstName   string
	LastName    string
	Title       string
	Email       string
	IsOwner     bool
	Source      string
	EvidenceURL string
}

var (
	emailExtractRe = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	ownerTitleRe   = regexp.MustCompile(`(?i)\b(co-?owner|owner|co-?founder|founder|ceo|chief executive|president|managing partner|principal|proprietor|pdg|directeur general)\b`)
	prosePersonRe  = regexp.MustCompile(`(?i)\b(?:founded by|owned by|led by|ceo|president|owner|founder)\s+([A-Z][a-z]{1,20}\s+[A-Z][a-z]{1,24})`)
	scriptTagRe    = regexp.MustCompile(`(?is)<script[^>]*type=["']application/ld\+json["'][^>]*>(.*?)</script>`)
)

var nonPersonWords = map[string]bool{
	"team": true, "about": true, "contact": true, "home": true, "page": true,
	"services": true, "service": true, "company": true, "request": true, "free": true,
	"quote": true, "privacy": true, "policy": true, "terms": true, "blog": true,
	"careers": true, "support": true, "sales": true, "info": true, "hello": true,
	"experts": true, "solutions": true, "welcome": true, "read": true, "more": true,
}

var teamPaths = []string{"/team", "/about", "/about-us", "/our-team", "/leadership", "/contact"}

// FindPeopleOnSite visits homepage + key team/about/contact pages (at most 6 requests)
// to extract decision-makers and published email addresses.
func FindPeopleOnSite(ctx context.Context, baseURL string) ([]ExtractedPerson, []string) {
	return FindPeopleOnSiteWithEnv(ctx, baseURL, config.EnvConfig{})
}

// FindPeopleOnSiteWithEnv visits homepage + key team/about/contact pages, falling back to Firecrawl on SPA shells.
func FindPeopleOnSiteWithEnv(ctx context.Context, baseURL string, env config.EnvConfig) ([]ExtractedPerson, []string) {
	if baseURL == "" {
		return nil, nil
	}
	client := &http.Client{Timeout: 10 * time.Second}
	var people []ExtractedPerson
	emailSet := make(map[string]bool)
	seenPerson := make(map[string]bool)

	addPerson := func(p ExtractedPerson) {
		key := strings.ToLower(p.FirstName + "|" + p.LastName)
		if p.FirstName == "" || p.LastName == "" || seenPerson[key] {
			return
		}
		if nonPersonWords[strings.ToLower(p.FirstName)] || nonPersonWords[strings.ToLower(p.LastName)] {
			return
		}
		seenPerson[key] = true
		people = append(people, p)
	}

	pages := []string{baseURL}
	if u, err := url.Parse(baseURL); err == nil {
		root := u.Scheme + "://" + u.Host
		for _, p := range teamPaths {
			pages = append(pages, root+p)
		}
	}
	if len(pages) > 6 {
		pages = pages[:6]
	}

	for _, pageURL := range pages {
		body, finalURL := fetchText(ctx, client, pageURL, 384*1024)
		if (body == "" || LooksLikeSPAShell(body)) && env.FirecrawlAPIKey != "" {
			if rendered, err := ScrapeViaFirecrawl(ctx, client, env.FirecrawlAPIKey, env.FirecrawlAPIURL, pageURL); err == nil && len(rendered) > len(body) {
				body = rendered
			}
		}
		if body == "" {
			continue
		}
		if finalURL == "" {
			finalURL = pageURL
		}
		// 1. Emails (including mailto:)
		for _, em := range emailExtractRe.FindAllString(html.UnescapeString(body), -1) {
			low := strings.ToLower(em)
			if !strings.HasSuffix(low, ".png") && !strings.HasSuffix(low, ".jpg") && !strings.HasSuffix(low, ".webp") {
				emailSet[low] = true
			}
		}
		// 2. JSON-LD Schema.org
		for _, sm := range scriptTagRe.FindAllStringSubmatch(body, -1) {
			for _, p := range parseSchemaPeople(sm[1], finalURL) {
				addPerson(p)
			}
		}
		// 3. HTML cards / headings
		for _, p := range parseHTMLPeople(body, finalURL) {
			addPerson(p)
		}
		// 4. Prose mentions
		plain := stripHTMLTags(body)
		for _, pm := range prosePersonRe.FindAllStringSubmatch(plain, 10) {
			parts := strings.Fields(pm[1])
			if len(parts) == 2 {
				addPerson(ExtractedPerson{
					FirstName: parts[0], LastName: parts[1], Title: "Owner / Executive",
					IsOwner: true, Source: "prose", EvidenceURL: finalURL,
				})
			}
		}
	}

	var emails []string
	for em := range emailSet {
		emails = append(emails, em)
	}
	return people, emails
}

func parseSchemaPeople(raw, pageURL string) []ExtractedPerson {
	var out []ExtractedPerson
	var data any
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &data); err != nil {
		return out
	}
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case []any:
			for _, el := range x {
				walk(el)
			}
		case map[string]any:
			tp, _ := x["@type"].(string)
			if strings.EqualFold(tp, "Person") {
				name, _ := x["name"].(string)
				title, _ := x["jobTitle"].(string)
				email, _ := x["email"].(string)
				if fn, ln, ok := splitName(name); ok {
					if title == "" {
						title = "Executive"
					}
					out = append(out, ExtractedPerson{
						FirstName: fn, LastName: ln, Title: title, Email: strings.ToLower(email),
						IsOwner: ownerTitleRe.MatchString(title), Source: "schema", EvidenceURL: pageURL,
					})
				}
			}
			for _, key := range []string{"founder", "founders", "employee", "member", "@graph"} {
				if sub, ok := x[key]; ok {
					walk(sub)
				}
			}
		}
	}
	walk(data)
	return out
}

func parseHTMLPeople(rawHTML, pageURL string) []ExtractedPerson {
	doc, err := xhtml.Parse(strings.NewReader(rawHTML))
	if err != nil {
		return nil
	}
	var out []ExtractedPerson
	var walk func(*xhtml.Node)
	walk = func(n *xhtml.Node) {
		if n.Type == xhtml.ElementNode && (n.Data == "h2" || n.Data == "h3" || n.Data == "h4" || n.Data == "strong") {
			txt := strings.TrimSpace(nodeText(n))
			if fn, ln, ok := splitName(txt); ok {
				// Inspect next sibling text for title
				title := ""
				for sib := n.NextSibling; sib != nil; sib = sib.NextSibling {
					st := strings.TrimSpace(nodeText(sib))
					if st != "" {
						if len(st) <= 80 && ownerTitleRe.MatchString(st) {
							title = st
						}
						break
					}
				}
				if title != "" {
					out = append(out, ExtractedPerson{
						FirstName: fn, LastName: ln, Title: title,
						IsOwner: ownerTitleRe.MatchString(title), Source: "card", EvidenceURL: pageURL,
					})
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return out
}

func nodeText(n *xhtml.Node) string {
	if n == nil {
		return ""
	}
	if n.Type == xhtml.TextNode {
		return n.Data
	}
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		b.WriteString(nodeText(c))
		b.WriteByte(' ')
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func splitName(raw string) (string, string, bool) {
	raw = strings.TrimSpace(raw)
	parts := strings.Fields(raw)
	if len(parts) < 2 || len(parts) > 3 {
		return "", "", false
	}
	fn := strings.Trim(parts[0], ".,")
	ln := strings.Trim(parts[len(parts)-1], ".,")
	if len(fn) < 2 || len(ln) < 2 || len(fn) > 20 || len(ln) > 24 {
		return "", "", false
	}
	if fn[0] < 'A' || fn[0] > 'Z' || ln[0] < 'A' || ln[0] > 'Z' {
		return "", "", false
	}
	if nonPersonWords[strings.ToLower(fn)] || nonPersonWords[strings.ToLower(ln)] {
		return "", "", false
	}
	return fn, ln, true
}

func stripHTMLTags(raw string) string {
	doc, err := xhtml.Parse(strings.NewReader(raw))
	if err != nil {
		return raw
	}
	return nodeText(doc)
}
