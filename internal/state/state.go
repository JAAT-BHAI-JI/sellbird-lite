package state

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Store wraps SQLite persistence with WAL concurrency and safe query helpers.
type Store struct {
	db     *sql.DB
	dbPath string
}

// Open initializes SQLite at dbPath, enables WAL, and runs pending schema migrations.
func Open(dbPath string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		return nil, fmt.Errorf("create db dir: %w", err)
	}
	dsn := dbPath + "?_pragma=busy_timeout(15000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, dbPath: dbPath}
	if err := s.Migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the underlying database handle.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// DB exposes the underlying *sql.DB for custom reporting queries.
func (s *Store) DB() *sql.DB { return s.db }

// Migrate applies all unapplied SQLite schema versions up to len(Migrations).
func (s *Store) Migrate() error {
	if _, err := s.db.Exec("PRAGMA journal_mode=WAL; PRAGMA synchronous=NORMAL;"); err != nil {
		return err
	}
	var version int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	for i, script := range Migrations {
		target := i + 1
		if version < target {
			if _, err := s.db.Exec(script); err != nil {
				return fmt.Errorf("migration v%d failed: %w", target, err)
			}
			if _, err := s.db.Exec(fmt.Sprintf("PRAGMA user_version = %d", target)); err != nil {
				return err
			}
		}
	}
	return nil
}

// ── Settings & Actions ──

func (s *Store) GetSetting(key string) (string, error) {
	var val string
	err := s.db.QueryRow("SELECT value FROM settings WHERE key = ?", key).Scan(&val)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return val, err
}

func (s *Store) SetSetting(key, value string) error {
	_, err := s.db.Exec(
		`INSERT INTO settings (key, value, updated_at) VALUES (?, ?, CURRENT_TIMESTAMP)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = CURRENT_TIMESTAMP`,
		key, value,
	)
	return err
}

func (s *Store) DeleteSetting(key string) error {
	_, err := s.db.Exec("DELETE FROM settings WHERE key = ?", key)
	return err
}

func (s *Store) LogAction(actionType, agent string, details any) error {
	_, err := s.db.Exec(
		"INSERT INTO actions (id, action_type, agent, details_json) VALUES (?, ?, ?, ?)",
		NewID(), actionType, agent, toJSON(details),
	)
	return err
}

func (s *Store) ListActions(limit int) ([]map[string]any, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.Query(
		"SELECT id, action_type, agent, details_json, created_at FROM actions ORDER BY created_at DESC LIMIT ?",
		limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var id, at, ag, dj, ca string
		if err := rows.Scan(&id, &at, &ag, &dj, &ca); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{
			"id":          id,
			"action_type": at,
			"agent":       ag,
			"details":     parseJSON(dj, map[string]any{}),
			"created_at":  ca,
		})
	}
	return out, rows.Err()
}

// ── Companies ──

func (s *Store) UpsertCompany(c Company) (string, bool, error) {
	c.Domain = strings.ToLower(strings.TrimSpace(c.Domain))
	c.ExternalID = strings.TrimSpace(c.ExternalID)
	var existingID string
	if c.Domain != "" {
		_ = s.db.QueryRow("SELECT id FROM companies WHERE domain = ?", c.Domain).Scan(&existingID)
	}
	if existingID == "" && c.ExternalID != "" {
		_ = s.db.QueryRow("SELECT id FROM companies WHERE external_id = ?", c.ExternalID).Scan(&existingID)
	}
	if existingID != "" {
		_, err := s.db.Exec(`
			UPDATE companies SET
				name = CASE WHEN name = '' THEN ? ELSE name END,
				website = CASE WHEN website = '' THEN ? ELSE website END,
				description = CASE WHEN description = '' THEN ? ELSE description END,
				industry = CASE WHEN industry = '' THEN ? ELSE industry END,
				location = CASE WHEN location = '' THEN ? ELSE location END,
				phone = CASE WHEN phone = '' THEN ? ELSE phone END,
				external_id = CASE WHEN external_id = '' THEN ? ELSE external_id END,
				tech_stack_json = CASE WHEN ? != '[]' THEN ? ELSE tech_stack_json END,
				signals_json = CASE WHEN ? != '[]' THEN ? ELSE signals_json END,
				updated_at = CURRENT_TIMESTAMP
			WHERE id = ?`,
			c.Name, c.Website, c.Description, c.Industry, c.Location, c.Phone, c.ExternalID,
			toJSON(c.TechStack), toJSON(c.TechStack), toJSON(c.Signals), toJSON(c.Signals), existingID,
		)
		return existingID, false, err
	}
	if c.ID == "" {
		c.ID = NewID()
	}
	tsJSON := "[]"
	if len(c.TechStack) > 0 {
		tsJSON = toJSON(c.TechStack)
	}
	sigJSON := "[]"
	if len(c.Signals) > 0 {
		sigJSON = toJSON(c.Signals)
	}
	_, err := s.db.Exec(`
		INSERT INTO companies (id, name, domain, website, description, industry, company_size, location, phone, source, source_url, external_id, notes, tech_stack_json, signals_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.Name, c.Domain, c.Website, c.Description, c.Industry, c.CompanySize,
		c.Location, c.Phone, c.Source, c.SourceURL, c.ExternalID, c.Notes, tsJSON, sigJSON,
	)
	return c.ID, true, err
}

func (s *Store) GetCompany(id string) (*Company, error) {
	return s.scanCompany(s.db.QueryRow(`
		SELECT id, name, domain, website, description, industry, company_size, location, phone,
		       source, source_url, external_id, notes, tech_stack_json, signals_json,
		       COALESCE(profile_checked_at, ''), COALESCE(prospects_checked_at, ''),
		       created_at, updated_at
		FROM companies WHERE id = ?`, id))
}

func (s *Store) GetCompanyByDomain(domain string) (*Company, error) {
	domain = strings.ToLower(strings.TrimSpace(domain))
	return s.scanCompany(s.db.QueryRow(`
		SELECT id, name, domain, website, description, industry, company_size, location, phone,
		       source, source_url, external_id, notes, tech_stack_json, signals_json,
		       COALESCE(profile_checked_at, ''), COALESCE(prospects_checked_at, ''),
		       created_at, updated_at
		FROM companies WHERE domain = ?`, domain))
}

func (s *Store) scanCompany(row *sql.Row) (*Company, error) {
	var c Company
	var tsJSON, sigJSON string
	err := row.Scan(
		&c.ID, &c.Name, &c.Domain, &c.Website, &c.Description, &c.Industry, &c.CompanySize,
		&c.Location, &c.Phone, &c.Source, &c.SourceURL, &c.ExternalID, &c.Notes,
		&tsJSON, &sigJSON, &c.ProfileCheckedAt, &c.ProspectsCheckedAt, &c.CreatedAt, &c.UpdatedAt,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	c.TechStack = parseJSON(tsJSON, []string{})
	c.Signals = parseJSON(sigJSON, []map[string]any{})
	return &c, nil
}

func (s *Store) ListCompanies(limit int) ([]Company, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.Query(`
		SELECT id, name, domain, website, description, industry, company_size, location, phone,
		       source, source_url, external_id, notes, tech_stack_json, signals_json,
		       COALESCE(profile_checked_at, ''), COALESCE(prospects_checked_at, ''),
		       created_at, updated_at
		FROM companies ORDER BY updated_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Company
	for rows.Next() {
		var c Company
		var tsJSON, sigJSON string
		if err := rows.Scan(
			&c.ID, &c.Name, &c.Domain, &c.Website, &c.Description, &c.Industry, &c.CompanySize,
			&c.Location, &c.Phone, &c.Source, &c.SourceURL, &c.ExternalID, &c.Notes,
			&tsJSON, &sigJSON, &c.ProfileCheckedAt, &c.ProspectsCheckedAt, &c.CreatedAt, &c.UpdatedAt,
		); err != nil {
			return nil, err
		}
		c.TechStack = parseJSON(tsJSON, []string{})
		c.Signals = parseJSON(sigJSON, []map[string]any{})
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) CompaniesNeedingProfile(limit, staleDays int) ([]Company, error) {
	if limit <= 0 {
		limit = 100
	}
	if staleDays <= 0 {
		staleDays = 90
	}
	rows, err := s.db.Query(`
		SELECT c.id, c.name, c.domain, c.website, c.description, c.industry, c.company_size, c.location, c.phone,
		       c.source, c.source_url, c.external_id, c.notes, c.tech_stack_json, c.signals_json,
		       COALESCE(c.profile_checked_at, ''), COALESCE(c.prospects_checked_at, ''),
		       c.created_at, c.updated_at
		FROM companies c
		LEFT JOIN (
			SELECT company_id, MAX(observed_at) AS last_seen
			FROM observations WHERE collector = 'profile'
			GROUP BY company_id
		) p ON p.company_id = c.id
		WHERE (c.website != '' OR c.domain != '')
		  AND (
			(c.profile_checked_at IS NULL AND p.last_seen IS NULL)
			OR COALESCE(c.profile_checked_at, p.last_seen) < datetime('now', ?)
		  )
		ORDER BY c.created_at DESC
		LIMIT ?`, fmt.Sprintf("-%d days", staleDays), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Company
	for rows.Next() {
		var c Company
		var tsJSON, sigJSON string
		if err := rows.Scan(
			&c.ID, &c.Name, &c.Domain, &c.Website, &c.Description, &c.Industry, &c.CompanySize,
			&c.Location, &c.Phone, &c.Source, &c.SourceURL, &c.ExternalID, &c.Notes,
			&tsJSON, &sigJSON, &c.ProfileCheckedAt, &c.ProspectsCheckedAt, &c.CreatedAt, &c.UpdatedAt,
		); err != nil {
			return nil, err
		}
		c.TechStack = parseJSON(tsJSON, []string{})
		c.Signals = parseJSON(sigJSON, []map[string]any{})
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) CountCompaniesNeedingProfile(staleDays int) (int, error) {
	if staleDays <= 0 {
		staleDays = 90
	}
	var n int
	err := s.db.QueryRow(`
		SELECT COUNT(*) FROM companies c
		LEFT JOIN (
			SELECT company_id, MAX(observed_at) AS last_seen
			FROM observations WHERE collector = 'profile'
			GROUP BY company_id
		) p ON p.company_id = c.id
		WHERE (c.website != '' OR c.domain != '')
		  AND (
			(c.profile_checked_at IS NULL AND p.last_seen IS NULL)
			OR COALESCE(c.profile_checked_at, p.last_seen) < datetime('now', ?)
		  )`, fmt.Sprintf("-%d days", staleDays)).Scan(&n)
	return n, err
}

func (s *Store) StampProfileChecked(companyID string) error {
	_, err := s.db.Exec("UPDATE companies SET profile_checked_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP WHERE id = ?", companyID)
	return err
}

func (s *Store) CompaniesNeedingProspects(limit int) ([]Company, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.Query(`
		SELECT c.id, c.name, c.domain, c.website, c.description, c.industry, c.company_size, c.location, c.phone,
		       c.source, c.source_url, c.external_id, c.notes, c.tech_stack_json, c.signals_json,
		       COALESCE(c.profile_checked_at, ''), COALESCE(c.prospects_checked_at, ''),
		       c.created_at, c.updated_at
		FROM companies c
		WHERE (c.website != '' OR c.domain != '')
		  AND c.prospects_checked_at IS NULL
		ORDER BY c.created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Company
	for rows.Next() {
		var c Company
		var tsJSON, sigJSON string
		if err := rows.Scan(
			&c.ID, &c.Name, &c.Domain, &c.Website, &c.Description, &c.Industry, &c.CompanySize,
			&c.Location, &c.Phone, &c.Source, &c.SourceURL, &c.ExternalID, &c.Notes,
			&tsJSON, &sigJSON, &c.ProfileCheckedAt, &c.ProspectsCheckedAt, &c.CreatedAt, &c.UpdatedAt,
		); err != nil {
			return nil, err
		}
		c.TechStack = parseJSON(tsJSON, []string{})
		c.Signals = parseJSON(sigJSON, []map[string]any{})
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) StampProspectsChecked(companyID string) error {
	_, err := s.db.Exec("UPDATE companies SET prospects_checked_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP WHERE id = ?", companyID)
	return err
}

func (s *Store) UpdateCompanyTechAndSignals(companyID string, tech []string, signals []map[string]any) error {
	_, err := s.db.Exec(
		"UPDATE companies SET tech_stack_json = ?, signals_json = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?",
		toJSON(tech), toJSON(signals), companyID,
	)
	return err
}

func (s *Store) RankedCompanyIDs(signalCode, phrase string) (map[string]bool, error) {
	rows, err := s.db.Query(
		`SELECT company_id FROM observations
		 WHERE signal_code = ? AND LOWER(value_text) = LOWER(?) AND (value_num IS NULL OR value_num > 0)`,
		signalCode, phrase,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	res := make(map[string]bool)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			res[id] = true
		}
	}
	return res, rows.Err()
}

// ── Prospects ──

func (s *Store) UpsertProspect(p Prospect) (string, bool, error) {
	p.Email = strings.ToLower(strings.TrimSpace(p.Email))
	p.LinkedInURL = strings.TrimSpace(p.LinkedInURL)
	var existingID string
	if p.Email != "" {
		_ = s.db.QueryRow("SELECT id FROM prospects WHERE email = ?", p.Email).Scan(&existingID)
	}
	if existingID == "" && p.LinkedInURL != "" {
		_ = s.db.QueryRow("SELECT id FROM prospects WHERE linkedin_url = ?", p.LinkedInURL).Scan(&existingID)
	}
	if existingID == "" && p.FirstName != "" && p.LastName != "" && p.Company != "" {
		_ = s.db.QueryRow(
			"SELECT id FROM prospects WHERE LOWER(first_name)=LOWER(?) AND LOWER(last_name)=LOWER(?) AND LOWER(company)=LOWER(?)",
			p.FirstName, p.LastName, p.Company,
		).Scan(&existingID)
	}
	if existingID != "" {
		_, err := s.db.Exec(`
			UPDATE prospects SET
				company_id = CASE WHEN company_id = '' THEN ? ELSE company_id END,
				email = CASE WHEN email = '' THEN ? ELSE email END,
				email_verified = CASE WHEN ? = 1 THEN 1 ELSE email_verified END,
				email_status = CASE WHEN ? != '' AND (email_status = '' OR email_status = 'guess') THEN ? ELSE email_status END,
				title = CASE WHEN title = '' THEN ? ELSE title END,
				personalization_notes = CASE WHEN ? != '' THEN ? ELSE personalization_notes END,
				score = CASE WHEN ? > score THEN ? ELSE score END,
				updated_at = CURRENT_TIMESTAMP
			WHERE id = ?`,
			p.CompanyID, p.Email, boolInt(p.EmailVerified), p.EmailStatus, p.EmailStatus,
			p.Title, p.PersonalizationNotes, p.PersonalizationNotes, p.Score, p.Score, existingID,
		)
		return existingID, false, err
	}
	if p.ID == "" {
		p.ID = NewID()
	}
	if p.Status == "" {
		p.Status = "new"
	}
	if p.Stage == "" {
		p.Stage = "new"
	}
	if p.LeadSource == "" {
		p.LeadSource = "cold_email"
	}
	_, err := s.db.Exec(`
		INSERT INTO prospects (id, company_id, first_name, last_name, email, email_verified, email_status,
			phone, phone_verified, linkedin_url, title, seniority, department, source, source_url,
			status, stage, lead_source, score, personalization_notes, timezone, company, industry, company_size)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.CompanyID, p.FirstName, p.LastName, p.Email, boolInt(p.EmailVerified), p.EmailStatus,
		p.Phone, boolInt(p.PhoneVerified), p.LinkedInURL, p.Title, p.Seniority, p.Department,
		p.Source, p.SourceURL, p.Status, p.Stage, p.LeadSource, p.Score, p.PersonalizationNotes,
		p.Timezone, p.Company, p.Industry, p.CompanySize,
	)
	return p.ID, true, err
}

func (s *Store) GetProspect(id string) (*Prospect, error) {
	return s.scanProspect(s.db.QueryRow(prospectSelect+" WHERE id = ?", id))
}

func (s *Store) GetProspectByEmail(email string) (*Prospect, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	return s.scanProspect(s.db.QueryRow(prospectSelect+" WHERE email = ?", email))
}

const prospectSelect = `
	SELECT id, company_id, first_name, last_name, email, email_verified, email_status,
	       phone, phone_verified, linkedin_url, title, seniority, department, source, source_url,
	       status, COALESCE(stage,'new'), COALESCE(stage_changed_at,''), COALESCE(lead_source,'cold_email'),
	       score, personalization_notes, COALESCE(timezone,''), company, industry, company_size,
	       COALESCE(deal_value,0), COALESCE(next_step,''), COALESCE(deal_notes,''),
	       created_at, updated_at
	FROM prospects`

func (s *Store) scanProspect(row *sql.Row) (*Prospect, error) {
	var p Prospect
	var ev, pv int
	err := row.Scan(
		&p.ID, &p.CompanyID, &p.FirstName, &p.LastName, &p.Email, &ev, &p.EmailStatus,
		&p.Phone, &pv, &p.LinkedInURL, &p.Title, &p.Seniority, &p.Department, &p.Source, &p.SourceURL,
		&p.Status, &p.Stage, &p.StageChangedAt, &p.LeadSource, &p.Score, &p.PersonalizationNotes,
		&p.Timezone, &p.Company, &p.Industry, &p.CompanySize, &p.DealValue, &p.NextStep, &p.DealNotes,
		&p.CreatedAt, &p.UpdatedAt,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	p.EmailVerified = ev != 0
	p.PhoneVerified = pv != 0
	return &p, nil
}

func (s *Store) ListProspects(statusFilter string, limit int) ([]Prospect, error) {
	if limit <= 0 {
		limit = 200
	}
	q := prospectSelect
	var args []any
	if statusFilter != "" {
		q += " WHERE status = ?"
		args = append(args, statusFilter)
	}
	q += " ORDER BY score DESC, updated_at DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanProspectRows(rows)
}

func (s *Store) NewWritableProspects(allowRisky bool, minScore, limit int) ([]Prospect, error) {
	if limit <= 0 {
		limit = 20
	}
	statuses := "('verified')"
	if allowRisky {
		statuses = "('verified', 'risky')"
	}
	q := prospectSelect + fmt.Sprintf(
		" WHERE status = 'new' AND email != '' AND email_status IN %s AND score >= ? ORDER BY score DESC, created_at ASC LIMIT ?",
		statuses,
	)
	rows, err := s.db.Query(q, minScore, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanProspectRows(rows)
}

func scanProspectRows(rows *sql.Rows) ([]Prospect, error) {
	var out []Prospect
	for rows.Next() {
		var p Prospect
		var ev, pv int
		if err := rows.Scan(
			&p.ID, &p.CompanyID, &p.FirstName, &p.LastName, &p.Email, &ev, &p.EmailStatus,
			&p.Phone, &pv, &p.LinkedInURL, &p.Title, &p.Seniority, &p.Department, &p.Source, &p.SourceURL,
			&p.Status, &p.Stage, &p.StageChangedAt, &p.LeadSource, &p.Score, &p.PersonalizationNotes,
			&p.Timezone, &p.Company, &p.Industry, &p.CompanySize, &p.DealValue, &p.NextStep, &p.DealNotes,
			&p.CreatedAt, &p.UpdatedAt,
		); err != nil {
			return nil, err
		}
		p.EmailVerified = ev != 0
		p.PhoneVerified = pv != 0
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) UpdateProspectStatus(id, status string) error {
	_, err := s.db.Exec("UPDATE prospects SET status = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?", status, id)
	return err
}

func (s *Store) UpdateProspectEmailStatus(id, email, emailStatus string) error {
	verified := 0
	if emailStatus == "verified" {
		verified = 1
	}
	_, err := s.db.Exec(
		"UPDATE prospects SET email = LOWER(TRIM(?)), email_status = ?, email_verified = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?",
		email, emailStatus, verified, id,
	)
	return err
}

func (s *Store) UpdateProspectScore(id string, score int, notes string) error {
	_, err := s.db.Exec(
		"UPDATE prospects SET score = ?, personalization_notes = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?",
		score, notes, id,
	)
	return err
}

func (s *Store) UpdateProspectTimezone(id, tz string) error {
	_, err := s.db.Exec("UPDATE prospects SET timezone = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?", tz, id)
	return err
}

func (s *Store) SetProspectStage(prospectID, toStage, changedBy, reason string) error {
	var cur string
	_ = s.db.QueryRow("SELECT COALESCE(stage, 'new') FROM prospects WHERE id = ?", prospectID).Scan(&cur)
	if _, err := s.db.Exec(
		"UPDATE prospects SET stage = ?, stage_changed_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP WHERE id = ?",
		toStage, prospectID,
	); err != nil {
		return err
	}
	_, err := s.db.Exec(
		"INSERT INTO stage_events (id, prospect_id, from_stage, to_stage, changed_by, reason) VALUES (?, ?, ?, ?, ?, ?)",
		NewID(), prospectID, cur, toStage, changedBy, reason,
	)
	return err
}

func (s *Store) SetProspectDeal(prospectID string, dealValue int, nextStep, dealNotes string) error {
	_, err := s.db.Exec(
		"UPDATE prospects SET deal_value = ?, next_step = ?, deal_notes = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?",
		dealValue, nextStep, dealNotes, prospectID,
	)
	return err
}

func (s *Store) CountProspectsByStatus() (map[string]int, error) {
	rows, err := s.db.Query("SELECT status, COUNT(*) FROM prospects GROUP BY status")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]int)
	for rows.Next() {
		var st string
		var n int
		if err := rows.Scan(&st, &n); err == nil {
			out[st] = n
		}
	}
	return out, rows.Err()
}

func (s *Store) RecentUnusableProspects(hours int) (int, error) {
	var n int
	err := s.db.QueryRow(
		`SELECT COUNT(*) FROM prospects
		 WHERE status = 'new' AND (email = '' OR email_status NOT IN ('verified', 'risky'))
		   AND created_at >= datetime('now', ?)`,
		fmt.Sprintf("-%d hours", hours),
	).Scan(&n)
	return n, err
}

// ── Email Patterns ──

func (s *Store) GetEmailPattern(domain string) (*EmailPattern, error) {
	domain = strings.ToLower(strings.TrimSpace(domain))
	var ep EmailPattern
	err := s.db.QueryRow(
		"SELECT domain, pattern, source, confidence, mx_type, is_catch_all, updated_at FROM email_patterns WHERE domain = ?",
		domain,
	).Scan(&ep.Domain, &ep.Pattern, &ep.Source, &ep.Confidence, &ep.MXType, &ep.IsCatchAll, &ep.UpdatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return &ep, err
}

func (s *Store) SaveEmailPattern(ep EmailPattern) error {
	ep.Domain = strings.ToLower(strings.TrimSpace(ep.Domain))
	_, err := s.db.Exec(`
		INSERT INTO email_patterns (domain, pattern, source, confidence, mx_type, is_catch_all, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(domain) DO UPDATE SET
			pattern = excluded.pattern, source = excluded.source, confidence = excluded.confidence,
			mx_type = excluded.mx_type, is_catch_all = excluded.is_catch_all, updated_at = CURRENT_TIMESTAMP`,
		ep.Domain, ep.Pattern, ep.Source, ep.Confidence, ep.MXType, ep.IsCatchAll,
	)
	return err
}

// ── Campaigns & Outbox ──

func (s *Store) CreateCampaign(c Campaign) (string, error) {
	if c.ID == "" {
		c.ID = NewID()
	}
	if c.Channel == "" {
		c.Channel = "email"
	}
	if c.Status == "" {
		c.Status = "draft"
	}
	_, err := s.db.Exec(
		"INSERT INTO campaigns (id, name, channel, instantly_campaign_id, sequence_json, prospect_ids_json, status) VALUES (?, ?, ?, ?, ?, ?, ?)",
		c.ID, c.Name, c.Channel, c.InstantlyCampaignID, toJSON(c.Sequence), toJSON(c.ProspectIDs), c.Status,
	)
	return c.ID, err
}

func (s *Store) ListCampaigns(status string) ([]Campaign, error) {
	q := "SELECT id, name, channel, instantly_campaign_id, sequence_json, prospect_ids_json, status, created_at FROM campaigns"
	var args []any
	if status != "" {
		q += " WHERE status = ?"
		args = append(args, status)
	}
	q += " ORDER BY created_at DESC"
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Campaign
	for rows.Next() {
		var c Campaign
		var seqJ, pidsJ string
		if err := rows.Scan(&c.ID, &c.Name, &c.Channel, &c.InstantlyCampaignID, &seqJ, &pidsJ, &c.Status, &c.CreatedAt); err != nil {
			return nil, err
		}
		c.Sequence = parseJSON(seqJ, []EmailStep{})
		c.ProspectIDs = parseJSON(pidsJ, []string{})
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) UpdateCampaignStatus(id, status string) error {
	_, err := s.db.Exec("UPDATE campaigns SET status = ? WHERE id = ?", status, id)
	return err
}

func (s *Store) StageOutboxItem(item OutboxItem) (string, bool, error) {
	if item.ID == "" {
		item.ID = NewID()
	}
	if item.Kind == "" {
		item.Kind = "sequence"
	}
	if item.Status == "" {
		item.Status = "pending_review"
	}
	if item.Step <= 0 {
		item.Step = 1
	}
	if item.SendAt == "" {
		item.SendAt = nowUTC()
	}
	res, err := s.db.Exec(`
		INSERT OR IGNORE INTO outbox (
			id, campaign_id, prospect_id, conversation_id, mailbox_id, step, kind,
			to_email, subject, body, status, approved_by, send_at, provider, in_reply_to, thread_ref
		) VALUES (?, ?, ?, ?, ?, ?, ?, LOWER(TRIM(?)), ?, ?, ?, ?, ?, ?, ?, ?)`,
		item.ID, item.CampaignID, item.ProspectID, item.ConversationID, item.MailboxID,
		item.Step, item.Kind, item.ToEmail, item.Subject, item.Body, item.Status,
		item.ApprovedBy, item.SendAt, item.Provider, item.InReplyTo, item.ThreadRef,
	)
	if err != nil {
		return "", false, err
	}
	n, _ := res.RowsAffected()
	return item.ID, n > 0, nil
}

func (s *Store) GetOutbox(status string, limit int) ([]OutboxItem, error) {
	if limit <= 0 {
		limit = 200
	}
	q := `SELECT o.id, o.campaign_id, o.prospect_id, o.conversation_id, COALESCE(o.mailbox_id,''),
	             o.step, o.kind, o.to_email, o.subject, o.body, o.status, COALESCE(o.approved_by,''),
	             COALESCE(o.send_at,''), COALESCE(o.sent_at,''), COALESCE(o.provider,''),
	             COALESCE(o.message_id,''), COALESCE(o.thread_ref,''), COALESCE(o.in_reply_to,''),
	             COALESCE(o.error,''), o.created_at, o.updated_at,
	             COALESCE(p.first_name,''), COALESCE(p.last_name,''), COALESCE(p.company,''), COALESCE(p.title,'')
	      FROM outbox o LEFT JOIN prospects p ON p.id = o.prospect_id`
	var args []any
	if status != "" {
		q += " WHERE o.status = ?"
		args = append(args, status)
	}
	q += " ORDER BY o.created_at DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanOutboxRows(rows)
}

func (s *Store) GetDueApprovedOutbox(limit int) ([]OutboxItem, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.Query(`
		SELECT o.id, o.campaign_id, o.prospect_id, o.conversation_id, COALESCE(o.mailbox_id,''),
		       o.step, o.kind, o.to_email, o.subject, o.body, o.status, COALESCE(o.approved_by,''),
		       COALESCE(o.send_at,''), COALESCE(o.sent_at,''), COALESCE(o.provider,''),
		       COALESCE(o.message_id,''), COALESCE(o.thread_ref,''), COALESCE(o.in_reply_to,''),
		       COALESCE(o.error,''), o.created_at, o.updated_at,
		       COALESCE(p.first_name,''), COALESCE(p.last_name,''), COALESCE(p.company,''), COALESCE(p.title,'')
		FROM outbox o LEFT JOIN prospects p ON p.id = o.prospect_id
		WHERE o.status = 'approved' AND (o.send_at IS NULL OR o.send_at <= ?)
		ORDER BY CASE WHEN o.kind = 'reply' THEN 0 ELSE 1 END, o.send_at ASC
		LIMIT ?`, nowUTC(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanOutboxRows(rows)
}

func scanOutboxRows(rows *sql.Rows) ([]OutboxItem, error) {
	var out []OutboxItem
	for rows.Next() {
		var o OutboxItem
		if err := rows.Scan(
			&o.ID, &o.CampaignID, &o.ProspectID, &o.ConversationID, &o.MailboxID,
			&o.Step, &o.Kind, &o.ToEmail, &o.Subject, &o.Body, &o.Status, &o.ApprovedBy,
			&o.SendAt, &o.SentAt, &o.Provider, &o.MessageID, &o.ThreadRef, &o.InReplyTo,
			&o.Error, &o.CreatedAt, &o.UpdatedAt, &o.FirstName, &o.LastName, &o.Company, &o.Title,
		); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func (s *Store) GetOutboxItem(id string) (*OutboxItem, error) {
	rows, err := s.db.Query(`
		SELECT o.id, o.campaign_id, o.prospect_id, o.conversation_id, COALESCE(o.mailbox_id,''),
		       o.step, o.kind, o.to_email, o.subject, o.body, o.status, COALESCE(o.approved_by,''),
		       COALESCE(o.send_at,''), COALESCE(o.sent_at,''), COALESCE(o.provider,''),
		       COALESCE(o.message_id,''), COALESCE(o.thread_ref,''), COALESCE(o.in_reply_to,''),
		       COALESCE(o.error,''), o.created_at, o.updated_at,
		       COALESCE(p.first_name,''), COALESCE(p.last_name,''), COALESCE(p.company,''), COALESCE(p.title,'')
		FROM outbox o LEFT JOIN prospects p ON p.id = o.prospect_id WHERE o.id = ?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items, err := scanOutboxRows(rows)
	if err != nil || len(items) == 0 {
		return nil, err
	}
	return &items[0], nil
}

func (s *Store) ApproveOutboxItem(id, by string) error {
	_, err := s.db.Exec(
		"UPDATE outbox SET status = 'approved', approved_by = ?, error = '', updated_at = CURRENT_TIMESTAMP WHERE id = ? AND status IN ('pending_review', 'failed')",
		by, id,
	)
	return err
}

func (s *Store) ApproveAllOutbox(by string) (int64, error) {
	res, err := s.db.Exec(
		"UPDATE outbox SET status = 'approved', approved_by = ?, error = '', updated_at = CURRENT_TIMESTAMP WHERE status = 'pending_review'",
		by,
	)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *Store) EditOutboxItem(id, subject, body string) error {
	_, err := s.db.Exec(
		"UPDATE outbox SET subject = ?, body = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?",
		subject, body, id,
	)
	return err
}

func (s *Store) RejectOutboxItem(id, reason string) error {
	_, err := s.db.Exec(
		"UPDATE outbox SET status = 'rejected', error = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?",
		reason, id,
	)
	return err
}

func (s *Store) MarkOutboxSent(id, provider, msgID, threadRef string) error {
	_, err := s.db.Exec(
		"UPDATE outbox SET status = 'sent', sent_at = ?, provider = ?, message_id = ?, thread_ref = ?, error = '', updated_at = CURRENT_TIMESTAMP WHERE id = ?",
		nowUTC(), provider, msgID, threadRef, id,
	)
	return err
}

func (s *Store) MarkOutboxFailed(id, errMsg string) error {
	_, err := s.db.Exec(
		"UPDATE outbox SET status = 'failed', error = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?",
		errMsg, id,
	)
	return err
}

func (s *Store) MoveOutboxBack(id, sendAt, reason string) error {
	_, err := s.db.Exec(
		"UPDATE outbox SET send_at = ?, error = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?",
		sendAt, reason, id,
	)
	return err
}

func (s *Store) CancelOutboxForProspect(prospectID, reason string) (int64, error) {
	res, err := s.db.Exec(
		"UPDATE outbox SET status = 'cancelled', error = ?, updated_at = CURRENT_TIMESTAMP WHERE prospect_id = ? AND status IN ('pending_review', 'approved')",
		reason, prospectID,
	)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *Store) CancelOutboxForCompanyDomain(domain, reason string) (int64, error) {
	domain = strings.ToLower(strings.TrimSpace(domain))
	if domain == "" {
		return 0, nil
	}
	res, err := s.db.Exec(
		`UPDATE outbox SET status = 'cancelled', error = ?, updated_at = CURRENT_TIMESTAMP
		 WHERE status IN ('pending_review', 'approved') AND kind = 'sequence'
		   AND LOWER(to_email) LIKE ?`,
		reason, "%@"+domain,
	)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *Store) CountSentToday(coldOnly bool) (int, error) {
	today := time.Now().Format("2006-01-02")
	q := "SELECT COUNT(*) FROM outbox WHERE status = 'sent' AND date(sent_at, 'localtime') = ?"
	if coldOnly {
		q += " AND kind = 'sequence'"
	}
	var n int
	err := s.db.QueryRow(q, today).Scan(&n)
	return n, err
}

func (s *Store) CountSentTodayByMailbox(mailboxID string, coldOnly bool) (int, error) {
	today := time.Now().Format("2006-01-02")
	q := "SELECT COUNT(*) FROM outbox WHERE status = 'sent' AND COALESCE(mailbox_id,'') = ? AND date(sent_at, 'localtime') = ?"
	if coldOnly {
		q += " AND kind = 'sequence'"
	}
	var n int
	err := s.db.QueryRow(q, mailboxID, today).Scan(&n)
	return n, err
}

func (s *Store) LastSentStepTime(campaignID, prospectID string, step int) (string, error) {
	var sentAt string
	err := s.db.QueryRow(
		"SELECT COALESCE(sent_at,'') FROM outbox WHERE campaign_id = ? AND prospect_id = ? AND step = ? AND status = 'sent'",
		campaignID, prospectID, step,
	).Scan(&sentAt)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return sentAt, err
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
