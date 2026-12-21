package agents

import (
	"context"
	"embed"
	"fmt"
	"regexp"
	"strings"
	"time"

	"sellbird/internal/brain"
	"sellbird/internal/config"
	"sellbird/internal/gate"
	"sellbird/internal/mail"
	"sellbird/internal/state"
)

// HandlerReport summarizes one reply-handling pass.
type HandlerReport struct {
	Fetched   int `json:"fetched"`
	OptOuts   int `json:"opt_outs"`
	Bounces   int `json:"bounces"`
	Drafted   int `json:"drafted"`
	Escalated int `json:"escalated"`
	FormLeads int `json:"form_leads"`
}

var hardOptOutPatterns = []string{
	"unsubscribe", "opt out", "opt-out", "remove me", "take me off",
	"stop emailing", "stop contacting", "stop sending", "do not contact",
	"do not email", "don't contact", "don't email", "never contact",
	"delete my info", "delete my data", "no thanks", "no thank you",
	"no gracias", "darme de baja", "non merci", "désabonner", "הסר", "הסירו אותי",
}

var bounceAddrRe = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)

// RunHandler reads unread replies, handles bounces/opt-outs/form leads, and drafts responses
// guided by Sellbird's objection_handling, sales_methodology, and lead_qualification skills.
func RunHandler(ctx context.Context, home string, store *state.Store, br *brain.Brain, cfg config.SellbirdConfig, env config.EnvConfig, embedded embed.FS) (HandlerReport, error) {
	var rep HandlerReport
	prov := mail.GetProvider(home, cfg, env)
	if prov == nil || !prov.IsConfigured() {
		return rep, nil
	}
	msgs, err := prov.FetchReplies(ctx)
	if err != nil {
		_ = store.SetSetting("sends_held", "couldn't read replies: "+err.Error())
		return rep, err
	}
	_ = store.DeleteSetting("sends_held")

	for _, m := range msgs {
		if ctx.Err() != nil {
			break
		}
		if m.ID != "" {
			if done, _ := store.IsReplyProcessed(m.ID); done {
				continue
			}
		}
		rep.Fetched++

		// 1. Bounce handling + kill switch
		if m.IsBounce {
			rep.Bounces++
			handleBounce(store, cfg, m)
			if m.ID != "" {
				_ = store.MarkReplyProcessed(m.ID)
			}
			continue
		}

		// 2. Inbound web form lead capture
		if isFormSender(m.FromEmail, cfg.Inbound.FormSenders) {
			rep.FormLeads++
			_, _ = store.AddLead(state.Lead{
				Source:   "form",
				Via:      m.FromEmail,
				FormName: m.Subject,
				Message:  m.Body,
				DedupKey: m.ID,
			})
			if m.ID != "" {
				_ = store.MarkReplyProcessed(m.ID)
			}
			continue
		}

		p, _ := store.GetProspectByEmail(m.FromEmail)
		if p == nil {
			if m.ID != "" {
				_ = store.MarkReplyProcessed(m.ID)
			}
			continue
		}

		convo, _ := store.GetConversationByProspect(p.ID)
		if convo == nil {
			convo = &state.Conversation{
				ProspectID: p.ID,
				Channel:    "email",
				Stage:      "initial_outreach",
				Status:     "open",
			}
		}
		convo.Thread = append(convo.Thread, state.Message{
			Sender:    "prospect",
			Content:   m.Body,
			Timestamp: time.Now().UTC().Format(time.RFC3339),
		})

		// 3. Deterministic opt-out check BEFORE any LLM call
		if isDeterministicOptOut(m.Body) {
			rep.OptOuts++
			_ = store.UpdateProspectStatus(p.ID, "opted_out")
			_ = store.SetProspectStage(p.ID, "lost", "sellbird", "opted out")
			_ = store.AddSuppression("email", p.Email, "opt_out", "reply")
			_, _ = store.CancelOutboxForProspect(p.ID, "prospect opted out")
			convo.Intent = "unsubscribe"
			convo.Status = "closed"
			_, _ = store.UpsertConversation(*convo)
			if m.ID != "" {
				_ = store.MarkReplyProcessed(m.ID)
			}
			continue
		}

		// Stop cold follow-ups immediately when a real reply arrives
		_, _ = store.CancelOutboxForProspect(p.ID, "prospect replied")

		if br == nil || br.PausedReason() != "" {
			convo.Status = "needs_human"
			_, _ = store.UpsertConversation(*convo)
			continue
		}

		intent, replyBody := classifyAndDraftReply(ctx, home, br, cfg, embedded, *p, *convo, m.Body)
		convo.Intent = intent
		switch intent {
		case "unsubscribe":
			rep.OptOuts++
			_ = store.UpdateProspectStatus(p.ID, "opted_out")
			_ = store.SetProspectStage(p.ID, "lost", "sellbird", "opted out")
			_ = store.AddSuppression("email", p.Email, "opt_out", "reply")
			convo.Status = "closed"
		case "not_interested":
			_ = store.UpdateProspectStatus(p.ID, "lost")
			_ = store.SetProspectStage(p.ID, "lost", "sellbird", "not interested")
			convo.Status = "closed"
		case "ooo":
			convo.Status = "open"
		case "escalate":
			rep.Escalated++
			convo.Status = "needs_human"
		default:
			_ = store.UpdateProspectStatus(p.ID, "replied")
			_ = store.SetProspectStage(p.ID, "talking", "sellbird", "reply intent: "+intent)
			if strings.TrimSpace(replyBody) != "" {
				replyBody = gate.Tidy(replyBody)
				if cfg.Persona.Name != "" && !strings.HasSuffix(strings.TrimSpace(replyBody), cfg.Persona.Name) {
					replyBody = strings.TrimSpace(replyBody) + "\n\n" + cfg.Persona.Name
				}
				subj := m.Subject
				if !strings.HasPrefix(strings.ToLower(subj), "re:") {
					subj = "Re: " + subj
				}
				status := "pending_review"
				approvedBy := ""
				if !cfg.Channels.Email.RequireApproval {
					status = "approved"
					approvedBy = "autopilot"
				}
				_, inserted, err := store.StageOutboxItem(state.OutboxItem{
					ProspectID:     p.ID,
					ConversationID: convo.ID,
					Kind:           "reply",
					ToEmail:        p.Email,
					Subject:        subj,
					Body:           replyBody,
					Status:         status,
					ApprovedBy:     approvedBy,
					InReplyTo:      m.MessageID,
					ThreadRef:      m.ThreadRef,
					Provider:       prov.Name(),
				})
				if err == nil && inserted {
					rep.Drafted++
				}
				convo.Thread = append(convo.Thread, state.Message{
					Sender:    "sellbird",
					Content:   replyBody,
					Timestamp: time.Now().UTC().Format(time.RFC3339),
				})
			}
			convo.Status = "replied"
		}
		_, _ = store.UpsertConversation(*convo)
		if m.ID != "" {
			_ = store.MarkReplyProcessed(m.ID)
		}
	}
	_ = store.LogAction("handler_run", "handler", rep)
	return rep, nil
}

func handleBounce(store *state.Store, cfg config.SellbirdConfig, m mail.InboundMessage) {
	for _, cand := range bounceAddrRe.FindAllString(m.Body, 10) {
		cand = strings.ToLower(cand)
		if cand == strings.ToLower(cfg.Persona.Email) || strings.Contains(cand, "mailer-daemon") {
			continue
		}
		if p, _ := store.GetProspectByEmail(cand); p != nil {
			_ = store.UpdateProspectEmailStatus(p.ID, p.Email, "invalid")
			_ = store.UpdateProspectStatus(p.ID, "bounced")
			_ = store.SetProspectStage(p.ID, "lost", "sellbird", "bounced")
			_, _ = store.CancelOutboxForProspect(p.ID, "address bounced")
			_ = store.AddSuppression("email", p.Email, "bounce", "dsn")
			break
		}
	}
	var sentCount, bounceCount int
	_ = store.DB().QueryRow("SELECT COUNT(*) FROM outbox WHERE status = 'sent'").Scan(&sentCount)
	_ = store.DB().QueryRow("SELECT COUNT(*) FROM prospects WHERE status = 'bounced'").Scan(&bounceCount)
	maxRate := cfg.Channels.Email.MaxBounceRate
	if maxRate > 0 && sentCount >= 10 && float64(bounceCount)/float64(sentCount) > maxRate {
		_ = store.SetSetting("sending_paused", fmt.Sprintf("Bounce rate %.1f%% exceeded %.1f%% limit", 100*float64(bounceCount)/float64(sentCount), 100*maxRate))
	}
}

func isFormSender(from string, senders []string) bool {
	low := strings.ToLower(strings.TrimSpace(from))
	for _, s := range senders {
		if strings.EqualFold(low, strings.TrimSpace(s)) {
			return true
		}
	}
	return false
}

func isDeterministicOptOut(body string) bool {
	low := strings.ToLower(strings.TrimSpace(body))
	if low == "stop" || low == "unsubscribe" || low == "remove" {
		return true
	}
	for _, pat := range hardOptOutPatterns {
		if strings.Contains(low, pat) {
			return true
		}
	}
	return false
}

func classifyAndDraftReply(ctx context.Context, home string, br *brain.Brain, cfg config.SellbirdConfig, embedded embed.FS, p state.Prospect, convo state.Conversation, latestReply string) (string, string) {
	tmpl := brain.LoadKnowledge(home, "prompts", "handler", embedded)
	productKnowledge := brain.LoadKnowledge(home, "skills", "product_knowledge", embedded)
	objSkill := brain.LoadKnowledge(home, "skills", "objection_handling", embedded)
	salesSkill := brain.LoadKnowledge(home, "skills", "sales_methodology", embedded)
	qualSkill := brain.LoadKnowledge(home, "skills", "lead_qualification", embedded)

	booking := fmt.Sprintf("Goal: %s | Method: %s | URL: %s | Duration: %s",
		cfg.Product.Offer.Goal, cfg.Product.Offer.BookingMethod, cfg.Product.Offer.BookingURL, cfg.Product.Offer.MeetingDuration)
	rendered := brain.Render(tmpl, map[string]string{
		"stage":   convo.Stage,
		"booking": booking,
	})
	var prompt strings.Builder
	prompt.WriteString(rendered)
	prompt.WriteString("\n\nPRODUCT:\n" + cfg.Product.Name + " - " + cfg.Product.Description + "\nPricing: " + cfg.Product.Pricing)
	if productKnowledge != "" {
		prompt.WriteString("\n" + truncateSkill(productKnowledge, 2000))
	}
	if objSkill != "" {
		prompt.WriteString("\n\nOBJECTION HANDLING (LAARC & GUARDRAILS):\n" + truncateSkill(objSkill, 2000))
	}
	if salesSkill != "" {
		prompt.WriteString("\n\nSALES METHODOLOGY:\n" + truncateSkill(salesSkill, 1200))
	}
	if qualSkill != "" {
		prompt.WriteString("\n\nQUALIFICATION:\n" + truncateSkill(qualSkill, 1000))
	}
	prompt.WriteString("\n\n" + brain.UntrustedRule)
	prompt.WriteString(fmt.Sprintf("\n\nPROSPECT: %s (%s at %s)\nLATEST REPLY:\n%s", p.FullName(), p.Title, p.Company, brain.Fence("reply", latestReply)))
	prompt.WriteString("\n\nClassify intent as one of: accepted_offer, interested, objection, question, wrong_person, not_interested, ooo, unsubscribe, escalate. " +
		"If an automated reply is appropriate, write a concise plain-text body (< 100 words, no dashes between words, no exclamation marks, 1 CTA max). Return ONLY raw JSON: {\"intent\":\"...\",\"reply\":\"...\"}")

	var res struct {
		Intent string `json:"intent"`
		Reply  string `json:"reply"`
	}
	if err := br.ThinkJSON(ctx, prompt.String(), "handler", "reply", &res); err != nil {
		return "escalate", ""
	}
	if res.Intent == "" {
		res.Intent = "escalate"
	}
	return strings.ToLower(strings.TrimSpace(res.Intent)), res.Reply
}
