package collectors

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"sellbird/internal/config"
	"sellbird/internal/state"
)

var techFingerprints = map[string][]*regexp.Regexp{
	"WordPress":               {regexp.MustCompile(`wp-content/`), regexp.MustCompile(`wp-includes/`)},
	"Shopify":                 {regexp.MustCompile(`cdn\.shopify\.com`), regexp.MustCompile(`myshopify\.com`)},
	"Wix":                     {regexp.MustCompile(`static\.parastorage\.com`)},
	"Squarespace":             {regexp.MustCompile(`static1\.squarespace\.com`)},
	"Webflow":                 {regexp.MustCompile(`assets\.website-files\.com`), regexp.MustCompile(`data-wf-domain`)},
	"Duda":                    {regexp.MustCompile(`irp\.cdn-website\.com`)},
	"GoDaddy Website Builder": {regexp.MustCompile(`img1\.wsimg\.com`)},
	"HubSpot":                 {regexp.MustCompile(`js\.hs-scripts\.com`), regexp.MustCompile(`js\.hsforms\.net`)},
	"Google Analytics":        {regexp.MustCompile(`googletagmanager\.com/gtag`), regexp.MustCompile(`google-analytics\.com`)},
	"Google Tag Manager":      {regexp.MustCompile(`googletagmanager\.com/gtm\.js`)},
	"Intercom":                {regexp.MustCompile(`widget\.intercom\.io`)},
	"Drift":                   {regexp.MustCompile(`js\.driftt\.com`)},
	"Podium":                  {regexp.MustCompile(`connect\.podium\.com`)},
	"Birdeye":                 {regexp.MustCompile(`birdeye\.com`)},
	"Calendly":                {regexp.MustCompile(`assets\.calendly\.com`)},
	"ServiceTitan":            {regexp.MustCompile(`servicetitan`)},
	"Jobber":                  {regexp.MustCompile(`getjobber\.com`)},
	"Housecall Pro":           {regexp.MustCompile(`housecallpro`)},
	"CallRail":                {regexp.MustCompile(`cdn\.callrail\.com`)},
	"Stripe":                  {regexp.MustCompile(`js\.stripe\.com`)},
}

var (
	googleAdsRe   = regexp.MustCompile(`(?i)googleadservices\.com|gtag/js\?id=AW-|google_conversion`)
	metaPixelRe   = regexp.MustCompile(`(?i)connect\.facebook\.net/[^"']*fbevents\.js|fbq\s*\(\s*['"]init`)
	bookingRe     = regexp.MustCompile(`(?i)calendly\.com|acuityscheduling|schedulicity|squareup\.com/appointments|setmore|book(ing)?[-_]?now|schedule[-_]?(an?[-_])?(appointment|estimate|consultation)|housecallpro|getjobber\.com|servicetitan`)
	schemaLDRe    = regexp.MustCompile(`(?i)<script[^>]+type=["']application/ld\+json["']`)
	agencyLinkRe  = regexp.MustCompile(`(?is)(?:powered|website|site|web\s*design|designed|developed|built|created)\s+(?:by|&)\s*<a[^>]+href=["']([^"']+)["'][^>]*>([^<]{2,60})</a>`)
	sitemapLocRe  = regexp.MustCompile(`(?i)<loc>`)
	sitemapDateRe = regexp.MustCompile(`(?i)<lastmod>\s*(\d{4}-\d{2}-\d{2})`)
	ycRe          = regexp.MustCompile(`(?i)backed by y combinator|ycombinator\.com/companies/`)
	accelRe       = regexp.MustCompile(`(?i)backed by (Techstars|500 Global|Antler|Entrepreneur First|South Park Commons|Neo|AI Grant|Plug and Play)`)
	atsLinkRe     = regexp.MustCompile(`(?i)https?://(?:boards\.greenhouse\.io|jobs\.lever\.co|jobs\.ashbyhq\.com|apply\.workable\.com)/([a-zA-Z0-9._-]+)`)
)

var aiCrawlers = []string{"gptbot", "google-extended", "ccbot", "anthropic-ai", "claudebot", "perplexitybot", "bytespider"}

// ProfileCompanies fetches homepage, robots.txt, sitemap.xml, and ATS boards concurrently
// to emit profile observations without spending AI tokens.
func ProfileCompanies(ctx context.Context, store *state.Store, companies []state.Company, cfg config.SellbirdConfig, env config.EnvConfig) (int, string, error) {
	if len(companies) == 0 {
		return 0, "", nil
	}
	_ = ConfirmFreeSignals(store)
	confirmed, _ := store.ConfirmedSignalCodes()
	runID, _ := store.StartRun("profile", "http", map[string]any{"companies": len(companies)})

	client := &http.Client{Timeout: 12 * time.Second}
	var mu sync.Mutex
	var allObs []state.Observation
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup

	roleKeywords := cfg.ICP.HiringSignals
	if len(roleKeywords) == 0 {
		roleKeywords = cfg.ICP.Titles
	}

	for _, comp := range companies {
		comp := comp
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			baseURL := strings.TrimSpace(comp.Website)
			if baseURL == "" && comp.Domain != "" {
				baseURL = "https://" + comp.Domain
			}
			if baseURL == "" {
				_ = store.StampProfileChecked(comp.ID)
				return
			}
			obs, tech, sigList := profileOne(ctx, client, comp, baseURL, confirmed, roleKeywords, env, runID)
			_ = store.StampProfileChecked(comp.ID)
			if len(tech) > 0 || len(sigList) > 0 {
				_ = store.UpdateCompanyTechAndSignals(comp.ID, tech, sigList)
			}
			if len(obs) > 0 {
				mu.Lock()
				allObs = append(allObs, obs...)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	recorded := 0
	if len(allObs) > 0 {
		recorded, _ = store.AddObservations(allObs, runID)
	}
	_ = store.FinishRun(runID, "completed", len(companies), 0, "")
	return recorded, runID, nil
}

func profileOne(ctx context.Context, client *http.Client, comp state.Company, baseURL string, confirmed map[string]bool, roles []string, env config.EnvConfig, runID string) ([]state.Observation, []string, []map[string]any) {
	var obs []state.Observation
	var tech []string
	var sigSummary []map[string]any

	htmlBody, finalURL := fetchText(ctx, client, baseURL, 512*1024)
	if (htmlBody == "" || LooksLikeSPAShell(htmlBody)) && env.ObscuraCDPURL != "" {
		if rendered, err := FetchViaObscuraCDP(ctx, env.ObscuraCDPURL, baseURL); err == nil && len(rendered) > len(htmlBody) {
			htmlBody = rendered
		}
	}
	if (htmlBody == "" || LooksLikeSPAShell(htmlBody)) && env.FirecrawlAPIKey != "" {
		if rendered, err := ScrapeViaFirecrawl(ctx, client, env.FirecrawlAPIKey, env.FirecrawlAPIURL, baseURL); err == nil && len(rendered) > len(htmlBody) {
			htmlBody = rendered
		}
	}
	if finalURL == "" {
		finalURL = baseURL
	}
	if htmlBody == "" {
		return obs, tech, sigSummary
	}

	// Tech stack
	for name, patterns := range techFingerprints {
		for _, re := range patterns {
			if re.MatchString(htmlBody) {
				tech = append(tech, name)
				if confirmed["TECH_STACK"] {
					obs = append(obs, state.Observation{
						CompanyID: comp.ID, SignalCode: "TECH_STACK", Collector: "profile",
						ValueText: name, Confidence: 1.0, EvidenceURL: finalURL, RunID: runID,
					})
				}
				break
			}
		}
	}

	one := 1.0
	addBool := func(code, detail string) {
		sigSummary = append(sigSummary, map[string]any{"type": code, "detail": detail})
		if confirmed[code] {
			obs = append(obs, state.Observation{
				CompanyID: comp.ID, SignalCode: code, Collector: "profile",
				ValueNum: &one, ValueText: detail, Confidence: 1.0, EvidenceURL: finalURL, RunID: runID,
			})
		}
	}

	if googleAdsRe.MatchString(htmlBody) {
		addBool("RUNNING_GOOGLE_ADS", "Google Ads tag detected")
	}
	if metaPixelRe.MatchString(htmlBody) {
		addBool("RUNNING_META_ADS", "Meta Pixel detected")
	}
	if !schemaLDRe.MatchString(htmlBody) {
		addBool("NO_SCHEMA_MARKUP", "No JSON-LD schema markup")
	}
	if !bookingRe.MatchString(htmlBody) {
		addBool("NO_ONLINE_BOOKING", "No online booking widget detected")
	}
	if ycRe.MatchString(htmlBody) {
		addBool("YC_BACKED", "Y Combinator mentioned on site")
	}
	if m := accelRe.FindStringSubmatch(htmlBody); len(m) > 1 {
		sigSummary = append(sigSummary, map[string]any{"type": "ACCELERATOR", "detail": m[1]})
		if confirmed["ACCELERATOR"] {
			obs = append(obs, state.Observation{
				CompanyID: comp.ID, SignalCode: "ACCELERATOR", Collector: "profile",
				ValueText: m[1], Confidence: 0.9, EvidenceURL: finalURL, RunID: runID,
			})
		}
	}
	if m := agencyLinkRe.FindStringSubmatch(htmlBody); len(m) > 2 {
		agencyHost := NormalizeDomain(m[1])
		agencyName := strings.TrimSpace(m[2])
		if agencyHost != "" && agencyHost != NormalizeDomain(finalURL) && !isBenignFooterHost(agencyHost) {
			sigSummary = append(sigSummary, map[string]any{"type": "INCUMBENT_AGENCY", "detail": agencyName})
			if confirmed["INCUMBENT_AGENCY"] {
				obs = append(obs, state.Observation{
					CompanyID: comp.ID, SignalCode: "INCUMBENT_AGENCY", Collector: "profile",
					ValueText: agencyName, Confidence: 0.85, EvidenceURL: m[1], RunID: runID,
				})
			}
		}
	}

	// robots.txt check
	if u, err := url.Parse(finalURL); err == nil {
		root := u.Scheme + "://" + u.Host
		if robots, _ := fetchText(ctx, client, root+"/robots.txt", 64*1024); robots != "" {
			lowR := strings.ToLower(robots)
			for _, bot := range aiCrawlers {
				if strings.Contains(lowR, bot) && strings.Contains(lowR, "disallow: /") {
					addBool("BLOCKS_AI_CRAWLERS", "robots.txt blocks "+bot)
					break
				}
			}
		}
		// sitemap.xml check
		if sm, _ := fetchText(ctx, client, root+"/sitemap.xml", 256*1024); sm != "" {
			pages := float64(len(sitemapLocRe.FindAllString(sm, -1)))
			if pages > 0 && confirmed["SITE_PAGE_COUNT"] {
				obs = append(obs, state.Observation{
					CompanyID: comp.ID, SignalCode: "SITE_PAGE_COUNT", Collector: "profile",
					ValueNum: &pages, Confidence: 1.0, EvidenceURL: root + "/sitemap.xml", RunID: runID,
				})
			}
			var newest time.Time
			for _, dm := range sitemapDateRe.FindAllStringSubmatch(sm, 50) {
				if t, err := time.Parse("2006-01-02", dm[1]); err == nil && t.After(newest) {
					newest = t
				}
			}
			if !newest.IsZero() {
				staleDays := time.Since(newest).Hours() / 24
				if staleDays > 180 && confirmed["BLOG_STALE"] {
					obs = append(obs, state.Observation{
						CompanyID: comp.ID, SignalCode: "BLOG_STALE", Collector: "profile",
						ValueNum: &staleDays, ValueText: newest.Format("2006-01-02"), Confidence: 0.85,
						EvidenceURL: root + "/sitemap.xml", RunID: runID,
					})
				}
			}
		}
	}

	// ATS job-board check (Greenhouse / Lever / Ashby)
	if m := atsLinkRe.FindStringSubmatch(htmlBody); len(m) > 1 && confirmed["HIRING_ROLE"] {
		for _, role := range matchATSRoles(ctx, client, m[0], m[1], roles) {
			obs = append(obs, state.Observation{
				CompanyID: comp.ID, SignalCode: "HIRING_ROLE", Collector: "profile",
				ValueText: role, Confidence: 1.0, EvidenceURL: m[0], RunID: runID,
			})
			sigSummary = append(sigSummary, map[string]any{"type": "HIRING_ROLE", "detail": role})
		}
	}

	return obs, tech, sigSummary
}

func matchATSRoles(ctx context.Context, client *http.Client, boardURL, slug string, keywords []string) []string {
	low := strings.ToLower(boardURL)
	var titles []string
	if strings.Contains(low, "greenhouse.io") {
		txt, _ := fetchText(ctx, client, "https://boards-api.greenhouse.io/v1/boards/"+slug+"/jobs", 256*1024)
		var parsed struct {
			Jobs []struct {
				Title string `json:"title"`
			} `json:"jobs"`
		}
		if json.Unmarshal([]byte(txt), &parsed) == nil {
			for _, j := range parsed.Jobs {
				titles = append(titles, j.Title)
			}
		}
	} else if strings.Contains(low, "lever.co") {
		txt, _ := fetchText(ctx, client, "https://api.lever.co/v0/postings/"+slug, 256*1024)
		var parsed []struct {
			Text string `json:"text"`
		}
		if json.Unmarshal([]byte(txt), &parsed) == nil {
			for _, j := range parsed {
				titles = append(titles, j.Text)
			}
		}
	}
	var matched []string
	for _, t := range titles {
		lt := strings.ToLower(t)
		for _, kw := range keywords {
			if kw != "" && strings.Contains(lt, strings.ToLower(kw)) {
				matched = append(matched, t)
				break
			}
		}
		if len(matched) >= 5 {
			break
		}
	}
	return matched
}

func fetchText(ctx context.Context, client *http.Client, rawURL string, maxBytes int64) (string, string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", ""
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/121.0.0.0 Safari/537.36")
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	resp, err := client.Do(req)
	if err != nil {
		return "", ""
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return "", ""
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes))
	if err != nil {
		return "", ""
	}
	return string(body), resp.Request.URL.String()
}

func isBenignFooterHost(host string) bool {
	for _, b := range []string{
		"facebook.", "instagram.", "twitter.", "x.com", "linkedin.", "youtube.",
		"wordpress.org", "wix.com", "squarespace.com", "shopify.com", "webflow.com",
		"cloudflare", "godaddy", "w3.org", "schema.org", "google.", "stripe.com",
	} {
		if strings.Contains(host, b) {
			return true
		}
	}
	return false
}

// Unused helper guard if strconv needed later.
var _ = strconv.Itoa
