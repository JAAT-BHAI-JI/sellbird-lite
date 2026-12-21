package dashboard

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"sellbird/internal/brain"
	"sellbird/internal/collectors"
	"sellbird/internal/config"
	"sellbird/internal/loop"
	"sellbird/internal/state"
)

// Server hosts Sellbird'\''s embedded web UI and full JSON API.
type Server struct {
	Home     string
	Store    *state.Store
	Brain    *brain.Brain
	Tokens   AuthTokens
	Embedded embed.FS

	mu         sync.Mutex
	loopCancel context.CancelFunc
	loopActive bool
}

// Handler builds the authenticated HTTP mux.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// Static shell & assets from embedded web/
	webFS, err := fs.Sub(s.Embedded, "web")
	if err == nil {
		staticSrv := http.StripPrefix("/static/", http.FileServer(http.FS(webFS)))
		mux.Handle("GET /static/", staticSrv)
		mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/" {
				http.NotFound(w, r)
				return
			}
			b, err := fs.ReadFile(webFS, "index.html")
			if err != nil {
				http.Error(w, "missing index.html", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(b)
		})
	}

	mux.HandleFunc("GET /api/instance", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"instance": s.Tokens.InstanceID})
	})
	mux.HandleFunc("GET /api/setup-status", s.handleSetupStatus)
	mux.HandleFunc("GET /api/suite", s.handleSuite)
	mux.HandleFunc("GET /api/today", s.handleToday)
	mux.HandleFunc("GET /api/live-status", s.handleLiveStatus)
	mux.HandleFunc("GET /api/stats", s.handleStats)
	mux.HandleFunc("GET /api/usage", s.handleUsage)
	mux.HandleFunc("GET /api/numbers", s.handleNumbers)
	mux.HandleFunc("GET /api/trend", s.handleTrend)
	mux.HandleFunc("GET /api/settings", s.handleGetSettings)
	mux.HandleFunc("POST /api/settings/env", s.handleSaveEnv)
	mux.HandleFunc("GET /api/company", s.handleGetCompanyConfig)
	mux.HandleFunc("POST /api/company", s.handleSaveCompanyConfig)
	mux.HandleFunc("GET /api/offer", s.handleGetOffer)
	mux.HandleFunc("POST /api/offer", s.handleSaveOffer)

	mux.HandleFunc("GET /api/outbox", s.handleGetOutbox)
	mux.HandleFunc("POST /api/outbox/approve-all", s.handleApproveAll)
	mux.HandleFunc("POST /api/outbox/{id}/approve", s.handleApproveOne)
	mux.HandleFunc("POST /api/outbox/{id}/edit", s.handleEditOutbox)
	mux.HandleFunc("POST /api/outbox/{id}/reject", s.handleRejectOutbox)
	mux.HandleFunc("GET /api/sending-mode", s.handleGetSendingMode)
	mux.HandleFunc("POST /api/sending-mode", s.handleSetSendingMode)
	mux.HandleFunc("POST /api/sending/{action}", s.handleSendingToggle)

	mux.HandleFunc("GET /api/signals", s.handleGetSignals)
	mux.HandleFunc("POST /api/signals/status", s.handleSetSignalStatus)
	mux.HandleFunc("POST /api/cohort", s.handleCohort)
	mux.HandleFunc("GET /api/cohort.csv", s.handleCohortCSV)

	mux.HandleFunc("GET /api/discover/providers", s.handleDiscoverProviders)
	mux.HandleFunc("POST /api/discover/estimate", s.handleDiscoverEstimate)
	mux.HandleFunc("POST /api/discover/run", s.handleDiscoverRun)
	mux.HandleFunc("POST /api/discover/stop", s.handleDiscoverStop)
	mux.HandleFunc("POST /api/profile/run", s.handleProfileRun)
	mux.HandleFunc("GET /api/runs", s.handleRuns)

	mux.HandleFunc("GET /api/companies", s.handleCompanies)
	mux.HandleFunc("GET /api/companies/{id}/profile", s.handleCompanyProfile)
	mux.HandleFunc("GET /api/export/companies.csv", s.handleExportCompaniesCSV)
	mux.HandleFunc("GET /api/prospects", s.handleProspects)
	mux.HandleFunc("GET /api/prospects/{id}", s.handleGetProspect)
	mux.HandleFunc("POST /api/prospects/{id}/deal", s.handleSetDeal)
	mux.HandleFunc("POST /api/prospects/{id}/stage", s.handleSetStage)
	mux.HandleFunc("POST /api/prospects/{id}/meeting", s.handleBookMeeting)
	mux.HandleFunc("GET /api/export/prospects.csv", s.handleExportProspectsCSV)
	mux.HandleFunc("GET /api/pipeline", s.handlePipeline)
	mux.HandleFunc("GET /api/campaigns", s.handleCampaigns)
	mux.HandleFunc("GET /api/conversations", s.handleConversations)
	mux.HandleFunc("POST /api/conversations/{id}/status", s.handleConversationStatus)
	mux.HandleFunc("GET /api/calendar", s.handleCalendar)
	mux.HandleFunc("GET /api/activity", s.handleActivity)

	mux.HandleFunc("GET /api/inboxes", s.handleGetInboxes)
	mux.HandleFunc("POST /api/inboxes/main/connect", s.handleConnectMainInbox)
	mux.HandleFunc("GET /api/suppressions", s.handleGetSuppressions)
	mux.HandleFunc("POST /api/suppressions", s.handleAddSuppression)
	mux.HandleFunc("POST /api/suppressions/{id}/remove", s.handleRemoveSuppression)
	mux.HandleFunc("GET /api/leads", s.handleGetLeads)
	mux.HandleFunc("POST /api/leads", s.handleAddLead)
	mux.HandleFunc("GET /api/mentions", s.handleGetMentions)
	mux.HandleFunc("POST /api/mentions/watches", s.handleAddWatch)
	mux.HandleFunc("POST /api/mentions/check", s.handleCheckMentions)
	mux.HandleFunc("GET /api/social", s.handleGetSocial)
	mux.HandleFunc("POST /api/social/posts", s.handleAddSocialPost)
	mux.HandleFunc("GET /api/texting", s.handleGetTexting)
	mux.HandleFunc("GET /api/events", s.handleGetEvents)

	mux.HandleFunc("GET /api/sellbird/status", s.handleLoopStatus)
	mux.HandleFunc("POST /api/sellbird/start", s.handleLoopStart)
	mux.HandleFunc("POST /api/sellbird/stop", s.handleLoopStop)
	mux.HandleFunc("GET /api/sellbird/logs", s.handleLoopLogs)
	mux.HandleFunc("GET /api/recommended", s.handleRecommended)
	mux.HandleFunc("GET /api/rename-notice", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"show": false})
	})

	return Guard(s.Tokens, mux)
}

func (s *Server) cfgAndEnv() (config.SellbirdConfig, config.EnvConfig) {
	cfg, err := config.LoadConfig(s.Home)
	if err != nil {
		cfg = config.DefaultConfig()
	}
	return cfg, config.LoadEnv(s.Home)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func readJSON(r *http.Request, dst any) error {
	return json.NewDecoder(r.Body).Decode(dst)
}

func (s *Server) handleSetupStatus(w http.ResponseWriter, r *http.Request) {
	cfg, env := s.cfgAndEnv()
	prov := strings.ToLower(strings.TrimSpace(cfg.Channels.Email.Provider))
	provDone := false
	switch prov {
	case "smtp", "zoho", "zoho mail", "zohomail":
		provDone = env.SMTPHost != "" && env.SMTPUsername != "" && env.SMTPPassword != ""
	case "gmail":
		_, err := os.Stat(filepath.Join(s.Home, "data", "gmail_token.json"))
		provDone = env.GmailClientID != "" && env.GmailClientSecret != "" && err == nil
	case "microsoft":
		_, err := os.Stat(filepath.Join(s.Home, "data", "m365_token.json"))
		provDone = env.M365ClientID != "" && err == nil
	case "instantly":
		provDone = env.InstantlyAPIKey != ""
	}
	verifierSet := env.ReoonAPIKey != "" || env.ZeroBounceAPIKey != "" || env.HunterAPIKey != ""
	cfgValid := cfg.Persona.Company != "" && cfg.Persona.Company != "Your Company" && cfg.Product.Name != "" && cfg.Product.Name != "Your Product"
	_, envErr := os.Stat(filepath.Join(s.Home, ".env"))
	_, pkErr := os.Stat(filepath.Join(s.Home, "skills", "product_knowledge.md"))
	confirmed, _ := s.Store.ConfirmedSignalCodes()

	checks := []map[string]any{
		{"id": "venv", "label": "Install Sellbird", "done": true, "required": true},
		{"id": "env_file", "label": "Add your keys", "done": envErr == nil, "required": true},
		{"id": "email_provider", "label": "Connect your email", "done": provDone, "required": true},
		{"id": "verifier", "label": "Add a key for checking addresses", "done": verifierSet, "required": true},
		{"id": "config", "label": "Tell Sellbird about your company", "done": cfgValid, "required": true},
		{"id": "product_trained", "label": "Teach Sellbird your product", "done": pkErr == nil, "required": true},
		{"id": "signals", "label": "Choose who to look for", "done": len(confirmed) > 0, "required": false, "shown": true, "confirmed": len(confirmed)},
	}
	reqTotal, reqDone := 0, 0
	for _, c := range checks {
		if c["required"] == true {
			reqTotal++
			if c["done"] == true {
				reqDone++
			}
		}
	}
	pct := 0
	if reqTotal > 0 {
		pct = (reqDone * 100) / reqTotal
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"checks":         checks,
		"completed":      reqDone,
		"total_required": reqTotal,
		"percent":        pct,
	})
}

func (s *Server) handleToday(w http.ResponseWriter, r *http.Request) {
	_ = collectors.SeedSignals(s.Store)
	cfg, _ := s.cfgAndEnv()
	codes, _ := s.Store.ListSignalCodes()
	var proposed, confirmed int
	for _, c := range codes {
		if c.Status == "proposed" {
			proposed++
		} else if c.Status == "confirmed" {
			confirmed++
		}
	}
	pending, _ := s.Store.GetOutbox("pending_review", 200)
	approved, _ := s.Store.GetOutbox("approved", 200)
	paused, _ := s.Store.GetSetting("sending_paused")
	sum, _ := s.Store.GetStateSummary(cfg.Channels.Email.SendToRisky, cfg.Channels.Email.MinWriteScore)
	unprof, _ := s.Store.CountCompaniesNeedingProfile(90)
	var nComp, needsHuman int
	_ = s.Store.DB().QueryRow("SELECT COUNT(*) FROM companies").Scan(&nComp)
	_ = s.Store.DB().QueryRow("SELECT COUNT(*) FROM conversations WHERE status = 'needs_human'").Scan(&needsHuman)

	var items []map[string]any
	if paused != "" {
		items = append(items, map[string]any{
			"key": "paused", "tone": "bad", "title": "Sending is paused",
			"detail": paused, "action": "Review and resume", "tab": "outbox",
		})
	}
	if len(pending) > 0 {
		items = append(items, map[string]any{
			"key": "outbox", "tone": "warn",
			"title":  fmt.Sprintf("%d email(s) waiting for approval", len(pending)),
			"detail": "Nothing sends until you approve it.",
			"action": "Open the decisions desk", "tab": "outbox",
		})
	}
	if needsHuman > 0 {
		items = append(items, map[string]any{
			"key": "needs-human", "tone": "bad",
			"title":  fmt.Sprintf("%d conversation(s) need you", needsHuman),
			"detail": "Sellbird escalated these replies for human review.",
			"action": "Read them", "tab": "conversations",
		})
	}
	if proposed > 0 {
		items = append(items, map[string]any{
			"key": "signals", "tone": "warn",
			"title":  fmt.Sprintf("%d signal(s) waiting for confirmation", proposed),
			"detail": "Confirm which signals define a good prospect.",
			"action": "Review signals", "tab": "signals",
		})
	}
	if unprof > 0 {
		items = append(items, map[string]any{
			"key": "profile", "tone": "good",
			"title":  fmt.Sprintf("%d companies not looked at yet", unprof),
			"detail": "Reading their websites is free and gives Sellbird concrete talking points.",
			"action": "Read their sites", "tab": "discover",
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": items,
		"stats": map[string]any{
			"companies":          nComp,
			"outbox_pending":     len(pending),
			"outbox_approved":    len(approved),
			"open_conversations": sum.OpenConversations,
			"needs_human":        needsHuman,
			"signals_confirmed":  confirmed,
			"signals_proposed":   proposed,
			"email_provider":     cfg.Channels.Email.Provider,
			"unprofiled":         unprof,
		},
	})
}

func (s *Server) handleLiveStatus(w http.ResponseWriter, r *http.Request) {
	var companies, withSite, profiled, checked, withEmail, verified, risky, invalid, drafted, sent, replies int
	_ = s.Store.DB().QueryRow("SELECT COUNT(*) FROM companies").Scan(&companies)
	_ = s.Store.DB().QueryRow("SELECT COUNT(*) FROM companies WHERE COALESCE(domain,'') != ''").Scan(&withSite)
	_ = s.Store.DB().QueryRow("SELECT COUNT(*) FROM companies WHERE COALESCE(domain,'') != '' AND profile_checked_at IS NOT NULL").Scan(&profiled)
	_ = s.Store.DB().QueryRow("SELECT COUNT(*) FROM companies WHERE COALESCE(domain,'') != '' AND prospects_checked_at IS NOT NULL").Scan(&checked)
	_ = s.Store.DB().QueryRow("SELECT COUNT(*) FROM prospects WHERE email != ''").Scan(&withEmail)
	_ = s.Store.DB().QueryRow("SELECT COUNT(*) FROM prospects WHERE email_status = 'verified'").Scan(&verified)
	_ = s.Store.DB().QueryRow("SELECT COUNT(*) FROM prospects WHERE email_status = 'risky'").Scan(&risky)
	_ = s.Store.DB().QueryRow("SELECT COUNT(*) FROM prospects WHERE email_status = 'invalid'").Scan(&invalid)
	_ = s.Store.DB().QueryRow("SELECT COUNT(*) FROM campaigns").Scan(&drafted)
	_ = s.Store.DB().QueryRow("SELECT COUNT(*) FROM outbox WHERE status = 'sent'").Scan(&sent)
	_ = s.Store.DB().QueryRow("SELECT COUNT(*) FROM conversations").Scan(&replies)
	step := func(label string, done, total int, stateStr, detail string) map[string]any {
		return map[string]any{"label": label, "done": done, "total": total, "state": stateStr, "detail": detail}
	}
	steps := []map[string]any{
		step("Find businesses", companies, 0, "done", fmt.Sprintf("%d businesses found", companies)),
		step("Read their websites", profiled, withSite, "partial", fmt.Sprintf("%d of %d read", profiled, withSite)),
		step("Find emails", checked, profiled, "partial", fmt.Sprintf("%d of %d checked · %d emails found", checked, profiled, withEmail)),
		step("Check emails are real", verified+risky+invalid, withEmail, "partial", fmt.Sprintf("%d verified · %d risky", verified, risky)),
		step("Write first emails", drafted, verified, "partial", fmt.Sprintf("%d campaigns drafted", drafted)),
		step("Sent", sent, drafted, "partial", fmt.Sprintf("%d sent", sent)),
		step("Replies", replies, 0, "waiting", fmt.Sprintf("%d replies", replies)),
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"steps":   steps,
		"next_up": "Ready.",
	})
}

func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	pCounts, _ := s.Store.CountProspectsByStatus()
	total := 0
	for _, n := range pCounts {
		total += n
	}
	var callsToday int
	_ = s.Store.DB().QueryRow("SELECT COALESCE(claude_calls,0) FROM usage_log WHERE date = ?", time.Now().Format("2006-01-02")).Scan(&callsToday)
	writeJSON(w, http.StatusOK, map[string]any{
		"prospects":          map[string]any{"total": total, "by_status": pCounts},
		"claude_calls_today": callsToday,
		"brain_provider":     s.Brain.ResolvedProvider(),
	})
}

func (s *Server) handleUsage(w http.ResponseWriter, r *http.Request) {
	var calls, inTok, outTok int
	var cost float64
	_ = s.Store.DB().QueryRow("SELECT COUNT(*), COALESCE(SUM(input_tokens),0), COALESCE(SUM(output_tokens),0), COALESCE(SUM(cost_usd),0) FROM usage_events").Scan(&calls, &inTok, &outTok, &cost)
	writeJSON(w, http.StatusOK, map[string]any{
		"provider": s.Brain.ResolvedProvider(),
		"totals": map[string]any{
			"all_time": map[string]any{
				"calls": calls, "input_tokens": inTok, "output_tokens": outTok, "cost_usd": cost,
			},
		},
	})
}

func (s *Server) handleNumbers(w http.ResponseWriter, r *http.Request) {
	var found, emailed, replied, meeting int
	_ = s.Store.DB().QueryRow("SELECT COUNT(*) FROM prospects").Scan(&found)
	_ = s.Store.DB().QueryRow("SELECT COUNT(DISTINCT prospect_id) FROM outbox WHERE status='sent'").Scan(&emailed)
	_ = s.Store.DB().QueryRow("SELECT COUNT(DISTINCT prospect_id) FROM conversations").Scan(&replied)
	_ = s.Store.DB().QueryRow("SELECT COUNT(*) FROM meetings WHERE status='booked'").Scan(&meeting)
	writeJSON(w, http.StatusOK, map[string]any{
		"days":   []string{time.Now().Format("2006-01-02")},
		"series": map[string]any{},
		"funnel": []map[string]any{
			{"key": "found", "label": "Found", "n": found},
			{"key": "emailed", "label": "Emailed", "n": emailed},
			{"key": "replied", "label": "Replied", "n": replied},
			{"key": "meeting", "label": "Meeting", "n": meeting},
		},
		"by_campaign": []any{},
		"by_inbox":    []any{},
		"campaigns":   []any{},
	})
}

func (s *Server) handleTrend(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"days": []string{}, "series": map[string]any{}})
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	cfg, env := s.cfgAndEnv()
	_, gTok := os.Stat(filepath.Join(s.Home, "data", "gmail_token.json"))
	_, mTok := os.Stat(filepath.Join(s.Home, "data", "m365_token.json"))
	writeJSON(w, http.StatusOK, map[string]any{
		"provider":              cfg.Channels.Email.Provider,
		"instantly_api_key_set": env.InstantlyAPIKey != "",
		"gmail_client_id":       env.GmailClientID,
		"gmail_client_secret_set": env.GmailClientSecret != "",
		"gmail_authorized":      gTok == nil,
		"smtp_host":             env.SMTPHost,
		"smtp_port":             fmt.Sprintf("%d", env.SMTPPort),
		"smtp_username":         env.SMTPUsername,
		"smtp_password_set":     env.SMTPPassword != "",
		"imap_host":             env.IMAPHost,
		"imap_port":             fmt.Sprintf("%d", env.IMAPPort),
		"imap_username":         env.IMAPUsername,
		"imap_password_set":     env.IMAPPassword != "",
		"m365_client_id":        env.M365ClientID,
		"m365_tenant_id":        env.M365TenantID,
		"m365_authorized":       mTok == nil,
		"reoon_api_key_set":     env.ReoonAPIKey != "",
		"zerobounce_api_key_set": env.ZeroBounceAPIKey != "",
		"hunter_api_key_set":    env.HunterAPIKey != "",
		"brain_provider":        s.Brain.ResolvedProvider(),
		"obscura_cdp_set":       env.ObscuraCDPURL != "",
	})
}

func (s *Server) handleSaveEnv(w http.ResponseWriter, r *http.Request) {
	var body map[string]string
	if err := readJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := config.SaveEnvUpdates(s.Home, body); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleGetCompanyConfig(w http.ResponseWriter, r *http.Request) {
	cfg, _ := s.cfgAndEnv()
	writeJSON(w, http.StatusOK, cfg)
}

func (s *Server) handleSaveCompanyConfig(w http.ResponseWriter, r *http.Request) {
	cfg, _ := s.cfgAndEnv()
	if err := readJSON(r, &cfg); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := config.SaveConfig(filepath.Join(s.Home, "sellbird.local.yaml"), cfg); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleGetOffer(w http.ResponseWriter, r *http.Request) {
	cfg, _ := s.cfgAndEnv()
	writeJSON(w, http.StatusOK, cfg.Product.Offer)
}

func (s *Server) handleSaveOffer(w http.ResponseWriter, r *http.Request) {
	cfg, _ := s.cfgAndEnv()
	if err := readJSON(r, &cfg.Product.Offer); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	_ = config.SaveConfig(filepath.Join(s.Home, "sellbird.local.yaml"), cfg)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleLoopStatus(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	active := s.loopActive
	s.mu.Unlock()
	if !active && loop.ReadRunningPID(s.Home) > 0 {
		active = true
	}
	writeJSON(w, http.StatusOK, map[string]any{"running": active})
}

func (s *Server) handleLoopStart(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loopActive {
		writeJSON(w, http.StatusOK, map[string]any{"running": true})
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.loopCancel = cancel
	s.loopActive = true
	go func() {
		defer func() {
			s.mu.Lock()
			s.loopActive = false
			s.mu.Unlock()
		}()
		_ = loop.RunForever(ctx, s.Home, s.Store, s.Brain, s.Embedded)
	}()
	writeJSON(w, http.StatusOK, map[string]any{"running": true})
}

func (s *Server) handleLoopStop(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	if s.loopCancel != nil {
		s.loopCancel()
		s.loopCancel = nil
	}
	s.loopActive = false
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"running": false})
}

func (s *Server) handleLoopLogs(w http.ResponseWriter, r *http.Request) {
	acts, _ := s.Store.ListActions(40)
	writeJSON(w, http.StatusOK, map[string]any{"logs": acts})
}

func (s *Server) handleRecommended(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"verify":     map[string]string{"name": "Reoon", "note": "600 free/mo"},
		"businesses": map[string]string{"name": "OpenStreetMap / DataForSEO", "note": "Free local listings via Overpass"},
		"warmup":     map[string]string{"name": "TrulyInbox", "url": "https://trulyinbox.com/?via=sellbird"},
	})
}

func (s *Server) handleSuite(w http.ResponseWriter, r *http.Request) {
	cfg, _ := s.cfgAndEnv()
	writeJSON(w, http.StatusOK, map[string]any{
		"email":    map[string]any{"state": boolState(cfg.Channels.Email.Enabled)},
		"texting":  map[string]any{"state": boolState(cfg.Texting.Enabled)},
		"mentions": map[string]any{"state": "on"},
		"social":   map[string]any{"state": "on"},
	})
}

func boolState(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

var _ = strings.TrimSpace
