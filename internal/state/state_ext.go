package state

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// ── Conversations ──

func (s *Store) UpsertConversation(c Conversation) (string, error) {
	if c.ID == "" {
		var existing string
		_ = s.db.QueryRow(
			"SELECT id FROM conversations WHERE prospect_id = ? ORDER BY updated_at DESC LIMIT 1",
			c.ProspectID,
		).Scan(&existing)
		if existing != "" {
			c.ID = existing
		} else {
			c.ID = NewID()
		}
	}
	if c.Channel == "" {
		c.Channel = "email"
	}
	if c.Stage == "" {
		c.Stage = "initial_outreach"
	}
	if c.Status == "" {
		c.Status = "open"
	}
	_, err := s.db.Exec(`
		INSERT INTO conversations (id, prospect_id, campaign_id, channel, mailbox_id, thread_json, intent, stage, status, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(id) DO UPDATE SET
			thread_json = excluded.thread_json,
			intent = CASE WHEN excluded.intent != '' THEN excluded.intent ELSE conversations.intent END,
			stage = CASE WHEN excluded.stage != '' THEN excluded.stage ELSE conversations.stage END,
			status = CASE WHEN excluded.status != '' THEN excluded.status ELSE conversations.status END,
			mailbox_id = CASE WHEN excluded.mailbox_id != '' THEN excluded.mailbox_id ELSE conversations.mailbox_id END,
			updated_at = CURRENT_TIMESTAMP`,
		c.ID, c.ProspectID, c.CampaignID, c.Channel, c.MailboxID, toJSON(c.Thread), c.Intent, c.Stage, c.Status,
	)
	return c.ID, err
}

func (s *Store) GetConversation(id string) (*Conversation, error) {
	row := s.db.QueryRow(`
		SELECT c.id, c.prospect_id, c.campaign_id, c.channel, COALESCE(c.mailbox_id,''),
		       c.thread_json, c.intent, c.stage, c.status, c.created_at, c.updated_at,
		       COALESCE(p.first_name,''), COALESCE(p.last_name,''), COALESCE(p.email,''), COALESCE(p.company,'')
		FROM conversations c LEFT JOIN prospects p ON p.id = c.prospect_id
		WHERE c.id = ?`, id)
	var c Conversation
	var tj string
	err := row.Scan(&c.ID, &c.ProspectID, &c.CampaignID, &c.Channel, &c.MailboxID, &tj, &c.Intent, &c.Stage, &c.Status, &c.CreatedAt, &c.UpdatedAt,
		&c.FirstName, &c.LastName, &c.Email, &c.Company)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	c.Thread = parseJSON(tj, []Message{})
	return &c, nil
}

func (s *Store) GetConversationByProspect(prospectID string) (*Conversation, error) {
	var id string
	err := s.db.QueryRow("SELECT id FROM conversations WHERE prospect_id = ? ORDER BY updated_at DESC LIMIT 1", prospectID).Scan(&id)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return s.GetConversation(id)
}

func (s *Store) ListConversations(status string, limit int) ([]Conversation, error) {
	if limit <= 0 {
		limit = 200
	}
	q := `SELECT c.id, c.prospect_id, c.campaign_id, c.channel, COALESCE(c.mailbox_id,''),
	             c.thread_json, c.intent, c.stage, c.status, c.created_at, c.updated_at,
	             COALESCE(p.first_name,''), COALESCE(p.last_name,''), COALESCE(p.email,''), COALESCE(p.company,'')
	      FROM conversations c LEFT JOIN prospects p ON p.id = c.prospect_id`
	var args []any
	if status != "" {
		q += " WHERE c.status = ?"
		args = append(args, status)
	}
	q += " ORDER BY c.updated_at DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Conversation
	for rows.Next() {
		var c Conversation
		var tj string
		if err := rows.Scan(&c.ID, &c.ProspectID, &c.CampaignID, &c.Channel, &c.MailboxID, &tj, &c.Intent, &c.Stage, &c.Status, &c.CreatedAt, &c.UpdatedAt,
			&c.FirstName, &c.LastName, &c.Email, &c.Company); err != nil {
			return nil, err
		}
		c.Thread = parseJSON(tj, []Message{})
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) UpdateConversationStatus(id, status string) error {
	_, err := s.db.Exec("UPDATE conversations SET status = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?", status, id)
	return err
}

func (s *Store) IsReplyProcessed(replyID string) (bool, error) {
	var id string
	err := s.db.QueryRow("SELECT reply_id FROM processed_replies WHERE reply_id = ?", replyID).Scan(&id)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return err == nil, err
}

func (s *Store) MarkReplyProcessed(replyID string) error {
	_, err := s.db.Exec("INSERT OR IGNORE INTO processed_replies (reply_id) VALUES (?)", replyID)
	return err
}

// ── Signals & Observations ──

func (s *Store) SeedSignalCatalog(catalog []SignalCode) error {
	for _, sc := range catalog {
		if sc.Status == "" {
			sc.Status = "proposed"
		}
		_, err := s.db.Exec(`
			INSERT INTO signal_codes (code, label, description, category, value_type, collector, cost_note, status, confidence_floor)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(code) DO UPDATE SET
				label = excluded.label, description = excluded.description, category = excluded.category,
				value_type = excluded.value_type, collector = excluded.collector, cost_note = excluded.cost_note,
				confidence_floor = excluded.confidence_floor`,
			sc.Code, sc.Label, sc.Description, sc.Category, sc.ValueType, sc.Collector, sc.CostNote, sc.Status, sc.ConfidenceFloor,
		)
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) ListSignalCodes() ([]SignalCode, error) {
	rows, err := s.db.Query("SELECT code, label, description, category, value_type, collector, cost_note, status, confidence_floor FROM signal_codes ORDER BY category, code")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SignalCode
	for rows.Next() {
		var sc SignalCode
		if err := rows.Scan(&sc.Code, &sc.Label, &sc.Description, &sc.Category, &sc.ValueType, &sc.Collector, &sc.CostNote, &sc.Status, &sc.ConfidenceFloor); err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

func (s *Store) SetSignalStatus(code, status string) error {
	_, err := s.db.Exec("UPDATE signal_codes SET status = ?, updated_at = CURRENT_TIMESTAMP WHERE code = ?", status, code)
	return err
}

func (s *Store) ConfirmedSignalCodes() (map[string]bool, error) {
	rows, err := s.db.Query("SELECT code FROM signal_codes WHERE status = 'confirmed'")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]bool)
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err == nil {
			out[c] = true
		}
	}
	return out, rows.Err()
}

func (s *Store) AddObservations(obs []Observation, runID string) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(`
		INSERT INTO observations (id, company_id, prospect_id, signal_code, collector, value_num, value_text, confidence, evidence_url, run_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	count := 0
	for _, o := range obs {
		id := o.ID
		if id == "" {
			id = NewID()
		}
		rID := o.RunID
		if rID == "" {
			rID = runID
		}
		var vnum any
		if o.ValueNum != nil {
			vnum = *o.ValueNum
		}
		if _, err := stmt.Exec(id, o.CompanyID, o.ProspectID, o.SignalCode, o.Collector, vnum, o.ValueText, o.Confidence, o.EvidenceURL, rID); err != nil {
			return count, err
		}
		count++
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return count, nil
}

func (s *Store) GetCompanyObservations(companyID string) ([]Observation, error) {
	rows, err := s.db.Query(`
		SELECT id, company_id, prospect_id, signal_code, collector, value_num, value_text, confidence, evidence_url, observed_at, run_id
		FROM observations WHERE company_id = ? ORDER BY observed_at DESC`, companyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Observation
	for rows.Next() {
		var o Observation
		var vnum sql.NullFloat64
		if err := rows.Scan(&o.ID, &o.CompanyID, &o.ProspectID, &o.SignalCode, &o.Collector, &vnum, &o.ValueText, &o.Confidence, &o.EvidenceURL, &o.ObservedAt, &o.RunID); err != nil {
			return nil, err
		}
		if vnum.Valid {
			v := vnum.Float64
			o.ValueNum = &v
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// ── Runs ──

func (s *Store) StartRun(stage, provider string, params any) (string, error) {
	id := NewID()
	_, err := s.db.Exec(
		"INSERT INTO runs (id, stage, status, provider, params_json) VALUES (?, ?, 'running', ?, ?)",
		id, stage, provider, toJSON(params),
	)
	return id, err
}

func (s *Store) FinishRun(id, status string, records int, costUSD float64, errMsg string) error {
	_, err := s.db.Exec(
		"UPDATE runs SET status = ?, records = ?, cost_usd = ?, error = ?, ended_at = CURRENT_TIMESTAMP WHERE id = ?",
		status, records, costUSD, errMsg, id,
	)
	return err
}

func (s *Store) ListRuns(limit int) ([]RunRecord, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.Query(
		"SELECT id, stage, status, provider, records, cost_usd, params_json, error, started_at, COALESCE(ended_at,'') FROM runs ORDER BY started_at DESC LIMIT ?",
		limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunRecord
	for rows.Next() {
		var r RunRecord
		if err := rows.Scan(&r.ID, &r.Stage, &r.Status, &r.Provider, &r.Records, &r.CostUSD, &r.ParamsJSON, &r.Error, &r.StartedAt, &r.EndedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ── Mailboxes & Suppressions ──

func (s *Store) ListMailboxes() ([]Mailbox, error) {
	rows, err := s.db.Query(`
		SELECT id, address, display_name, provider, connection, state, paused_reason,
		       cap_override, credential_ref, settings_json, COALESCE(warmup_started_at,''), created_at
		FROM mailboxes ORDER BY created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Mailbox
	for rows.Next() {
		var m Mailbox
		var capOv sql.NullInt64
		if err := rows.Scan(&m.ID, &m.Address, &m.DisplayName, &m.Provider, &m.Connection, &m.State, &m.PausedReason,
			&capOv, &m.CredentialRef, &m.SettingsJSON, &m.WarmupStartedAt, &m.CreatedAt); err != nil {
			return nil, err
		}
		if capOv.Valid {
			v := int(capOv.Int64)
			m.CapOverride = &v
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) AddSuppression(kind, value, reason, source string) error {
	value = strings.ToLower(strings.TrimSpace(value))
	_, err := s.db.Exec(
		"INSERT OR IGNORE INTO suppressions (id, kind, value, reason, source) VALUES (?, ?, ?, ?, ?)",
		NewID(), kind, value, reason, source,
	)
	return err
}

func (s *Store) RemoveSuppression(id string) error {
	_, err := s.db.Exec("DELETE FROM suppressions WHERE id = ?", id)
	return err
}

func (s *Store) ListSuppressions(limit int) ([]Suppression, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := s.db.Query("SELECT id, kind, value, reason, source, created_at FROM suppressions ORDER BY created_at DESC LIMIT ?", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Suppression
	for rows.Next() {
		var sp Suppression
		if err := rows.Scan(&sp.ID, &sp.Kind, &sp.Value, &sp.Reason, &sp.Source, &sp.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, sp)
	}
	return out, rows.Err()
}

func (s *Store) SuppressedEntries() ([]string, error) {
	rows, err := s.db.Query("SELECT value FROM suppressions")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err == nil {
			out = append(out, v)
		}
	}
	return out, rows.Err()
}

// ── Leads, Mentions, Social, Meetings ──

func (s *Store) AddLead(l Lead) (string, error) {
	if l.ID == "" {
		l.ID = NewID()
	}
	if l.Source == "" {
		l.Source = "form"
	}
	if l.Status == "" {
		l.Status = "new"
	}
	if l.FieldsJSON == "" {
		l.FieldsJSON = "{}"
	}
	_, err := s.db.Exec(`
		INSERT OR IGNORE INTO leads (id, prospect_id, source, via, form_name, email, phone, name, message, fields_json, status, note, outbox_id, conversation_id, mailbox_id, dedup_key)
		VALUES (?, ?, ?, ?, ?, LOWER(TRIM(?)), ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		l.ID, l.ProspectID, l.Source, l.Via, l.FormName, l.Email, l.Phone, l.Name, l.Message, l.FieldsJSON,
		l.Status, l.Note, l.OutboxID, l.ConversationID, l.MailboxID, l.DedupKey,
	)
	return l.ID, err
}

func (s *Store) ListLeads(limit int) ([]Lead, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.Query(`
		SELECT id, prospect_id, source, via, form_name, email, phone, name, message, fields_json, status, note, outbox_id, conversation_id, mailbox_id, draft_tries, dedup_key, created_at
		FROM leads ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Lead
	for rows.Next() {
		var l Lead
		if err := rows.Scan(&l.ID, &l.ProspectID, &l.Source, &l.Via, &l.FormName, &l.Email, &l.Phone, &l.Name, &l.Message,
			&l.FieldsJSON, &l.Status, &l.Note, &l.OutboxID, &l.ConversationID, &l.MailboxID, &l.DraftTries, &l.DedupKey, &l.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func (s *Store) AddMentionWatch(term, kind, addedBy string) (string, error) {
	id := NewID()
	_, err := s.db.Exec(
		"INSERT OR IGNORE INTO mention_watches (id, term, kind, active, added_by) VALUES (?, ?, ?, 1, ?)",
		id, strings.TrimSpace(term), kind, addedBy,
	)
	return id, err
}

func (s *Store) ListMentionWatches() ([]MentionWatch, error) {
	rows, err := s.db.Query("SELECT id, term, kind, active, added_by, created_at FROM mention_watches ORDER BY created_at DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MentionWatch
	for rows.Next() {
		var w MentionWatch
		var act int
		if err := rows.Scan(&w.ID, &w.Term, &w.Kind, &act, &w.AddedBy, &w.CreatedAt); err != nil {
			return nil, err
		}
		w.Active = act != 0
		out = append(out, w)
	}
	return out, rows.Err()
}

func (s *Store) AddMention(m Mention) (string, error) {
	if m.ID == "" {
		m.ID = NewID()
	}
	if m.Status == "" {
		m.Status = "new"
	}
	_, err := s.db.Exec(`
		INSERT OR IGNORE INTO mentions (id, watch_id, term, watch_kind, source, url, title, body, author, posted_at, hint, kind, status, reply, reply_by, note, prospect_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ID, m.WatchID, m.Term, m.WatchKind, m.Source, m.URL, m.Title, m.Body, m.Author, m.PostedAt,
		m.Hint, m.Kind, m.Status, m.Reply, m.ReplyBy, m.Note, m.ProspectID,
	)
	return m.ID, err
}

func (s *Store) ListMentions(status string, limit int) ([]Mention, error) {
	if limit <= 0 {
		limit = 200
	}
	q := "SELECT id, watch_id, term, watch_kind, source, url, title, body, author, posted_at, hint, kind, status, reply, reply_by, note, prospect_id, found_at FROM mentions"
	var args []any
	if status != "" {
		q += " WHERE status = ?"
		args = append(args, status)
	}
	q += " ORDER BY found_at DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Mention
	for rows.Next() {
		var m Mention
		if err := rows.Scan(&m.ID, &m.WatchID, &m.Term, &m.WatchKind, &m.Source, &m.URL, &m.Title, &m.Body,
			&m.Author, &m.PostedAt, &m.Hint, &m.Kind, &m.Status, &m.Reply, &m.ReplyBy, &m.Note, &m.ProspectID, &m.FoundAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) AddSocialPost(p SocialPost) (string, error) {
	if p.ID == "" {
		p.ID = NewID()
	}
	if p.Status == "" {
		p.Status = "pending_review"
	}
	_, err := s.db.Exec(
		"INSERT INTO social_posts (id, playbook, platform, body, media_note, status, drafted_by) VALUES (?, ?, ?, ?, ?, ?, ?)",
		p.ID, p.Playbook, p.Platform, p.Body, p.MediaNote, p.Status, p.DraftedBy,
	)
	return p.ID, err
}

func (s *Store) ListSocialPosts(limit int) ([]SocialPost, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.Query("SELECT id, playbook, platform, body, media_note, status, drafted_by, posted_url, created_at, COALESCE(approved_at,''), COALESCE(posted_at,'') FROM social_posts ORDER BY created_at DESC LIMIT ?", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SocialPost
	for rows.Next() {
		var p SocialPost
		if err := rows.Scan(&p.ID, &p.Playbook, &p.Platform, &p.Body, &p.MediaNote, &p.Status, &p.DraftedBy, &p.PostedURL, &p.CreatedAt, &p.ApprovedAt, &p.PostedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) RecordMeeting(prospectID, startsAt, note, recordedBy string) (string, error) {
	id := NewID()
	_, err := s.db.Exec(
		"INSERT INTO meetings (id, prospect_id, starts_at, note, recorded_by, status) VALUES (?, ?, NULLIF(?,''), ?, ?, 'booked')",
		id, prospectID, startsAt, note, recordedBy,
	)
	return id, err
}

// ── Usage & Summary ──

func (s *Store) IncrementUsage(provider string) error {
	today := time.Now().Format("2006-01-02")
	col := "claude_calls"
	if provider == "codex" {
		col = "codex_calls"
	}
	_, err := s.db.Exec(fmt.Sprintf(`
		INSERT INTO usage_log (id, date, %s) VALUES (?, ?, 1)
		ON CONFLICT(date) DO UPDATE SET %s = %s + 1`, col, col, col),
		NewID(), today,
	)
	return err
}

func (s *Store) RecordUsageEvent(ev UsageEvent) error {
	if ev.ID == "" {
		ev.ID = NewID()
	}
	_, err := s.db.Exec(`
		INSERT INTO usage_events (id, agent, task, session_id, provider, model, input_tokens, output_tokens, cost_usd, duration_ms, num_turns, is_error, source)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ev.ID, ev.Agent, ev.Task, ev.SessionID, ev.Provider, ev.Model, ev.InputTokens, ev.OutputTokens, ev.CostUSD, ev.DurationMS, ev.NumTurns, boolInt(ev.IsError), ev.Source,
	)
	return err
}

type StateSummary struct {
	Prospects               map[string]int `json:"prospects"`
	WritableProspects       int            `json:"writable_prospects"`
	RecentUnusableProspects int            `json:"recent_unusable_prospects"`
	DraftCampaigns          int            `json:"draft_campaigns"`
	OutboxPending           int            `json:"outbox_pending"`
	OutboxApproved          int            `json:"outbox_approved"`
	OpenConversations       int            `json:"open_conversations"`
	SendingPaused           string         `json:"sending_paused"`
	SendsHeld               string         `json:"sends_held"`
}

func (s *Store) GetStateSummary(allowRisky bool, minWriteScore int) (StateSummary, error) {
	pCounts, _ := s.CountProspectsByStatus()
	writableList, _ := s.NewWritableProspects(allowRisky, minWriteScore, 1000)
	unusable, _ := s.RecentUnusableProspects(24)
	var draftCampaigns, outPending, outApproved, openConvos int
	_ = s.db.QueryRow("SELECT COUNT(*) FROM campaigns WHERE status = 'draft'").Scan(&draftCampaigns)
	_ = s.db.QueryRow("SELECT COUNT(*) FROM outbox WHERE status = 'pending_review'").Scan(&outPending)
	_ = s.db.QueryRow("SELECT COUNT(*) FROM outbox WHERE status = 'approved'").Scan(&outApproved)
	_ = s.db.QueryRow("SELECT COUNT(*) FROM conversations WHERE status = 'open'").Scan(&openConvos)
	paused, _ := s.GetSetting("sending_paused")
	held, _ := s.GetSetting("sends_held")
	return StateSummary{
		Prospects:               pCounts,
		WritableProspects:       len(writableList),
		RecentUnusableProspects: unusable,
		DraftCampaigns:          draftCampaigns,
		OutboxPending:           outPending,
		OutboxApproved:          outApproved,
		OpenConversations:       openConvos,
		SendingPaused:           paused,
		SendsHeld:               held,
	}, nil
}
