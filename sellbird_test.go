package main

import (
	"embed"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sellbird/internal/brain"
	"sellbird/internal/collectors"
	"sellbird/internal/config"
	"sellbird/internal/dashboard"
	"sellbird/internal/gate"
	"sellbird/internal/mail"
	"sellbird/internal/state"
	"sellbird/internal/verify"
)

func TestMigrationsAndPersistence(t *testing.T) {
	dir := t.TempDir()
	store, err := state.Open(filepath.Join(dir, "sellbird.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	if err := collectors.ConfirmFreeSignals(store); err != nil {
		t.Fatalf("seed signals: %v", err)
	}
	cid, isNew, err := store.UpsertCompany(state.Company{
		Name: "Acme Plumbing", Domain: "acmeplumbing.example", Website: "https://acmeplumbing.example",
	})
	if err != nil || !isNew || cid == "" {
		t.Fatalf("upsert company: id=%q new=%v err=%v", cid, isNew, err)
	}

	pid, pNew, err := store.UpsertProspect(state.Prospect{
		CompanyID: cid, FirstName: "Jane", LastName: "Doe", Email: "jane@acmeplumbing.example",
		EmailStatus: "verified", EmailVerified: true, Title: "Owner", Company: "Acme Plumbing", Score: 88,
	})
	if err != nil || !pNew || pid == "" {
		t.Fatalf("upsert prospect: id=%q new=%v err=%v", pid, pNew, err)
	}

	oid, ok, err := store.StageOutboxItem(state.OutboxItem{
		CampaignID: "c1", ProspectID: pid, Step: 1, Kind: "sequence",
		ToEmail: "jane@acmeplumbing.example", Subject: "quick note", Body: "Hi Jane,\n\nSaw your site.",
	})
	if err != nil || !ok || oid == "" {
		t.Fatalf("stage outbox: %v", err)
	}
	// Double-send guard
	_, ok2, _ := store.StageOutboxItem(state.OutboxItem{
		CampaignID: "c1", ProspectID: pid, Step: 1, Kind: "sequence",
		ToEmail: "jane@acmeplumbing.example", Subject: "dup", Body: "dup",
	})
	if ok2 {
		t.Fatalf("expected duplicate outbox stage to be ignored")
	}
}

func TestGateAndDoNotContact(t *testing.T) {
	dnc := []string{"competitor.example", "jane@acme.example"}
	if m := gate.DoNotContactMatch("sales@mail.competitor.example", dnc); m == "" {
		t.Fatalf("expected subdomain DNC match")
	}
	if m := gate.DoNotContactMatch("sales@notcompetitor.example", dnc); m != "" {
		t.Fatalf("unexpected DNC match on %s", m)
	}
	res := gate.PreSendCheck("jane@acme.example", "hello", "Hi {{first_name}}", "jane@acme.example", "verified", false, "sequence", "", dnc)
	if res.OK || len(res.Reasons) < 2 {
		t.Fatalf("expected gate failure for DNC + merge tag, got %+v", res)
	}
	okRes := gate.PreSendCheck("ok@example.com", "website question", "Hi Bob, noticed no booking link on your site.", "ok@example.com", "verified", false, "sequence", "", dnc)
	if !okRes.OK {
		t.Fatalf("expected gate pass, got %v", okRes.Reasons)
	}
	if probs := gate.StyleProblems("Re: hello", "Hi Bob - here is a list:\n- item 1\nWant a call? Or a demo?", 50); len(probs) < 3 {
		t.Fatalf("expected style violations (Re:, dash, bullet, multi-question), got %v", probs)
	}
}

func TestVerifyAndBrainHelpers(t *testing.T) {
	if p := verify.InferPattern("j.doe@acme.com", "Jane", "Doe"); p != "{fi}.{l}" {
		t.Fatalf("expected {fi}.{l}, got %q", p)
	}
	if got := verify.BuildEmail("{f}.{l}", "Jane", "Doe", "acme.com"); got != "jane.doe@acme.com" {
		t.Fatalf("unexpected built email: %q", got)
	}
	if mx := verify.ClassifyMX("aspmx.l.google.com"); mx != "google" {
		t.Fatalf("expected google mx, got %q", mx)
	}
	jsonOut := brain.ExtractJSON("```json\n{\"intent\":\"interested\",\"reply\":\"Yes\"}\n```")
	if jsonOut != `{"intent":"interested","reply":"Yes"}` {
		t.Fatalf("unexpected extracted json: %q", jsonOut)
	}
	w := config.WarmupConfig{StartDate: time.Now().AddDate(0, 0, -16).Format("2006-01-02"), MinDays: 14, StartSends: 5, DailyIncrease: 3}
	if capToday := w.DailyCap(50, time.Now()); capToday != 11 {
		t.Fatalf("expected warmup cap 11, got %d", capToday)
	}
	zCfg := config.DefaultConfig()
	zCfg.Channels.Email.Provider = "Zoho Mail"
	zEnv := config.EnvConfig{SMTPHost: "smtp.zoho.in", SMTPPort: 587, SMTPUsername: "hello@example.com", SMTPPassword: "app-pw"}
	prov := mail.GetProvider(t.TempDir(), zCfg, zEnv)
	if prov == nil || !prov.IsConfigured() {
		t.Fatalf("expected zoho mail provider to map to configured SMTP provider")
	}
	if sp, ok := prov.(*mail.SMTPProvider); !ok || sp.IMAPHost != "imap.zoho.in" {
		t.Fatalf("expected derived imap.zoho.in, got %+v", prov)
	}
	zEnvOff := zEnv
	zEnvOff.IMAPHost = "off"
	provOff := mail.GetProvider(t.TempDir(), zCfg, zEnvOff)
	if sp, ok := provOff.(*mail.SMTPProvider); !ok || sp.IMAPHost != "" {
		t.Fatalf("expected empty IMAPHost when IMAP_HOST=off, got %+v", provOff)
	}
	if msgs, err := provOff.FetchReplies(t.Context()); err != nil || len(msgs) != 0 {
		t.Fatalf("expected no error and 0 replies when IMAP_HOST=off, got msgs=%d err=%v", len(msgs), err)
	}
}

func TestDashboardAuthAndEndpoints(t *testing.T) {
	dir := t.TempDir()
	store, err := state.Open(filepath.Join(dir, "sellbird.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	tokens, err := dashboard.EnsureTokens(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv := &dashboard.Server{
		Home: dir, Store: store, Brain: brain.New(store, config.BrainConfig{Provider: "pi"}, config.EnvConfig{}),
		Tokens: tokens, Embedded: embed.FS{},
	}
	h := srv.Handler()

	// Unauthenticated /api/today must fail
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:5555/api/today", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}

	// Authenticated /api/today and /api/signals must succeed
	for _, ep := range []string{"/api/today", "/api/signals", "/api/outbox", "/api/live-status", "/api/stats", "/api/setup-status"} {
		req2 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:5555"+ep, nil)
		req2.Header.Set("Authorization", "Bearer "+tokens.UserToken)
		rec2 := httptest.NewRecorder()
		h.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusOK {
			t.Fatalf("%s expected 200, got %d: %s", ep, rec2.Code, rec2.Body.String())
		}
	}
}

func TestFirecrawlCollectorsAndCredentials(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fc-test-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v2/search":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data": map[string]any{
					"web": []map[string]any{
						{"url": "https://nordicalloys.example/products", "title": "Nordic Alloys | Stainless Pipe"},
					},
				},
			})
		case "/v2/scrape":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data": map[string]any{
					"rawHtml": "<html><body><h1>Nordic Alloys</h1><a href='mailto:qa@nordicalloys.example'>qa</a></body></html>",
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfgDir := t.TempDir()
	fcDir := filepath.Join(cfgDir, "firecrawl-cli")
	if err := os.MkdirAll(fcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fcDir, "credentials.json"), []byte(`{"apiKey":"fc-test-key","apiUrl":"`+srv.URL+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", cfgDir)
	t.Setenv("FIRECRAWL_API_KEY", "")
	t.Setenv("FIRECRAWL_API_URL", "")

	env := config.LoadEnv(t.TempDir())
	if env.FirecrawlAPIKey != "fc-test-key" || env.FirecrawlAPIURL != srv.URL {
		t.Fatalf("unexpected auto-loaded Firecrawl env: %+v", env)
	}
	found, err := collectors.FetchFirecrawlSearch(t.Context(), srv.Client(), env.FirecrawlAPIKey, env.FirecrawlAPIURL, collectors.DiscoveryQuery{
		Term: "stainless pipe", Location: "Germany", Depth: 10,
	})
	if err != nil || len(found) != 1 || found[0].Domain != "nordicalloys.example" || found[0].Source != "firecrawl" {
		t.Fatalf("unexpected Firecrawl search results: %+v err=%v", found, err)
	}
	htmlOut, err := collectors.ScrapeViaFirecrawl(t.Context(), srv.Client(), env.FirecrawlAPIKey, env.FirecrawlAPIURL, "https://nordicalloys.example")
	if err != nil || !strings.Contains(htmlOut, "qa@nordicalloys.example") {
		t.Fatalf("unexpected Firecrawl scrape output: %q err=%v", htmlOut, err)
	}
}
