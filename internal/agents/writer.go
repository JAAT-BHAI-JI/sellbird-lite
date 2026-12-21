package agents

import (
	"context"
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"sellbird/internal/brain"
	"sellbird/internal/config"
	"sellbird/internal/gate"
	"sellbird/internal/state"
)

const (
	FirstEmailMaxWords = 60
	FollowUpMaxWords   = 50
	BreakupMaxWords    = 30
)

// WriterReport summarizes one Writer cycle.
type WriterReport struct {
	Drafted   int `json:"drafted"`
	Campaigns int `json:"campaigns"`
	Skipped   int `json:"skipped"`
}

// RunWriter drafts personalized email sequences for writable new prospects using
// all repo skills (email_frameworks, signal_playbook, offer_strategy, selling_to_startups)
// plus automatic style-critique rewriting when a draft breaks Sellbird's cold-email rules.
func RunWriter(ctx context.Context, home string, store *state.Store, br *brain.Brain, cfg config.SellbirdConfig, embedded embed.FS) (WriterReport, error) {
	var rep WriterReport
	if br == nil || br.PausedReason() != "" {
		return rep, fmt.Errorf("brain unavailable")
	}
	prospects, err := store.NewWritableProspects(cfg.Channels.Email.SendToRisky, cfg.Channels.Email.MinWriteScore, 8)
	if err != nil || len(prospects) == 0 {
		return rep, err
	}

	writerPrompt := brain.LoadKnowledge(home, "prompts", "writer", embedded)
	productKnowledge := brain.LoadKnowledge(home, "skills", "product_knowledge", embedded)
	emailFrameworks := brain.LoadKnowledge(home, "skills", "email_frameworks", embedded)
	signalPlaybook := brain.LoadKnowledge(home, "skills", "signal_playbook", embedded)
	offerStrategy := brain.LoadKnowledge(home, "skills", "offer_strategy", embedded)
	startupPlaybook := brain.LoadKnowledge(home, "skills", "selling_to_startups", embedded)

	var customRules string
	if cfg.Writer.EmailRules != "" {
		p := cfg.Writer.EmailRules
		if !filepath.IsAbs(p) {
			p = filepath.Join(home, p)
		}
		if b, err := os.ReadFile(p); err == nil {
			customRules = string(b)
		}
	}

	seqLen := cfg.Writer.SequenceLength
	if seqLen <= 0 {
		seqLen = 3
	}
	if !cfg.Channels.Email.FollowUpsEnabled() {
		seqLen = 1
	}

	systemCtx := brain.Render(writerPrompt, map[string]string{
		"persona_company":     cfg.Persona.Company,
		"persona_name":        cfg.Persona.Name,
		"persona_role":        cfg.Persona.Role,
		"persona_tone":        cfg.Persona.Tone,
		"product_name":        cfg.Product.Name,
		"product_description": cfg.Product.Description,
		"product_benefits":    "- " + strings.Join(cfg.Product.KeyBenefits, "\n- "),
		"product_pricing":     cfg.Product.Pricing,
	})

	for _, p := range prospects {
		if ctx.Err() != nil {
			break
		}
		facts := buildProspectFacts(store, p)
		offerNote := "No entry offer set; end with one easy, low-friction question about the problem."
		if strings.TrimSpace(cfg.Product.Offer.Entry) != "" {
			offerNote = "YOUR OFFER for Email 1: " + strings.TrimSpace(cfg.Product.Offer.Entry)
		}

		var prompt strings.Builder
		prompt.WriteString(systemCtx)
		if productKnowledge != "" {
			prompt.WriteString("\n\nPRODUCT KNOWLEDGE:\n" + productKnowledge)
		}
		if emailFrameworks != "" {
			prompt.WriteString("\n\nCOLD EMAIL FRAMEWORKS & RULES:\n" + truncateSkill(emailFrameworks, 4000))
		}
		if sigGuide := selectSignalGuidance(signalPlaybook, facts); sigGuide != "" {
			prompt.WriteString("\n\nSIGNAL ANGLE PLAYBOOK:\n" + sigGuide)
		}
		if isStartupProspect(facts) && startupPlaybook != "" {
			prompt.WriteString("\n\nSTARTUP FOUNDER PLAYBOOK:\n" + truncateSkill(startupPlaybook, 2500))
		}
		if offerStrategy != "" && cfg.Product.Offer.Entry != "" {
			prompt.WriteString("\n\nOFFER STRATEGY:\n" + truncateSkill(offerStrategy, 1500))
		}
		if customRules != "" {
			prompt.WriteString("\n\nOPERATOR EMAIL RULES (override style where different):\n" + customRules)
		}
		prompt.WriteString("\n\n" + offerNote)
		prompt.WriteString("\n\n" + brain.UntrustedRule)
		prompt.WriteString("\n\nPROSPECT:\n")
		prompt.WriteString(fmt.Sprintf("Name: %s\nTitle: %s\nCompany: %s\n", p.FullName(), p.Title, p.Company))
		prompt.WriteString("FACTS:\n" + brain.Fence("facts", facts))
		prompt.WriteString(fmt.Sprintf("\n\nWrite a %d-email sequence for this exact prospect (no merge tags like {{first_name}}, zero links in email 1, aim 25-45 words for email 1, <=50 for follow-ups, <=30 for breakup). Return ONLY raw JSON: {\"steps\":[{\"step\":1,\"subject\":\"...\",\"body\":\"...\",\"delay_days\":0}]}", seqLen))

		var out struct {
			Steps []state.EmailStep `json:"steps"`
		}
		if err := br.ThinkJSON(ctx, prompt.String(), "writer", "draft_sequence", &out); err != nil || len(out.Steps) == 0 {
			rep.Skipped++
			continue
		}

		cleanSteps, ok := validateOrRewriteSteps(ctx, br, cfg, p, out.Steps)
		if !ok || len(cleanSteps) == 0 {
			rep.Skipped++
			continue
		}
		campName := fmt.Sprintf("%s - %s", p.Company, p.FullName())
		if _, err := store.CreateCampaign(state.Campaign{
			Name:        campName,
			Channel:     "email",
			Sequence:    cleanSteps,
			ProspectIDs: []string{p.ID},
			Status:      "draft",
		}); err == nil {
			_ = store.UpdateProspectStatus(p.ID, "queued")
			rep.Campaigns++
			rep.Drafted += len(cleanSteps)
		}
	}
	_ = store.LogAction("writer_run", "writer", rep)
	return rep, nil
}

func validateOrRewriteSteps(ctx context.Context, br *brain.Brain, cfg config.SellbirdConfig, p state.Prospect, steps []state.EmailStep) ([]state.EmailStep, bool) {
	total := len(steps)
	var clean []state.EmailStep
	for i, st := range steps {
		st.Step = i + 1
		if st.Step > 1 && st.DelayDays <= 0 {
			if st.Step == 2 {
				st.DelayDays = 3
			} else {
				st.DelayDays = 4
			}
		}
		maxWords := FollowUpMaxWords
		if st.Step == 1 {
			maxWords = FirstEmailMaxWords
		} else if st.Step == total && total >= 3 {
			maxWords = BreakupMaxWords
		}

		st.Subject = gate.Tidy(st.Subject)
		st.Body = gate.Tidy(st.Body)

		probs := gate.StyleProblems(st.Subject, st.Body, maxWords)
		if len(probs) > 0 && br != nil {
			// Single rewrite attempt fixing exact style violations
			rewritePrompt := fmt.Sprintf(
				"Fix these cold email rule violations (%s) while keeping the exact same facts and offer. "+
					"Aim under %d words, plain text only, no dashes between words, no exclamation marks, 1 question max, lowercase 2-4 word subject, no sign-off name.\n"+
					"Subject: %s\nBody:\n%s\nReturn ONLY JSON: {\"subject\":\"...\",\"body\":\"...\"}",
				strings.Join(probs, "; "), maxWords, st.Subject, st.Body,
			)
			var rw struct {
				Subject string `json:"subject"`
				Body    string `json:"body"`
			}
			if err := br.ThinkJSON(ctx, rewritePrompt, "writer", "rewrite_style", &rw); err == nil && rw.Body != "" {
				st.Subject = gate.Tidy(rw.Subject)
				st.Body = gate.Tidy(rw.Body)
			}
		}

		if cfg.Persona.Name != "" && !strings.HasSuffix(strings.TrimSpace(st.Body), cfg.Persona.Name) {
			st.Body = strings.TrimSpace(st.Body) + "\n\n" + cfg.Persona.Name
		}
		chk := gate.PreSendCheck(p.Email, st.Subject, st.Body, p.Email, p.EmailStatus, cfg.Channels.Email.SendToRisky, "sequence", "", cfg.Compliance.DoNotContact)
		if !chk.OK {
			return nil, false
		}
		clean = append(clean, st)
	}
	return clean, true
}

func selectSignalGuidance(playbook, facts string) string {
	if playbook == "" {
		return ""
	}
	low := strings.ToLower(facts)
	var picked []string
	sections := strings.Split(playbook, "\n### ")
	for i, sec := range sections {
		if i == 0 {
			picked = append(picked, sec)
			continue
		}
		ls := strings.ToLower(sec)
		if (strings.Contains(ls, "hiring") && (strings.Contains(low, "hiring") || strings.Contains(low, "role"))) ||
			(strings.Contains(ls, "tech-stack") && (strings.Contains(low, "tools") || strings.Contains(low, "shopify") || strings.Contains(low, "wordpress") || strings.Contains(low, "hubspot"))) ||
			(strings.Contains(ls, "funding") && (strings.Contains(low, "funding") || strings.Contains(low, "yc") || strings.Contains(low, "accelerator"))) ||
			(strings.Contains(ls, "search-rank") && (strings.Contains(low, "serp_rank") || strings.Contains(low, "maps_rank"))) {
			picked = append(picked, "### "+sec)
		}
	}
	return truncateSkill(strings.Join(picked, "\n\n"), 2500)
}

func isStartupProspect(facts string) bool {
	low := strings.ToLower(facts)
	return strings.Contains(low, "yc_backed") || strings.Contains(low, "accelerator") || strings.Contains(low, "recent_funding")
}

func truncateSkill(s string, maxChars int) string {
	if len(s) <= maxChars {
		return s
	}
	return s[:maxChars]
}

func buildProspectFacts(store *state.Store, p state.Prospect) string {
	var lines []string
	if p.Company != "" {
		lines = append(lines, "Company: "+p.Company)
	}
	if p.Industry != "" {
		lines = append(lines, "Industry: "+p.Industry)
	}
	if p.PersonalizationNotes != "" {
		lines = append(lines, "Angle: "+p.PersonalizationNotes)
	}
	if p.CompanyID != "" {
		if comp, err := store.GetCompany(p.CompanyID); err == nil && comp != nil {
			if comp.Location != "" {
				lines = append(lines, "Location: "+comp.Location)
			}
			if comp.Description != "" {
				lines = append(lines, "Description: "+comp.Description)
			}
			if len(comp.TechStack) > 0 {
				lines = append(lines, "Tools detected: "+strings.Join(comp.TechStack, ", "))
			}
		}
		if obs, err := store.GetCompanyObservations(p.CompanyID); err == nil {
			for _, o := range obs {
				if o.ValueText != "" {
					lines = append(lines, fmt.Sprintf("%s: %s", o.SignalCode, o.ValueText))
				} else if o.ValueNum != nil && *o.ValueNum != 0 {
					lines = append(lines, fmt.Sprintf("%s: %.0f", o.SignalCode, *o.ValueNum))
				}
			}
		}
	}
	return strings.Join(lines, "\n")
}
