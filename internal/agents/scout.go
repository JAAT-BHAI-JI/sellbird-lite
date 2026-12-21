// Package agents implements Sellbird'\''s autonomous sales agents: Scout, Writer, Sender, and Handler.
package agents

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"strings"

	"sellbird/internal/brain"
	"sellbird/internal/collectors"
	"sellbird/internal/config"
	"sellbird/internal/gate"
	"sellbird/internal/state"
	"sellbird/internal/verify"
)

// ScoutReport summarizes one Scout cycle.
type ScoutReport struct {
	CompaniesChecked int `json:"companies_checked"`
	ProspectsAdded   int `json:"prospects_added"`
	VerifiedEmails   int `json:"verified_emails"`
	Scored           int `json:"scored"`
}

// RunScout profiles pending companies, finds decision-makers, verifies emails, and scores ICP fit.
func RunScout(ctx context.Context, home string, store *state.Store, br *brain.Brain, cfg config.SellbirdConfig, env config.EnvConfig, embedded embed.FS) (ScoutReport, error) {
	var rep ScoutReport

	// 1. Profile any unprofiled companies first (free HTTP pass)
	if toProfile, err := store.CompaniesNeedingProfile(25, 90); err == nil && len(toProfile) > 0 {
		_, _, _ = collectors.ProfileCompanies(ctx, store, toProfile, cfg, env)
	}

	// 2. If still no companies needing prospects, run free OSM discovery
	companies, err := store.CompaniesNeedingProspects(12)
	if err != nil {
		return rep, err
	}
	if len(companies) == 0 {
		_, _ = collectors.RunDiscovery(ctx, store, cfg, env, "osm", nil, 0, false)
		companies, _ = store.CompaniesNeedingProspects(12)
	}
	if len(companies) == 0 {
		return rep, nil
	}

	confirmed, _ := store.ConfirmedSignalCodes()
	var toScore []state.Prospect

	for _, comp := range companies {
		if ctx.Err() != nil {
			break
		}
		rep.CompaniesChecked++
		_ = store.StampProspectsChecked(comp.ID)

		if comp.Domain != "" && gate.DoNotContactDomainMatch(comp.Domain, cfg.Compliance.DoNotContact) != "" {
			continue
		}
		baseURL := comp.Website
		if baseURL == "" && comp.Domain != "" {
			baseURL = "https://" + comp.Domain
		}
		people, siteEmails := collectors.FindPeopleOnSiteWithEnv(ctx, baseURL, env)

		addedForComp := 0
		for _, person := range people {
			em := person.Email
			emailStatus := ""
			if em != "" {
				mx := verify.LookupMX(comp.Domain)
				emailStatus = verify.VerifyAddress(ctx, env, em, mx, verify.ClassifyMX(mx))
			} else if comp.Domain != "" {
				res := verify.FindAndVerifyEmail(ctx, store, env, person.FirstName, person.LastName, comp.Domain, siteEmails)
				em = res.Email
				emailStatus = res.Status
			}
			if em != "" && gate.DoNotContactMatch(em, cfg.Compliance.DoNotContact) != "" {
				continue
			}
			p := state.Prospect{
				CompanyID:     comp.ID,
				FirstName:     person.FirstName,
				LastName:      person.LastName,
				Email:         em,
				EmailVerified: emailStatus == "verified",
				EmailStatus:   emailStatus,
				Title:         person.Title,
				Source:        person.Source,
				SourceURL:     person.EvidenceURL,
				Status:        "new",
				Company:       comp.Name,
				Industry:      comp.Industry,
				CompanySize:   comp.CompanySize,
				Score:         65,
			}
			if person.IsOwner {
				p.Seniority = "c_suite"
				p.Score = 75
			}
			pid, isNew, err := store.UpsertProspect(p)
			if err != nil {
				continue
			}
			p.ID = pid
			if isNew {
				rep.ProspectsAdded++
				addedForComp++
				toScore = append(toScore, p)
			}
			if emailStatus == "verified" {
				rep.VerifiedEmails++
			}
			if confirmed["DECISION_MAKER_FOUND"] {
				_, _ = store.AddObservations([]state.Observation{{
					CompanyID: comp.ID, ProspectID: pid, SignalCode: "DECISION_MAKER_FOUND",
					Collector: "people", ValueText: p.FullName() + " (" + p.Title + ")",
					Confidence: 0.9, EvidenceURL: person.EvidenceURL,
				}}, "")
			}
			if addedForComp >= 3 {
				break
			}
		}

		// Company inbox fallback if no named person found
		if addedForComp == 0 && len(siteEmails) > 0 {
			for _, em := range siteEmails {
				if gate.DoNotContactMatch(em, cfg.Compliance.DoNotContact) != "" {
					continue
				}
				mx := verify.LookupMX(comp.Domain)
				st := verify.VerifyAddress(ctx, env, em, mx, verify.ClassifyMX(mx))
				p := state.Prospect{
					CompanyID:     comp.ID,
					Email:         em,
					EmailVerified: st == "verified",
					EmailStatus:   st,
					Title:         "Team",
					Source:        "company_inbox",
					SourceURL:     baseURL,
					Status:        "new",
					Company:       comp.Name,
					Industry:      comp.Industry,
					Score:         45,
				}
				pid, isNew, err := store.UpsertProspect(p)
				if err == nil && isNew {
					p.ID = pid
					rep.ProspectsAdded++
					toScore = append(toScore, p)
					if confirmed["COMPANY_INBOX_ONLY"] {
						_, _ = store.AddObservations([]state.Observation{{
							CompanyID: comp.ID, ProspectID: pid, SignalCode: "COMPANY_INBOX_ONLY",
							Collector: "people", ValueText: em, Confidence: 1.0, EvidenceURL: baseURL,
						}}, "")
					}
					break
				}
			}
		}
	}

	// 3. Score and personalize newly found prospects via Brain (optional if Brain fails)
	if len(toScore) > 0 && br != nil && br.PausedReason() == "" {
		scored := scoreProspectsBatch(ctx, home, store, br, cfg, embedded, toScore)
		rep.Scored = scored
	}
	_ = store.LogAction("scout_run", "scout", rep)
	return rep, nil
}

func scoreProspectsBatch(ctx context.Context, home string, store *state.Store, br *brain.Brain, cfg config.SellbirdConfig, embedded embed.FS, prospects []state.Prospect) int {
	tmpl := brain.LoadKnowledge(home, "prompts", "scout", embedded)
	if tmpl == "" {
		tmpl = "Score each prospect 1-100 for ICP fit and write a 1-2 sentence personalization note. Return JSON array [{id, score, personalization_notes}]."
	}
	rendered := brain.Render(tmpl, map[string]string{
		"industries":   strings.Join(cfg.ICP.Industries, ", "),
		"company_size": cfg.ICP.CompanySize,
		"geography":    strings.Join(cfg.ICP.Geography, ", "),
		"titles":       strings.Join(cfg.ICP.Titles, ", "),
	})
	type inputRow struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Title   string `json:"title"`
		Company string `json:"company"`
		Email   string `json:"email"`
		Source  string `json:"source"`
	}
	var batch []inputRow
	for _, p := range prospects {
		batch = append(batch, inputRow{
			ID: p.ID, Name: p.FullName(), Title: p.Title, Company: p.Company, Email: p.Email, Source: p.Source,
		})
	}
	jb, _ := json.Marshal(batch)
	prompt := rendered + "\n\n" + brain.UntrustedRule + "\n\nProspects:\n" + brain.Fence("prospects", string(jb)) +
		"\n\nReturn ONLY a JSON array of objects: [{\"id\":\"...\",\"score\":75,\"personalization_notes\":\"...\"}]."

	var results []struct {
		ID                   string `json:"id"`
		Score                int    `json:"score"`
		PersonalizationNotes string `json:"personalization_notes"`
	}
	if err := br.ThinkJSON(ctx, prompt, "scout", "score_batch", &results); err != nil {
		return 0
	}
	count := 0
	for _, r := range results {
		if r.ID == "" {
			continue
		}
		if r.Score < 1 {
			r.Score = 1
		}
		if r.Score > 100 {
			r.Score = 100
		}
		if err := store.UpdateProspectScore(r.ID, r.Score, fmt.Sprintf("%s", r.PersonalizationNotes)); err == nil {
			count++
		}
	}
	return count
}
