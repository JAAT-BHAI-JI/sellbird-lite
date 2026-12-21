// Package extras implements product training, brand mentions, social drafts, texting, webhooks, and CSV import/export.
package extras

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/net/html"
	"sellbird/internal/brain"
	"sellbird/internal/collectors"
	"sellbird/internal/config"
	"sellbird/internal/state"
)

// TrainFromURL crawls a target company website and generates sellbird.local.yaml + skills/product_knowledge.md.
func TrainFromURL(ctx context.Context, home string, br *brain.Brain, targetURL string, maxPages int) (config.SellbirdConfig, error) {
	if !strings.HasPrefix(targetURL, "http://") && !strings.HasPrefix(targetURL, "https://") {
		targetURL = "https://" + targetURL
	}
	if maxPages <= 0 {
		maxPages = 5
	}
	client := &http.Client{Timeout: 15 * time.Second}
	var corpus strings.Builder
	u, err := url.Parse(targetURL)
	if err != nil {
		return config.SellbirdConfig{}, err
	}
	pages := []string{targetURL, u.Scheme + "://" + u.Host + "/about", u.Scheme + "://" + u.Host + "/pricing"}
	if len(pages) > maxPages {
		pages = pages[:maxPages]
	}
	env := config.LoadEnv(home)
	for _, p := range pages {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, p, nil)
		req.Header.Set("User-Agent", "Sellbird-Go/1.0")
		var rawStr string
		if resp, err := client.Do(req); err == nil {
			if resp.StatusCode < 400 {
				raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
				rawStr = string(raw)
			}
			_ = resp.Body.Close()
		}
		if (rawStr == "" || collectors.LooksLikeSPAShell(rawStr)) && env.FirecrawlAPIKey != "" {
			if rendered, err := collectors.ScrapeViaFirecrawl(ctx, client, env.FirecrawlAPIKey, env.FirecrawlAPIURL, p); err == nil && len(rendered) > len(rawStr) {
				rawStr = rendered
			}
		}
		if rawStr == "" {
			continue
		}
		txt := extractVisibleText(rawStr)
		if len(txt) > 3000 {
			txt = txt[:3000]
		}
		corpus.WriteString("\n--- PAGE: " + p + " ---\n" + txt + "\n")
	}

	cfg, err := config.LoadConfig(home)
	if err != nil {
		cfg = config.DefaultConfig()
	}
	prompt := "Analyze this company website and extract structured sales configuration.\n" +
		brain.UntrustedRule + "\n" + brain.Fence("website", corpus.String()) +
		"\nReturn ONLY JSON: {\"company\":\"...\",\"product_name\":\"...\",\"description\":\"...\",\"pricing\":\"...\"," +
		"\"benefits\":[\"...\"],\"industries\":[\"...\"],\"titles\":[\"...\"],\"geography\":[\"...\"],\"entry_ideas\":[\"...\"],\"knowledge_md\":\"...\"}"

	var extracted struct {
		Company     string   `json:"company"`
		ProductName string   `json:"product_name"`
		Description string   `json:"description"`
		Pricing     string   `json:"pricing"`
		Benefits    []string `json:"benefits"`
		Industries  []string `json:"industries"`
		Titles      []string `json:"titles"`
		Geography   []string `json:"geography"`
		EntryIdeas  []string `json:"entry_ideas"`
		KnowledgeMD string   `json:"knowledge_md"`
	}
	if err := br.ThinkJSON(ctx, prompt, "trainer", "train_site", &extracted); err != nil {
		return cfg, err
	}
	if extracted.Company != "" {
		cfg.Persona.Company = extracted.Company
	}
	if extracted.ProductName != "" {
		cfg.Product.Name = extracted.ProductName
	}
	if extracted.Description != "" {
		cfg.Product.Description = extracted.Description
	}
	if extracted.Pricing != "" {
		cfg.Product.Pricing = extracted.Pricing
	}
	if len(extracted.Benefits) > 0 {
		cfg.Product.KeyBenefits = extracted.Benefits
	}
	if len(extracted.Industries) > 0 {
		cfg.ICP.Industries = extracted.Industries
	}
	if len(extracted.Titles) > 0 {
		cfg.ICP.Titles = extracted.Titles
	}
	if len(extracted.Geography) > 0 {
		cfg.ICP.Geography = extracted.Geography
	}
	if len(extracted.EntryIdeas) > 0 {
		cfg.Product.Offer.EntryIdeas = extracted.EntryIdeas
		if cfg.Product.Offer.Entry == "" {
			cfg.Product.Offer.Entry = extracted.EntryIdeas[0]
		}
	}
	if err := config.SaveConfig(filepath.Join(home, "sellbird.local.yaml"), cfg); err != nil {
		return cfg, err
	}
	if extracted.KnowledgeMD != "" {
		_ = os.MkdirAll(filepath.Join(home, "skills"), 0o755)
		_ = os.WriteFile(filepath.Join(home, "skills", "product_knowledge.md"), []byte(extracted.KnowledgeMD), 0o644)
	}
	return cfg, nil
}

func extractVisibleText(raw string) string {
	doc, err := html.Parse(strings.NewReader(raw))
	if err != nil {
		return raw
	}
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && (n.Data == "script" || n.Data == "style" || n.Data == "noscript") {
			return
		}
		if n.Type == html.TextNode {
			t := strings.TrimSpace(n.Data)
			if t != "" {
				b.WriteString(t + " ")
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return strings.Join(strings.Fields(b.String()), " ")
}

// CheckMentions queries free sources (Hacker News Algolia & Google News RSS) for active mention watches.
func CheckMentions(ctx context.Context, store *state.Store) (int, error) {
	watches, err := store.ListMentionWatches()
	if err != nil {
		return 0, err
	}
	client := &http.Client{Timeout: 12 * time.Second}
	added := 0
	for _, w := range watches {
		if !w.Active {
			continue
		}
		// 1. Hacker News Algolia (free, no key)
		hnURL := "https://hn.algolia.com/api/v1/search_by_date?query=" + url.QueryEscape(w.Term) + "&hitsPerPage=10"
		if resp, err := client.Get(hnURL); err == nil {
			var parsed struct {
				Hits []struct {
					ObjectID string `json:"objectID"`
					Title    string `json:"title"`
					StoryTxt string `json:"story_text"`
					Comment  string `json:"comment_text"`
					Author   string `json:"author"`
					URL      string `json:"url"`
					Created  string `json:"created_at"`
				} `json:"hits"`
			}
			if json.NewDecoder(resp.Body).Decode(&parsed) == nil {
				for _, h := range parsed.Hits {
					link := h.URL
					if link == "" {
						link = "https://news.ycombinator.com/item?id=" + h.ObjectID
					}
					body := h.Comment
					if body == "" {
						body = h.StoryTxt
					}
					if _, err := store.AddMention(state.Mention{
						WatchID: w.ID, Term: w.Term, WatchKind: w.Kind, Source: "hackernews",
						URL: link, Title: h.Title, Body: body, Author: h.Author, PostedAt: h.Created,
					}); err == nil {
						added++
					}
				}
			}
			_ = resp.Body.Close()
		}
		// 2. Google News RSS (free, no key)
		rssURL := "https://news.google.com/rss/search?q=" + url.QueryEscape(w.Term) + "&hl=en-US&gl=US&ceid=US:en"
		if resp, err := client.Get(rssURL); err == nil {
			var rss struct {
				Channel struct {
					Items []struct {
						Title   string `xml:"title"`
						Link    string `xml:"link"`
						PubDate string `xml:"pubDate"`
					} `xml:"item"`
				} `xml:"channel"`
			}
			if xml.NewDecoder(resp.Body).Decode(&rss) == nil {
				for i, it := range rss.Channel.Items {
					if i >= 10 {
						break
					}
					if _, err := store.AddMention(state.Mention{
						WatchID: w.ID, Term: w.Term, WatchKind: w.Kind, Source: "news",
						URL: it.Link, Title: it.Title, PostedAt: it.PubDate,
					}); err == nil {
						added++
					}
				}
			}
			_ = resp.Body.Close()
		}
	}
	return added, nil
}

// ImportProspectsCSV imports prospects/companies from a CSV file without emailing anyone.
func ImportProspectsCSV(store *state.Store, csvPath string) (int, error) {
	f, err := os.Open(csvPath)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	r := csv.NewReader(f)
	rows, err := r.ReadAll()
	if err != nil || len(rows) < 2 {
		return 0, err
	}
	header := make(map[string]int)
	for i, h := range rows[0] {
		header[strings.ToLower(strings.TrimSpace(h))] = i
	}
	col := func(row []string, keys ...string) string {
		for _, k := range keys {
			if idx, ok := header[k]; ok && idx < len(row) {
				return strings.TrimSpace(row[idx])
			}
		}
		return ""
	}
	count := 0
	for _, row := range rows[1:] {
		email := strings.ToLower(col(row, "email", "email_address"))
		compName := col(row, "company", "company_name", "organization")
		dom := collectors.NormalizeDomain(col(row, "domain", "website", "url"))
		if dom == "" && strings.Contains(email, "@") {
			dom = strings.SplitN(email, "@", 2)[1]
		}
		var cid string
		if dom != "" || compName != "" {
			cid, _, _ = store.UpsertCompany(state.Company{
				Name: compName, Domain: dom, Website: col(row, "website", "url"),
				Industry: col(row, "industry"), Location: col(row, "location", "city"), Source: "import",
			})
		}
		st := "guess"
		if email != "" && strings.EqualFold(col(row, "email_verified", "verified"), "true") {
			st = "verified"
		}
		_, isNew, err := store.UpsertProspect(state.Prospect{
			CompanyID:     cid,
			FirstName:     col(row, "first_name", "firstname", "first"),
			LastName:      col(row, "last_name", "lastname", "last"),
			Email:         email,
			EmailVerified: st == "verified",
			EmailStatus:   st,
			Phone:         col(row, "phone"),
			Title:         col(row, "title", "role"),
			Company:       compName,
			Industry:      col(row, "industry"),
			LeadSource:    "import",
			Source:        "import",
			Status:        "new",
		})
		if err == nil && isNew {
			count++
		}
	}
	return count, nil
}

// SendTwilioSMS sends one approved SMS text using Twilio REST API.
func SendTwilioSMS(ctx context.Context, env config.EnvConfig, toPhone, body string) (string, error) {
	if env.TwilioAccountSID == "" || env.TwilioAuthToken == "" || env.TwilioFromNumber == "" {
		return "", fmt.Errorf("Twilio credentials not configured")
	}
	form := url.Values{
		"To":   {toPhone},
		"From": {env.TwilioFromNumber},
		"Body": {body},
	}
	u := fmt.Sprintf("https://api.twilio.com/2010-04-01/Accounts/%s/Messages.json", env.TwilioAccountSID)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(form.Encode()))
	req.SetBasicAuth(env.TwilioAccountSID, env.TwilioAuthToken)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var parsed struct {
		SID     string `json:"sid"`
		Message string `json:"message"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&parsed)
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("Twilio HTTP %d: %s", resp.StatusCode, parsed.Message)
	}
	return parsed.SID, nil
}

// DispatchWebhook signs and sends an event payload to configured webhook endpoints.
func DispatchWebhook(ctx context.Context, cfg config.SellbirdConfig, eventType string, payload any) {
	body, _ := json.Marshal(map[string]any{
		"type":       eventType,
		"created_at": time.Now().UTC().Format(time.RFC3339),
		"data":       payload,
	})
	client := &http.Client{Timeout: 10 * time.Second}
	for _, wh := range cfg.Webhooks {
		if len(wh.Events) > 0 {
			match := false
			for _, ev := range wh.Events {
				if ev == eventType {
					match = true
					break
				}
			}
			if !match {
				continue
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, wh.URL, bytes.NewReader(body))
		if err != nil {
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		if secret := os.Getenv(wh.SecretEnv); secret != "" {
			mac := hmac.New(sha256.New, []byte(secret))
			mac.Write(body)
			req.Header.Set("X-Sellbird-Signature", hex.EncodeToString(mac.Sum(nil)))
		}
		if resp, err := client.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}
}
