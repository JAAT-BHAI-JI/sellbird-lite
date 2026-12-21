// Package collectors implements free and paid discovery, website profiling, people extraction, and signal governance.
package collectors

import (
	"fmt"
	"strings"

	"sellbird/internal/state"
)

// CategoryOrder defines display order in dashboard/CLI.
var CategoryOrder = []string{"discovery", "profile", "people", "verification"}

// CategoryMeta provides human labels and descriptions for signal categories.
var CategoryMeta = map[string]map[string]string{
	"discovery": {
		"label": "Discovery: who exists",
		"blurb": "How Sellbird finds businesses at all, and how visible they are. This is the only stage that costs money.",
	},
	"profile": {
		"label": "Profile: what they are",
		"blurb": "Read from the pages a business already publishes. Free, no AI tokens, three HTTP requests per company.",
	},
	"people": {
		"label": "People: who decides",
		"blurb": "Named humans and whether they're the one who can say yes.",
	},
	"verification": {
		"label": "Contactability: can you reach them",
		"blurb": "Whether the address will actually deliver, and what to do when it won't.",
	},
}

// SignalCatalog is the governed signal vocabulary proposed to the operator.
var SignalCatalog = []state.SignalCode{
	{Code: "SERP_RANK", Label: "Search rank position", Description: "Where the business ranks organically for '<service> <city>'. Positions 11-30 are the sweet spot.", Category: "discovery", ValueType: "num", Collector: "discover", CostNote: "~$0.006 per search (paid SERP API)"},
	{Code: "IN_LOCAL_PACK", Label: "In Google local 3-pack", Description: "Holds one of the top 3 map slots above organic results.", Category: "discovery", ValueType: "num", Collector: "discover", CostNote: "included in organic rank search"},
	{Code: "MAPS_RANK", Label: "Google Maps rank position", Description: "Where the business appears in Google Maps for '<service> <city>'.", Category: "discovery", ValueType: "num", Collector: "discover", CostNote: "~$0.002 per Maps search"},
	{Code: "FOUND_IN_SERP", Label: "Discovered via search", Description: "Appeared in a target-market search.", Category: "discovery", ValueType: "text", Collector: "discover", CostNote: "included in search"},
	{Code: "NO_WEBSITE", Label: "No website at all", Description: "Business has a listing and phone number but no website.", Category: "discovery", ValueType: "bool", Collector: "discover", CostNote: "included in listing lookup"},
	{Code: "UNCLAIMED_LISTING", Label: "Unclaimed Google listing", Description: "Google Business Profile is unclaimed.", Category: "discovery", ValueType: "bool", Collector: "discover", CostNote: "included in listing lookup"},
	{Code: "REVIEW_RATING", Label: "Review rating", Description: "Average star rating.", Category: "discovery", ValueType: "num", Collector: "discover", CostNote: "included in listing lookup"},
	{Code: "REVIEW_COUNT", Label: "Number of reviews", Description: "Total customer reviews.", Category: "discovery", ValueType: "num", Collector: "discover", CostNote: "included in listing lookup"},

	{Code: "INCUMBENT_AGENCY", Label: "Has a marketing/web agency", Description: "Agency credited in footer ('Website by X').", Category: "profile", ValueType: "text", Collector: "profile", CostNote: "free (homepage HTML)", ConfidenceFloor: 0.75},
	{Code: "RUNNING_GOOGLE_ADS", Label: "Running Google Ads", Description: "Google Ads tag detected on the site.", Category: "profile", ValueType: "bool", Collector: "profile", CostNote: "free (homepage HTML)"},
	{Code: "RUNNING_META_ADS", Label: "Running Meta/Facebook Ads", Description: "Meta Pixel detected on the site.", Category: "profile", ValueType: "bool", Collector: "profile", CostNote: "free (homepage HTML)"},
	{Code: "TECH_STACK", Label: "Website platform / tools", Description: "Platform and widgets (WordPress, Shopify, HubSpot, Calendly, etc.).", Category: "profile", ValueType: "text", Collector: "profile", CostNote: "free (homepage HTML)"},
	{Code: "NO_SCHEMA_MARKUP", Label: "Missing structured data", Description: "No JSON-LD schema markup found.", Category: "profile", ValueType: "bool", Collector: "profile", CostNote: "free (homepage HTML)"},
	{Code: "NO_ONLINE_BOOKING", Label: "No online booking/scheduling", Description: "No booking or scheduling widget detected.", Category: "profile", ValueType: "bool", Collector: "profile", CostNote: "free (homepage HTML)"},
	{Code: "SITE_PAGE_COUNT", Label: "Site size", Description: "Page count from sitemap.xml.", Category: "profile", ValueType: "num", Collector: "profile", CostNote: "free (sitemap.xml)"},
	{Code: "BLOG_STALE", Label: "Content gone stale", Description: "Days since latest sitemap content update.", Category: "profile", ValueType: "num", Collector: "profile", CostNote: "free (sitemap.xml)"},
	{Code: "BLOCKS_AI_CRAWLERS", Label: "Blocks AI crawlers", Description: "robots.txt blocks GPTBot/ClaudeBot/etc.", Category: "profile", ValueType: "bool", Collector: "profile", CostNote: "free (robots.txt)"},
	{Code: "YC_BACKED", Label: "Backed by Y Combinator", Description: "Site mentions Y Combinator backing or batch.", Category: "profile", ValueType: "bool", Collector: "profile", CostNote: "free (homepage HTML)"},
	{Code: "ACCELERATOR", Label: "Went through an accelerator", Description: "Site mentions Techstars, Antler, 500 Global, etc.", Category: "profile", ValueType: "text", Collector: "profile", CostNote: "free (homepage HTML)"},
	{Code: "RECENT_FUNDING", Label: "Recently raised funding", Description: "Site announces a recent funding round.", Category: "profile", ValueType: "text", Collector: "profile", CostNote: "free (homepage HTML)"},
	{Code: "HIRING_ROLE", Label: "Hiring for target role", Description: "Careers page or ATS board lists an open role matching ICP.", Category: "profile", ValueType: "text", Collector: "profile", CostNote: "free (careers/ATS HTML)"},

	{Code: "DECISION_MAKER_FOUND", Label: "Named decision-maker found", Description: "Owner, founder, or executive identified on site.", Category: "people", ValueType: "text", Collector: "people", CostNote: "free (team/about HTML)"},
	{Code: "COMPANY_INBOX_ONLY", Label: "General company inbox only", Description: "Only a role address (info@, office@) was published.", Category: "people", ValueType: "text", Collector: "people", CostNote: "free (site HTML)"},

	{Code: "EMAIL_VERIFIED", Label: "Verified email address", Description: "Address confirmed deliverable by verifier or SMTP.", Category: "verification", ValueType: "bool", Collector: "verification", CostNote: "verifier free tier / API"},
	{Code: "EMAIL_CATCH_ALL", Label: "Catch-all domain", Description: "Domain accepts all addresses (risky).", Category: "verification", ValueType: "bool", Collector: "verification", CostNote: "verifier free tier / API"},
}

// SeedSignals ensures all built-in signal definitions exist in signal_codes.
func SeedSignals(store *state.Store) error {
	return store.SeedSignalCatalog(SignalCatalog)
}

// ConfirmFreeSignals confirms all zero-cost signals (profile + people + free discovery) if none are confirmed yet.
func ConfirmFreeSignals(store *state.Store) error {
	if err := SeedSignals(store); err != nil {
		return err
	}
	codes, err := store.ListSignalCodes()
	if err != nil {
		return err
	}
	for _, sc := range codes {
		if sc.Collector == "profile" || sc.Collector == "people" || sc.Code == "FOUND_IN_SERP" || sc.Code == "NO_WEBSITE" || sc.Code == "EMAIL_VERIFIED" {
			_ = store.SetSignalStatus(sc.Code, "confirmed")
		}
	}
	return nil
}

// QueryCohort filters companies matching a slice of signal codes and optional text filter.
func QueryCohort(store *state.Store, codes []string, search string, limit int) ([]map[string]any, error) {
	if limit <= 0 {
		limit = 200
	}
	var where []string
	var args []any
	for _, c := range codes {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		where = append(where, "EXISTS (SELECT 1 FROM observations o WHERE o.company_id = c.id AND o.signal_code = ? AND (o.value_num IS NULL OR o.value_num != 0))")
		args = append(args, c)
	}
	if strings.TrimSpace(search) != "" {
		like := "%" + strings.TrimSpace(search) + "%"
		where = append(where, "(LOWER(c.name) LIKE LOWER(?) OR LOWER(c.domain) LIKE LOWER(?) OR LOWER(c.location) LIKE LOWER(?))")
		args = append(args, like, like, like)
	}
	q := "SELECT c.id, c.name, c.domain, c.website, c.industry, c.location, c.phone, c.tech_stack_json, c.signals_json FROM companies c"
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += fmt.Sprintf(" ORDER BY c.updated_at DESC LIMIT %d", limit)
	rows, err := store.DB().Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var id, name, dom, web, ind, loc, ph, ts, sig string
		if err := rows.Scan(&id, &name, &dom, &web, &ind, &loc, &ph, &ts, &sig); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{
			"id":       id,
			"name":     name,
			"domain":   dom,
			"website":  web,
			"industry": ind,
			"location": loc,
			"phone":    ph,
		})
	}
	return out, rows.Err()
}
