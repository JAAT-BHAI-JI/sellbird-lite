package dashboard

import (
	"context"
	"encoding/csv"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"

	"sellbird/internal/collectors"
	"sellbird/internal/config"
	"sellbird/internal/extras"
	"sellbird/internal/state"
)

func (s *Server) handleGetOutbox(w http.ResponseWriter, r *http.Request) {
	cfg, _ := s.cfgAndEnv()
	paused, _ := s.Store.GetSetting("sending_paused")
	pending, _ := s.Store.GetOutbox("pending_review", 100)
	approved, _ := s.Store.GetOutbox("approved", 50)
	sent, _ := s.Store.GetOutbox("sent", 25)
	failed, _ := s.Store.GetOutbox("failed", 25)
	writeJSON(w, http.StatusOK, map[string]any{
		"paused":         paused,
		"postal_address": cfg.Compliance.PostalAddress,
		"pending":        pending,
		"pending_total":  len(pending),
		"approved":       approved,
		"sent":           sent,
		"failed":         failed,
	})
}

func (s *Server) handleApproveAll(w http.ResponseWriter, r *http.Request) {
	n, err := s.Store.ApproveAllOutbox("you")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"approved": n})
}

func (s *Server) handleApproveOne(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.Store.ApproveOutboxItem(id, "you"); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleEditOutbox(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Subject string `json:"subject"`
		Body    string `json:"body"`
		Approve bool   `json:"approve"`
	}
	if err := readJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := s.Store.EditOutboxItem(id, req.Subject, req.Body); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if req.Approve {
		_ = s.Store.ApproveOutboxItem(id, "you")
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleRejectOutbox(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	_ = s.Store.RejectOutboxItem(id, "rejected by operator")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleGetSendingMode(w http.ResponseWriter, r *http.Request) {
	cfg, _ := s.cfgAndEnv()
	writeJSON(w, http.StatusOK, map[string]any{
		"require_approval": cfg.Channels.Email.RequireApproval,
		"autopilot":        !cfg.Channels.Email.RequireApproval,
	})
}

func (s *Server) handleSetSendingMode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RequireApproval *bool `json:"require_approval"`
		Autopilot       *bool `json:"autopilot"`
	}
	if err := readJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	cfg, _ := s.cfgAndEnv()
	if req.RequireApproval != nil {
		cfg.Channels.Email.RequireApproval = *req.RequireApproval
	} else if req.Autopilot != nil {
		cfg.Channels.Email.RequireApproval = !*req.Autopilot
	}
	_ = config.SaveConfig(filepath.Join(s.Home, "sellbird.local.yaml"), cfg)
	writeJSON(w, http.StatusOK, map[string]any{"require_approval": cfg.Channels.Email.RequireApproval})
}

func (s *Server) handleSendingToggle(w http.ResponseWriter, r *http.Request) {
	act := r.PathValue("action")
	if act == "pause" {
		_ = s.Store.SetSetting("sending_paused", "Paused manually from dashboard")
	} else if act == "resume" {
		_ = s.Store.DeleteSetting("sending_paused")
	}
	paused, _ := s.Store.GetSetting("sending_paused")
	writeJSON(w, http.StatusOK, map[string]any{"paused": paused})
}

func (s *Server) handleGetSignals(w http.ResponseWriter, r *http.Request) {
	_ = collectors.SeedSignals(s.Store)
	codes, _ := s.Store.ListSignalCodes()
	summary := map[string]int{"proposed": 0, "confirmed": 0, "rejected": 0}
	byCat := make(map[string][]state.SignalCode)
	for _, sc := range codes {
		summary[sc.Status]++
		byCat[sc.Category] = append(byCat[sc.Category], sc)
	}
	var groups []map[string]any
	for _, cat := range collectors.CategoryOrder {
		if rows := byCat[cat]; len(rows) > 0 {
			meta := collectors.CategoryMeta[cat]
			groups = append(groups, map[string]any{
				"key": cat, "label": meta["label"], "blurb": meta["blurb"], "signals": rows,
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"summary": summary, "groups": groups, "total": len(codes)})
}

func (s *Server) handleSetSignalStatus(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code   string   `json:"code"`
		Codes  []string `json:"codes"`
		Status string   `json:"status"`
	}
	if err := readJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if req.Code != "" {
		_ = s.Store.SetSignalStatus(req.Code, req.Status)
	}
	for _, c := range req.Codes {
		_ = s.Store.SetSignalStatus(c, req.Status)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleCohort(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Signals []string `json:"signals"`
		Search  string   `json:"search"`
		Limit   int      `json:"limit"`
	}
	_ = readJSON(r, &req)
	rows, err := collectors.QueryCohort(s.Store, req.Signals, req.Search, req.Limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"companies": rows, "count": len(rows)})
}

func (s *Server) handleCohortCSV(w http.ResponseWriter, r *http.Request) {
	sigs := strings.Split(r.URL.Query().Get("signals"), ",")
	rows, _ := collectors.QueryCohort(s.Store, sigs, r.URL.Query().Get("search"), 1000)
	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", `attachment; filename="cohort.csv"`)
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"id", "name", "domain", "website", "industry", "location", "phone"})
	for _, row := range rows {
		_ = cw.Write([]string{
			fmt.Sprint(row["id"]), fmt.Sprint(row["name"]), fmt.Sprint(row["domain"]),
			fmt.Sprint(row["website"]), fmt.Sprint(row["industry"]), fmt.Sprint(row["location"]), fmt.Sprint(row["phone"]),
		})
	}
	cw.Flush()
}

func (s *Server) handleDiscoverProviders(w http.ResponseWriter, r *http.Request) {
	_, env := s.cfgAndEnv()
	writeJSON(w, http.StatusOK, map[string]any{"providers": collectors.ListProviders(env)})
}

func (s *Server) handleDiscoverEstimate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Provider string   `json:"provider"`
		Cities   []string `json:"cities"`
		Preset   string   `json:"preset"`
	}
	_ = readJSON(r, &req)
	cfg, _ := s.cfgAndEnv()
	qs := collectors.BuildQueries(cfg, req.Cities, 30, 50, req.Preset)
	writeJSON(w, http.StatusOK, map[string]any{
		"queries":        len(qs),
		"estimated_cost": collectors.EstimateCost(req.Provider, qs),
	})
}

func (s *Server) handleDiscoverRun(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Provider string   `json:"provider"`
		Cities   []string `json:"cities"`
		Preset   string   `json:"preset"`
		MaxSpend float64  `json:"max_spend"`
	}
	_ = readJSON(r, &req)
	cfg, env := s.cfgAndEnv()
	_ = s.Store.DeleteSetting("discovery_paused")
	qs := collectors.BuildQueries(cfg, req.Cities, 30, 50, req.Preset)
	rep, err := collectors.RunDiscovery(r.Context(), s.Store, cfg, env, req.Provider, qs, req.MaxSpend, false)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleDiscoverStop(w http.ResponseWriter, r *http.Request) {
	_ = s.Store.SetSetting("discovery_paused", "stopped")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleProfileRun(w http.ResponseWriter, r *http.Request) {
	cfg, env := s.cfgAndEnv()
	pending, _ := s.Store.CompaniesNeedingProfile(100, 90)
	obs, runID, err := collectors.ProfileCompanies(r.Context(), s.Store, pending, cfg, env)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"companies": len(pending), "observations": obs, "run_id": runID})
}

func (s *Server) handleRuns(w http.ResponseWriter, r *http.Request) {
	runs, _ := s.Store.ListRuns(50)
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (s *Server) handleCompanies(w http.ResponseWriter, r *http.Request) {
	comps, _ := s.Store.ListCompanies(300)
	writeJSON(w, http.StatusOK, map[string]any{"companies": comps})
}

func (s *Server) handleCompanyProfile(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	comp, _ := s.Store.GetCompany(id)
	obs, _ := s.Store.GetCompanyObservations(id)
	writeJSON(w, http.StatusOK, map[string]any{"company": comp, "observations": obs})
}

func (s *Server) handleExportCompaniesCSV(w http.ResponseWriter, r *http.Request) {
	comps, _ := s.Store.ListCompanies(5000)
	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", `attachment; filename="companies.csv"`)
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"id", "name", "domain", "website", "industry", "location", "phone"})
	for _, c := range comps {
		_ = cw.Write([]string{c.ID, c.Name, c.Domain, c.Website, c.Industry, c.Location, c.Phone})
	}
	cw.Flush()
}

func (s *Server) handleProspects(w http.ResponseWriter, r *http.Request) {
	list, _ := s.Store.ListProspects(r.URL.Query().Get("status"), 300)
	writeJSON(w, http.StatusOK, map[string]any{"prospects": list})
}

func (s *Server) handleGetProspect(w http.ResponseWriter, r *http.Request) {
	p, _ := s.Store.GetProspect(r.PathValue("id"))
	if p == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"prospect": p})
}

func (s *Server) handleSetDeal(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DealValue int    `json:"deal_value"`
		NextStep  string `json:"next_step"`
		DealNotes string `json:"deal_notes"`
	}
	_ = readJSON(r, &req)
	_ = s.Store.SetProspectDeal(r.PathValue("id"), req.DealValue, req.NextStep, req.DealNotes)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleSetStage(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Stage  string `json:"stage"`
		Reason string `json:"reason"`
	}
	_ = readJSON(r, &req)
	_ = s.Store.SetProspectStage(r.PathValue("id"), req.Stage, "you", req.Reason)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleBookMeeting(w http.ResponseWriter, r *http.Request) {
	var req struct {
		StartsAt string `json:"starts_at"`
		Note     string `json:"note"`
	}
	_ = readJSON(r, &req)
	pid := r.PathValue("id")
	id, _ := s.Store.RecordMeeting(pid, req.StartsAt, req.Note, "you")
	_ = s.Store.SetProspectStage(pid, "meeting_booked", "you", "meeting booked")
	writeJSON(w, http.StatusOK, map[string]any{"id": id})
}

func (s *Server) handleExportProspectsCSV(w http.ResponseWriter, r *http.Request) {
	list, _ := s.Store.ListProspects("", 5000)
	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", `attachment; filename="prospects.csv"`)
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"id", "first_name", "last_name", "email", "email_status", "title", "company", "status", "stage", "score"})
	for _, p := range list {
		_ = cw.Write([]string{p.ID, p.FirstName, p.LastName, p.Email, p.EmailStatus, p.Title, p.Company, p.Status, p.Stage, fmt.Sprintf("%d", p.Score)})
	}
	cw.Flush()
}

func (s *Server) handlePipeline(w http.ResponseWriter, r *http.Request) {
	list, _ := s.Store.ListProspects("", 500)
	writeJSON(w, http.StatusOK, map[string]any{"prospects": list})
}

func (s *Server) handleCampaigns(w http.ResponseWriter, r *http.Request) {
	camps, _ := s.Store.ListCampaigns("")
	writeJSON(w, http.StatusOK, map[string]any{"campaigns": camps})
}

func (s *Server) handleConversations(w http.ResponseWriter, r *http.Request) {
	convos, _ := s.Store.ListConversations(r.URL.Query().Get("status"), 200)
	writeJSON(w, http.StatusOK, map[string]any{"conversations": convos})
}

func (s *Server) handleConversationStatus(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Status string `json:"status"`
	}
	_ = readJSON(r, &req)
	_ = s.Store.UpdateConversationStatus(r.PathValue("id"), req.Status)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleCalendar(w http.ResponseWriter, r *http.Request) {
	rows, err := s.Store.DB().Query(`
		SELECT m.id, m.prospect_id, COALESCE(m.starts_at,''), m.note, m.status, COALESCE(p.first_name,''), COALESCE(p.last_name,''), COALESCE(p.company,'')
		FROM meetings m LEFT JOIN prospects p ON p.id = m.prospect_id ORDER BY m.created_at DESC LIMIT 100`)
	var meetings []map[string]any
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var id, pid, st, note, status, fn, ln, comp string
			if rows.Scan(&id, &pid, &st, &note, &status, &fn, &ln, &comp) == nil {
				meetings = append(meetings, map[string]any{
					"id": id, "prospect_id": pid, "starts_at": st, "note": note, "status": status,
					"name": strings.TrimSpace(fn + " " + ln), "company": comp,
				})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"meetings": meetings})
}

func (s *Server) handleActivity(w http.ResponseWriter, r *http.Request) {
	acts, _ := s.Store.ListActions(100)
	writeJSON(w, http.StatusOK, map[string]any{"actions": acts})
}

func (s *Server) handleGetInboxes(w http.ResponseWriter, r *http.Request) {
	boxes, _ := s.Store.ListMailboxes()
	cfg, _ := s.cfgAndEnv()
	writeJSON(w, http.StatusOK, map[string]any{
		"main":    map[string]any{"address": cfg.Persona.Email, "provider": cfg.Channels.Email.Provider},
		"inboxes": boxes,
	})
}

func (s *Server) handleConnectMainInbox(w http.ResponseWriter, r *http.Request) {
	var req map[string]string
	_ = readJSON(r, &req)
	if len(req) > 0 {
		_ = config.SaveEnvUpdates(s.Home, req)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleGetSuppressions(w http.ResponseWriter, r *http.Request) {
	list, _ := s.Store.ListSuppressions(500)
	writeJSON(w, http.StatusOK, map[string]any{"suppressions": list})
}

func (s *Server) handleAddSuppression(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Kind   string `json:"kind"`
		Value  string `json:"value"`
		Reason string `json:"reason"`
	}
	_ = readJSON(r, &req)
	if req.Kind == "" {
		if strings.Contains(req.Value, "@") {
			req.Kind = "email"
		} else {
			req.Kind = "domain"
		}
	}
	_ = s.Store.AddSuppression(req.Kind, req.Value, req.Reason, "dashboard")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleRemoveSuppression(w http.ResponseWriter, r *http.Request) {
	_ = s.Store.RemoveSuppression(r.PathValue("id"))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleGetLeads(w http.ResponseWriter, r *http.Request) {
	list, _ := s.Store.ListLeads(200)
	writeJSON(w, http.StatusOK, map[string]any{"leads": list})
}

func (s *Server) handleAddLead(w http.ResponseWriter, r *http.Request) {
	var l state.Lead
	_ = readJSON(r, &l)
	id, _ := s.Store.AddLead(l)
	writeJSON(w, http.StatusOK, map[string]any{"id": id})
}

func (s *Server) handleGetMentions(w http.ResponseWriter, r *http.Request) {
	watches, _ := s.Store.ListMentionWatches()
	mentions, _ := s.Store.ListMentions("", 200)
	writeJSON(w, http.StatusOK, map[string]any{"watches": watches, "mentions": mentions})
}

func (s *Server) handleAddWatch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Term string `json:"term"`
		Kind string `json:"kind"`
	}
	_ = readJSON(r, &req)
	if req.Kind == "" {
		req.Kind = "brand"
	}
	id, _ := s.Store.AddMentionWatch(req.Term, req.Kind, "you")
	writeJSON(w, http.StatusOK, map[string]any{"id": id})
}

func (s *Server) handleCheckMentions(w http.ResponseWriter, r *http.Request) {
	n, _ := extras.CheckMentions(context.Background(), s.Store)
	writeJSON(w, http.StatusOK, map[string]any{"added": n})
}

func (s *Server) handleGetSocial(w http.ResponseWriter, r *http.Request) {
	posts, _ := s.Store.ListSocialPosts(200)
	writeJSON(w, http.StatusOK, map[string]any{"posts": posts, "playbooks": []any{}})
}

func (s *Server) handleAddSocialPost(w http.ResponseWriter, r *http.Request) {
	var p state.SocialPost
	_ = readJSON(r, &p)
	id, _ := s.Store.AddSocialPost(p)
	writeJSON(w, http.StatusOK, map[string]any{"id": id})
}

func (s *Server) handleGetTexting(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"texts": []any{}, "phone_blocks": []any{}})
}

func (s *Server) handleGetEvents(w http.ResponseWriter, r *http.Request) {
	cfg, _ := s.cfgAndEnv()
	writeJSON(w, http.StatusOK, map[string]any{"webhooks": cfg.Webhooks, "events": []any{}})
}
