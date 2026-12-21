package collectors

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const defaultFirecrawlURL = "https://api.firecrawl.dev"

func firecrawlPost(ctx context.Context, client *http.Client, apiKey, apiURL, endpoint string, payload any) ([]byte, error) {
	if strings.TrimSpace(apiKey) == "" {
		return nil, fmt.Errorf("FIRECRAWL_API_KEY not configured")
	}
	base := strings.TrimRight(strings.TrimSpace(apiURL), "/")
	if base == "" {
		base = defaultFirecrawlURL
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")
	if client == nil {
		client = &http.Client{Timeout: 35 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("Firecrawl HTTP %d: %.200s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return raw, nil
}

// FetchFirecrawlSearch searches the web via Firecrawl v2 /v2/search and normalizes matching businesses.
func FetchFirecrawlSearch(ctx context.Context, client *http.Client, apiKey, apiURL string, q DiscoveryQuery) ([]DiscoveredBiz, error) {
	limit := q.Depth
	if limit <= 0 {
		limit = q.Limit
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	reqBody := map[string]any{
		"query":   q.Keyword(),
		"limit":   limit,
		"sources": []string{"web"},
	}
	if loc := strings.TrimSpace(q.Location); loc != "" {
		reqBody["location"] = loc
	}
	raw, err := firecrawlPost(ctx, client, apiKey, apiURL, "/v2/search", reqBody)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Success bool   `json:"success"`
		Error   string `json:"error"`
		Data    struct {
			Web []struct {
				URL   string `json:"url"`
				Title string `json:"title"`
			} `json:"web"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	if !parsed.Success && parsed.Error != "" {
		return nil, fmt.Errorf("Firecrawl search: %s", parsed.Error)
	}
	var out []DiscoveredBiz
	for i, r := range parsed.Data.Web {
		dom := NormalizeDomain(r.URL)
		if dom == "" {
			continue
		}
		rank := i + 1
		out = append(out, DiscoveredBiz{
			Name:      CleanBusinessTitle(r.Title, dom),
			Website:   r.URL,
			Domain:    dom,
			Location:  q.Location,
			Industry:  q.Term,
			Source:    "firecrawl",
			SourceURL: r.URL,
			SerpRank:  &rank,
		})
	}
	return out, nil
}

// ScrapeViaFirecrawl renders a URL via Firecrawl v2 /v2/scrape and returns HTML for profiling or people extraction.
func ScrapeViaFirecrawl(ctx context.Context, client *http.Client, apiKey, apiURL, targetURL string) (string, error) {
	if strings.TrimSpace(targetURL) == "" {
		return "", fmt.Errorf("target URL empty")
	}
	raw, err := firecrawlPost(ctx, client, apiKey, apiURL, "/v2/scrape", map[string]any{
		"url":     targetURL,
		"formats": []string{"rawHtml", "html"},
	})
	if err != nil {
		return "", err
	}
	var parsed struct {
		Success bool   `json:"success"`
		Error   string `json:"error"`
		Data    struct {
			RawHTML string `json:"rawHtml"`
			HTML    string `json:"html"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", err
	}
	if !parsed.Success && parsed.Error != "" {
		return "", fmt.Errorf("Firecrawl scrape: %s", parsed.Error)
	}
	if parsed.Data.RawHTML != "" {
		return parsed.Data.RawHTML, nil
	}
	if parsed.Data.HTML != "" {
		return parsed.Data.HTML, nil
	}
	return "", fmt.Errorf("empty HTML returned from Firecrawl")
}
