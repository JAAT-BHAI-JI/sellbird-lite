package collectors

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"sellbird/internal/config"
	"sellbird/internal/gate"
	"sellbird/internal/state"
)

var junkDomainPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)(^|\.)(yelp|yellowpages|superpages|manta|bbb|angi|angieslist|homeadvisor)\.`),
	regexp.MustCompile(`(?i)(^|\.)(thumbtack|houzz|porch|buildzoom|networx|modernize|nextdoor)\.`),
	regexp.MustCompile(`(?i)(^|\.)(facebook|instagram|twitter|x|linkedin|youtube|tiktok|pinterest)\.`),
	regexp.MustCompile(`(?i)(^|\.)(indeed|glassdoor|ziprecruiter|craigslist|zillow|realtor)\.`),
	regexp.MustCompile(`(?i)(^|\.)(mapquest|foursquare|tripadvisor|trustpilot|birdeye|expertise)\.`),
	regexp.MustCompile(`(?i)(^|\.)(indiamart|justdial|tradeindia|exportersindia|sulekha|urbanpro)\.`),
	regexp.MustCompile(`(?i)(^|\.)(wikipedia|reddit|quora|medium|substack|forbes|inc|entrepreneur)\.`),
	regexp.MustCompile(`(?i)\.(edu|gov|mil)$`),
	regexp.MustCompile(`(?i)(^|\.)(ycombinator|crunchbase|techcrunch|wellfound|pitchbook|producthunt|github\.com)`),
	regexp.MustCompile(`(?i)(^|\.)(google|bing|yahoo|duckduckgo|amazon|apple|microsoft)\.`),
	regexp.MustCompile(`(?i)(wordpress|wix|squarespace|shopify|godaddy|weebly|webflow)\.com$`),
}

var junkNamePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)^\s*(top|best|\d+)\s+\d*\s*(best\s+)?\w+.*\b(in|near|of)\b`),
	regexp.MustCompile(`(?i)\b(directory|listings?|reviews? of|compare|find a|list of)\b`),
}

// NormalizeDomain extracts a bare lowercase www-less hostname.
func NormalizeDomain(raw string) string {
	raw = strings.TrimSpace(strings.ToLower(raw))
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	host := strings.Trim(strings.ToLower(u.Hostname()), ".")
	return strings.TrimPrefix(host, "www.")
}

// IsJunk reports whether a domain or business title is a directory, social network, or aggregator.
func IsJunk(domain, name string) bool {
	dom := NormalizeDomain(domain)
	if dom != "" {
		for _, re := range junkDomainPatterns {
			if re.MatchString(dom) {
				return true
			}
		}
	}
	for _, re := range junkNamePatterns {
		if re.MatchString(name) {
			return true
		}
	}
	return false
}

// DiscoveryQuery represents one search query against a discovery provider.
type DiscoveryQuery struct {
	Term       string `json:"term"`
	Location   string `json:"location"`
	Depth      int    `json:"depth"`
	Limit      int    `json:"limit"`
	Coordinate string `json:"coordinate"`
	Preset     string `json:"preset"`
}

func (q DiscoveryQuery) Keyword() string {
	if q.Location != "" {
		return strings.TrimSpace(q.Term + " " + q.Location)
	}
	return strings.TrimSpace(q.Term)
}

// DiscoveredBiz is one normalized business record from discovery.
type DiscoveredBiz struct {
	Name       string
	Domain     string
	Website    string
	Location   string
	Phone      string
	Industry   string
	ExternalID string
	Source     string
	SourceURL  string
	SerpRank   *int
	MapsRank   *int
	LocalPack  *int
	Rating     *float64
	Reviews    *int
	Unclaimed  bool
}

// DiscoveryReport summarizes a discovery execution.
type DiscoveryReport struct {
	Provider       string   `json:"provider"`
	Queries        int      `json:"queries"`
	QueriesRan     int      `json:"queries_ran"`
	EstimatedCost  float64  `json:"estimated_cost"`
	ActualCost     float64  `json:"actual_cost"`
	Found          int      `json:"found"`
	NewCompanies   int      `json:"new_companies"`
	KnownCompanies int      `json:"known_companies"`
	Junk           int      `json:"junk"`
	Excluded       int      `json:"excluded"`
	Observations   int      `json:"observations"`
	RunID          string   `json:"run_id"`
	Stopped        string   `json:"stopped"`
	Errors         []string `json:"errors"`
}

// ProviderInfo describes an available discovery backend for the dashboard.
type ProviderInfo struct {
	Key        string  `json:"key"`
	Label      string  `json:"label"`
	Kind       string  `json:"kind"`
	Configured bool    `json:"configured"`
	CostPerQ   float64 `json:"cost_per_query"`
	Note       string  `json:"note"`
}

// ListProviders returns all discovery providers and whether their credentials are present.
func ListProviders(env config.EnvConfig) []ProviderInfo {
	return []ProviderInfo{
		{Key: "osm", Label: "OpenStreetMap (Free)", Kind: "listings", Configured: true, CostPerQ: 0, Note: "Free local business listings via Overpass API"},
		{Key: "firecrawl", Label: "Firecrawl Search", Kind: "serp", Configured: env.FirecrawlAPIKey != "", CostPerQ: 0, Note: "Web search + JS scraping via Firecrawl CLI/API credits"},
		{Key: "tinyfish", Label: "TinyFish Search", Kind: "serp", Configured: env.TinyFishAPIKey != "", CostPerQ: 0, Note: "Free tier web search"},
		{Key: "serper", Label: "Serper (Google SERP)", Kind: "serp", Configured: env.SerperAPIKey != "", CostPerQ: 0.001, Note: "Google SERP + Maps results"},
		{Key: "dataforseo", Label: "DataForSEO", Kind: "serp", Configured: env.DataForSEOLogin != "" && env.DataForSEOPassword != "", CostPerQ: 0.006, Note: "Organic SERP + Google Maps listings"},
	}
}

// BuildQueries generates discovery queries from ICP config.
func BuildQueries(cfg config.SellbirdConfig, cities []string, depth, limit int, preset string) []DiscoveryQuery {
	if depth <= 0 {
		depth = 30
	}
	if limit <= 0 {
		limit = 50
	}
	terms := cfg.ICP.Industries
	if len(terms) == 0 && cfg.Product.Name != "" {
		terms = []string{cfg.Product.Name}
	}
	if len(terms) == 0 {
		terms = []string{"software"}
	}
	places := cities
	if len(places) == 0 {
		places = cfg.ICP.Geography
	}
	if len(places) == 0 {
		places = []string{""}
	}
	var out []DiscoveryQuery
	for _, t := range terms {
		for _, p := range places {
			term := t
			if preset == "yc" {
				term = fmt.Sprintf(`"backed by Y Combinator" %s -site:ycombinator.com -site:linkedin.com`, t)
			} else if preset == "hiring" {
				term = fmt.Sprintf(`careers %s -site:greenhouse.io -site:lever.co -site:linkedin.com`, t)
			} else if preset == "funding" {
				term = fmt.Sprintf(`%s ("we raised" OR "seed round" OR "Series A") -site:techcrunch.com -site:linkedin.com`, t)
			}
			out = append(out, DiscoveryQuery{
				Term:       term,
				Location:   p,
				Depth:      depth,
				Limit:      limit,
				Coordinate: cfg.ICP.GeoCoordinates[p],
				Preset:     preset,
			})
		}
	}
	return out
}

// EstimateCost calculates estimated USD cost for a batch of queries.
func EstimateCost(provider string, queries []DiscoveryQuery) float64 {
	switch provider {
	case "dataforseo":
		return float64(len(queries)) * 0.006
	case "serper":
		return float64(len(queries)) * 0.001
	default:
		return 0
	}
}

// RunDiscovery executes queries, deduplicates companies, filters junk/DNC, and records observations.
func RunDiscovery(ctx context.Context, store *state.Store, cfg config.SellbirdConfig, env config.EnvConfig, provider string, queries []DiscoveryQuery, maxSpend float64, dryRun bool) (DiscoveryReport, error) {
	if provider == "" {
		provider = "osm"
	}
	if len(queries) == 0 {
		queries = BuildQueries(cfg, nil, 30, 50, "")
	}
	rep := DiscoveryReport{
		Provider:      provider,
		Queries:       len(queries),
		EstimatedCost: EstimateCost(provider, queries),
	}
	if dryRun {
		return rep, nil
	}
	if rep.EstimatedCost > maxSpend && maxSpend > 0 {
		rep.Stopped = "over budget"
		rep.Errors = append(rep.Errors, fmt.Sprintf("estimated $%.3f exceeds $%.2f cap", rep.EstimatedCost, maxSpend))
		return rep, nil
	}
	_ = ConfirmFreeSignals(store)
	confirmed, _ := store.ConfirmedSignalCodes()
	runID, _ := store.StartRun("discover", provider, map[string]any{"queries": len(queries)})
	rep.RunID = runID

	client := &http.Client{Timeout: 35 * time.Second}
	for i, q := range queries {
		if paused, _ := store.GetSetting("discovery_paused"); paused != "" {
			rep.Stopped = "paused"
			break
		}
		if maxSpend > 0 && rep.ActualCost > maxSpend {
			rep.Stopped = "budget reached"
			break
		}
		if i > 0 && provider == "osm" {
			select {
			case <-ctx.Done():
				rep.Stopped = "cancelled"
				break
			case <-time.After(1500 * time.Millisecond):
			}
		}
		rep.QueriesRan++
		var found []DiscoveredBiz
		var cost float64
		var err error
		switch provider {
		case "osm":
			found, err = fetchOSM(ctx, client, q)
		case "serper":
			found, cost, err = fetchSerper(ctx, client, env.SerperAPIKey, q)
		case "dataforseo":
			found, cost, err = fetchDataForSEO(ctx, client, env, q)
		case "tinyfish":
			found, err = fetchTinyFish(ctx, client, env.TinyFishAPIKey, q)
		case "firecrawl":
			found, err = FetchFirecrawlSearch(ctx, client, env.FirecrawlAPIKey, env.FirecrawlAPIURL, q)
		default:
			err = fmt.Errorf("unknown provider %q", provider)
		}
		rep.ActualCost += cost
		if err != nil {
			rep.Errors = append(rep.Errors, fmt.Sprintf("%s: %v", q.Keyword(), err))
			continue
		}
		rep.Found += len(found)
		var obsBatch []state.Observation
		for _, biz := range found {
			dom := NormalizeDomain(biz.Website)
			if dom == "" {
				dom = NormalizeDomain(biz.Domain)
			}
			biz.Domain = dom
			if IsJunk(dom, biz.Name) {
				rep.Junk++
				continue
			}
			if dom != "" && gate.DoNotContactDomainMatch(dom, cfg.Compliance.DoNotContact) != "" {
				rep.Excluded++
				continue
			}
			if dom == "" && biz.ExternalID == "" {
				continue
			}
			cid, isNew, err := store.UpsertCompany(state.Company{
				Name:       biz.Name,
				Domain:     dom,
				Website:    biz.Website,
				Industry:   biz.Industry,
				Location:   biz.Location,
				Phone:      biz.Phone,
				ExternalID: biz.ExternalID,
				Source:     biz.Source,
				SourceURL:  biz.SourceURL,
			})
			if err != nil {
				continue
			}
			if isNew {
				rep.NewCompanies++
			} else {
				rep.KnownCompanies++
			}
			if confirmed["FOUND_IN_SERP"] {
				obsBatch = append(obsBatch, state.Observation{
					CompanyID: cid, SignalCode: "FOUND_IN_SERP", Collector: "discover",
					ValueText: q.Keyword(), Confidence: 1.0, EvidenceURL: biz.SourceURL, RunID: runID,
				})
			}
			if dom == "" && confirmed["NO_WEBSITE"] {
				one := 1.0
				obsBatch = append(obsBatch, state.Observation{
					CompanyID: cid, SignalCode: "NO_WEBSITE", Collector: "discover",
					ValueNum: &one, Confidence: 1.0, EvidenceURL: biz.SourceURL, RunID: runID,
				})
			}
			if biz.SerpRank != nil && confirmed["SERP_RANK"] {
				v := float64(*biz.SerpRank)
				obsBatch = append(obsBatch, state.Observation{
					CompanyID: cid, SignalCode: "SERP_RANK", Collector: "discover",
					ValueNum: &v, ValueText: q.Keyword(), Confidence: 1.0, EvidenceURL: biz.SourceURL, RunID: runID,
				})
			}
			if biz.MapsRank != nil && confirmed["MAPS_RANK"] {
				v := float64(*biz.MapsRank)
				obsBatch = append(obsBatch, state.Observation{
					CompanyID: cid, SignalCode: "MAPS_RANK", Collector: "discover",
					ValueNum: &v, ValueText: q.Keyword(), Confidence: 1.0, EvidenceURL: biz.SourceURL, RunID: runID,
				})
			}
		}
		if len(obsBatch) > 0 {
			n, _ := store.AddObservations(obsBatch, runID)
			rep.Observations += n
		}
	}
	_ = store.FinishRun(runID, "completed", rep.NewCompanies+rep.KnownCompanies, rep.ActualCost, strings.Join(rep.Errors, "; "))
	return rep, nil
}

func fetchOSM(ctx context.Context, client *http.Client, q DiscoveryQuery) ([]DiscoveredBiz, error) {
	// Resolve bounding box via Nominatim if coordinate isn'\''t set.
	lat, lon := 37.7749, -122.4194
	radiusM := 25000
	if q.Coordinate != "" {
		var rkm float64
		if _, err := fmt.Sscanf(q.Coordinate, "%f,%f,%f", &lat, &lon, &rkm); err == nil && rkm > 0 {
			radiusM = int(rkm * 1000)
		}
	} else if q.Location != "" {
		nomURL := "https://nominatim.openstreetmap.org/search?format=json&limit=1&q=" + url.QueryEscape(q.Location)
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, nomURL, nil)
		req.Header.Set("User-Agent", "Sellbird-Go/1.0")
		if resp, err := client.Do(req); err == nil {
			defer resp.Body.Close()
			var hits []struct {
				Lat string `json:"lat"`
				Lon string `json:"lon"`
			}
			if json.NewDecoder(resp.Body).Decode(&hits) == nil && len(hits) > 0 {
				_, _ = fmt.Sscanf(hits[0].Lat, "%f", &lat)
				_, _ = fmt.Sscanf(hits[0].Lon, "%f", &lon)
			}
		}
	}
	term := strings.ReplaceAll(strings.ToLower(q.Term), `"`, "")
	overpassQ := fmt.Sprintf(`[out:json][timeout:25];(node["name"~"%s",i](around:%d,%f,%f);way["name"~"%s",i](around:%d,%f,%f);node["shop"](around:%d,%f,%f)["name"];node["office"](around:%d,%f,%f)["name"];);out center %d;`,
		escapeOverpass(term), radiusM, lat, lon,
		escapeOverpass(term), radiusM, lat, lon,
		radiusM, lat, lon,
		radiusM, lat, lon,
		q.Limit,
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://overpass-api.de/api/interpreter", strings.NewReader("data="+url.QueryEscape(overpassQ)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "Sellbird-Go/1.0")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("Overpass HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		Elements []struct {
			Type string            `json:"type"`
			ID   int64             `json:"id"`
			Tags map[string]string `json:"tags"`
		} `json:"elements"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&parsed); err != nil {
		return nil, err
	}
	var out []DiscoveredBiz
	for _, el := range parsed.Elements {
		name := strings.TrimSpace(el.Tags["name"])
		if name == "" {
			continue
		}
		web := strings.TrimSpace(el.Tags["website"])
		if web == "" {
			web = strings.TrimSpace(el.Tags["contact:website"])
		}
		if web != "" && !strings.HasPrefix(web, "http") {
			web = "https://" + web
		}
		phone := el.Tags["phone"]
		if phone == "" {
			phone = el.Tags["contact:phone"]
		}
		city := el.Tags["addr:city"]
		if city == "" {
			city = q.Location
		}
		out = append(out, DiscoveredBiz{
			Name:       name,
			Website:    web,
			Domain:     NormalizeDomain(web),
			Location:   city,
			Phone:      phone,
			Industry:   q.Term,
			ExternalID: fmt.Sprintf("osm:%s/%d", el.Type, el.ID),
			Source:     "osm",
			SourceURL:  fmt.Sprintf("https://www.openstreetmap.org/%s/%d", el.Type, el.ID),
		})
	}
	return out, nil
}

func escapeOverpass(s string) string {
	s = strings.ReplaceAll(s, `\`, ``)
	s = strings.ReplaceAll(s, `"`, ``)
	return s
}

func fetchSerper(ctx context.Context, client *http.Client, apiKey string, q DiscoveryQuery) ([]DiscoveredBiz, float64, error) {
	if apiKey == "" {
		return nil, 0, fmt.Errorf("SERPER_API_KEY not configured")
	}
	num := q.Depth
	if num <= 0 || num > 100 {
		num = 30
	}
	payload, _ := json.Marshal(map[string]any{"q": q.Keyword(), "num": num})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://google.serper.dev/search", bytes.NewReader(payload))
	req.Header.Set("X-API-KEY", apiKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, 0, fmt.Errorf("Serper HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		Organic []struct {
			Title    string `json:"title"`
			Link     string `json:"link"`
			Position int    `json:"position"`
		} `json:"organic"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, 0.001, err
	}
	var out []DiscoveredBiz
	for _, r := range parsed.Organic {
		pos := r.Position
		out = append(out, DiscoveredBiz{
			Name:      CleanBusinessTitle(r.Title, NormalizeDomain(r.Link)),
			Website:   r.Link,
			Domain:    NormalizeDomain(r.Link),
			Location:  q.Location,
			Industry:  q.Term,
			Source:    "serper",
			SourceURL: r.Link,
			SerpRank:  &pos,
		})
	}
	return out, 0.001, nil
}

func fetchDataForSEO(ctx context.Context, client *http.Client, env config.EnvConfig, q DiscoveryQuery) ([]DiscoveredBiz, float64, error) {
	if env.DataForSEOLogin == "" || env.DataForSEOPassword == "" {
		return nil, 0, fmt.Errorf("DATAFORSEO credentials not configured")
	}
	host := "api.dataforseo.com"
	if env.DataForSEOSandbox != "" {
		host = "sandbox.dataforseo.com"
	}
	depth := q.Depth
	if depth <= 0 || depth > 100 {
		depth = 30
	}
	body, _ := json.Marshal([]map[string]any{{
		"keyword":       q.Keyword(),
		"location_name": "United States",
		"language_code": "en",
		"depth":         depth,
	}})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+host+"/v3/serp/google/organic/live/advanced", bytes.NewReader(body))
	auth := base64.StdEncoding.EncodeToString([]byte(env.DataForSEOLogin + ":" + env.DataForSEOPassword))
	req.Header.Set("Authorization", "Basic "+auth)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, 0, fmt.Errorf("DataForSEO HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		Cost  float64 `json:"cost"`
		Tasks []struct {
			Result []struct {
				Items []struct {
					Type     string `json:"type"`
					Title    string `json:"title"`
					URL      string `json:"url"`
					Domain   string `json:"domain"`
					RankAbs  int    `json:"rank_absolute"`
				} `json:"items"`
			} `json:"result"`
		} `json:"tasks"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, 0.006, err
	}
	var out []DiscoveredBiz
	for _, t := range parsed.Tasks {
		for _, res := range t.Result {
			for _, it := range res.Items {
				if it.Type != "organic" || it.URL == "" {
					continue
				}
				rank := it.RankAbs
				dom := NormalizeDomain(it.Domain)
				if dom == "" {
					dom = NormalizeDomain(it.URL)
				}
				out = append(out, DiscoveredBiz{
					Name:      CleanBusinessTitle(it.Title, dom),
					Website:   it.URL,
					Domain:    dom,
					Location:  q.Location,
					Industry:  q.Term,
					Source:    "dataforseo",
					SourceURL: it.URL,
					SerpRank:  &rank,
				})
			}
		}
	}
	return out, parsed.Cost, nil
}

func fetchTinyFish(ctx context.Context, client *http.Client, apiKey string, q DiscoveryQuery) ([]DiscoveredBiz, error) {
	if apiKey == "" {
		return nil, fmt.Errorf("TINYFISH_API_KEY not configured")
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.tinyfish.io/v1/search?q="+url.QueryEscape(q.Keyword()), nil)
	req.Header.Set("Authorization", "Bearer "+apiKey)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("TinyFish HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		Results []struct {
			Title string `json:"title"`
			URL   string `json:"url"`
		} `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, err
	}
	var out []DiscoveredBiz
	for i, r := range parsed.Results {
		rank := i + 1
		dom := NormalizeDomain(r.URL)
		out = append(out, DiscoveredBiz{
			Name:      CleanBusinessTitle(r.Title, dom),
			Website:   r.URL,
			Domain:    dom,
			Location:  q.Location,
			Industry:  q.Term,
			Source:    "tinyfish",
			SourceURL: r.URL,
			SerpRank:  &rank,
		})
	}
	return out, nil
}

var titleSepRe = regexp.MustCompile(`\s+[|\-–—·•]\s+|\s*[|•·]\s*|:\s+`)

// CleanBusinessTitle picks the page-title segment that best represents the business name.
func CleanBusinessTitle(title, domain string) string {
	title = strings.TrimSpace(title)
	if title == "" {
		return domain
	}
	stem := strings.SplitN(NormalizeDomain(domain), ".", 2)[0]
	segs := titleSepRe.Split(title, -1)
	for _, seg := range segs {
		s := strings.TrimSpace(seg)
		if s == "" {
			continue
		}
		low := strings.ToLower(s)
		if stem != "" && len(stem) >= 3 && strings.Contains(strings.ReplaceAll(low, " ", ""), stem) {
			return s
		}
	}
	if len(segs) > 0 && strings.TrimSpace(segs[0]) != "" {
		return strings.TrimSpace(segs[0])
	}
	return title
}
