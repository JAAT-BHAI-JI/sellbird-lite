package agents

import (
	"context"
	"fmt"
	"math/rand"
	"net/url"
	"strings"
	"time"

	"sellbird/internal/config"
	"sellbird/internal/gate"
	"sellbird/internal/mail"
	"sellbird/internal/state"
)

const MaxSendsPerCycle = 8

// SenderReport summarizes staging and draining in one Sender cycle.
type SenderReport struct {
	Staged  int `json:"staged"`
	Sent    int `json:"sent"`
	Skipped int `json:"skipped"`
	Failed  int `json:"failed"`
}

// RunSender stages draft campaigns into the outbox and drains due approved messages safely.
func RunSender(ctx context.Context, home string, store *state.Store, cfg config.SellbirdConfig, env config.EnvConfig) (SenderReport, error) {
	var rep SenderReport
	if !cfg.Channels.Email.Enabled {
		return rep, nil
	}
	if cfg.Channels.Email.Provider == "instantly" && cfg.Channels.Email.RequireApproval {
		return rep, nil
	}
	prov := mail.GetProvider(home, cfg, env)
	if prov == nil || !prov.IsConfigured() {
		return rep, fmt.Errorf("mail provider %q is not configured", cfg.Channels.Email.Provider)
	}

	// 1. Stage draft campaigns into outbox
	drafts, err := store.ListCampaigns("draft")
	if err == nil {
		for _, camp := range drafts {
			if len(camp.Sequence) == 0 || len(camp.ProspectIDs) == 0 {
				continue
			}
			stagedForCamp := 0
			for _, pid := range camp.ProspectIDs {
				p, err := store.GetProspect(pid)
				if err != nil || p == nil || p.Email == "" {
					continue
				}
				if p.Status != "new" && p.Status != "queued" {
					continue
				}
				sched := time.Now().UTC()
				for _, step := range camp.Sequence {
					if step.Step > 1 && !cfg.Channels.Email.FollowUpsEnabled() {
						break
					}
					if step.Step > 1 {
						delay := step.DelayDays
						if delay <= 0 {
							delay = 3
						}
						sched = sched.Add(time.Duration(delay) * 24 * time.Hour)
					}
					status := "pending_review"
					approvedBy := ""
					if !cfg.Channels.Email.RequireApproval {
						status = "approved"
						approvedBy = "autopilot"
					}
					_, inserted, err := store.StageOutboxItem(state.OutboxItem{
						CampaignID: camp.ID,
						ProspectID: p.ID,
						Step:       step.Step,
						Kind:       "sequence",
						ToEmail:    p.Email,
						Subject:    renderMerge(step.Subject, *p),
						Body:       renderMerge(step.Body, *p),
						Status:     status,
						ApprovedBy: approvedBy,
						SendAt:     sched.Format("2006-01-02 15:04:05"),
						Provider:   prov.Name(),
					})
					if err == nil && inserted {
						stagedForCamp++
						rep.Staged++
					}
				}
			}
			if stagedForCamp > 0 {
				_ = store.UpdateCampaignStatus(camp.ID, "active")
			}
		}
	}

	// 2. Check kill switches before draining
	if paused, _ := store.GetSetting("sending_paused"); paused != "" {
		return rep, nil
	}
	if held, _ := store.GetSetting("sends_held"); held != "" {
		return rep, nil
	}

	// 3. Check daily caps (total & cold warmup cap)
	totalToday, _ := store.CountSentToday(false)
	coldToday, _ := store.CountSentToday(true)
	coldCap := cfg.Channels.Email.ColdDailyCap(time.Now())
	maxTotal := cfg.Channels.Email.MaxDailySends

	suppressed, _ := store.SuppressedEntries()
	allDNC := append([]string{}, cfg.Compliance.DoNotContact...)
	allDNC = append(allDNC, suppressed...)

	allowedDomains := collectAllowedDomains(cfg)

	due, err := store.GetDueApprovedOutbox(MaxSendsPerCycle * 3)
	if err != nil {
		return rep, err
	}
	for _, item := range due {
		if ctx.Err() != nil || rep.Sent >= MaxSendsPerCycle {
			break
		}
		if maxTotal > 0 && totalToday >= maxTotal {
			break
		}
		if item.Kind == "sequence" && coldToday >= coldCap {
			rep.Skipped++
			continue
		}

		p, _ := store.GetProspect(item.ProspectID)
		if p != nil && item.Kind == "sequence" {
			if p.Status == "replied" || p.Status == "opted_out" || p.Status == "lost" || p.Status == "meeting" || p.Status == "closed" {
				_, _ = store.CancelOutboxForProspect(p.ID, "prospect status: "+p.Status)
				rep.Skipped++
				continue
			}
		}

		// Follow-up min 24h spacing after prior step
		if item.Kind == "sequence" && item.Step > 1 {
			if prevSent, _ := store.LastSentStepTime(item.CampaignID, item.ProspectID, item.Step-1); prevSent == "" {
				rep.Skipped++
				continue
			} else if t, err := time.Parse("2006-01-02 15:04:05", prevSent); err == nil {
				if time.Since(t) < 24*time.Hour {
					rep.Skipped++
					continue
				}
			}
		}

		// Send window check for cold email
		if item.Kind == "sequence" && cfg.Channels.Email.SendWindow != nil {
			if !inSendWindow(*cfg.Channels.Email.SendWindow, p, cfg.Usage.QuietHours.Timezone) {
				rep.Skipped++
				continue
			}
		}

		// Optional Precleared check on cold email
		if item.Kind == "sequence" && cfg.Compliance.Precleared.Enabled {
			country := cfg.Compliance.Precleared.ProspectCountry
			compName, recName := "", ""
			if p != nil {
				compName = p.Company
				recName = p.FullName()
			}
			ok, reason := mail.PreclearedCheck(ctx, store, cfg, env, item.ToEmail, country, compName, recName)
			if !ok {
				_ = store.MoveOutboxBack(item.ID, time.Now().UTC().Add(6*time.Hour).Format("2006-01-02 15:04:05"), "precleared: "+reason)
				rep.Skipped++
				continue
			}
		}

		bodyToSend := item.Body
		if item.Kind == "sequence" {
			bodyToSend = config.AppendComplianceFooter(bodyToSend, cfg)
		}

		if item.ApprovedBy == "autopilot" {
			if hold := gate.AutopilotReview(bodyToSend, allowedDomains, cfg.Channels.Email.PhoneNumbers); hold != "" {
				_, _ = store.DB().Exec("UPDATE outbox SET status='pending_review', error=?, updated_at=CURRENT_TIMESTAMP WHERE id=?", hold, item.ID)
				rep.Skipped++
				continue
			}
		}

		pEmail, pEmailStatus := item.ToEmail, "verified"
		if p != nil {
			pEmail, pEmailStatus = p.Email, p.EmailStatus
		}
		chk := gate.PreSendCheck(item.ToEmail, item.Subject, bodyToSend, pEmail, pEmailStatus, cfg.Channels.Email.SendToRisky, item.Kind, cfg.Compliance.PostalAddress, allDNC)
		if !chk.OK {
			_ = store.MarkOutboxFailed(item.ID, strings.Join(chk.Reasons, "; "))
			rep.Failed++
			continue
		}

		res := prov.SendEmail(ctx, item.ToEmail, item.Subject, bodyToSend, item.ThreadRef, item.InReplyTo)
		if !res.OK {
			_ = store.MarkOutboxFailed(item.ID, res.Error)
			rep.Failed++
			continue
		}

		_ = store.MarkOutboxSent(item.ID, prov.Name(), res.MessageID, res.ThreadRef)
		rep.Sent++
		totalToday++
		if item.Kind == "sequence" {
			coldToday++
			if p != nil && (p.Status == "new" || p.Status == "queued") {
				_ = store.UpdateProspectStatus(p.ID, "contacted")
			}
		}
		if rep.Sent < MaxSendsPerCycle {
			jitter := time.Duration(3+rand.Intn(6)) * time.Second
			select {
			case <-ctx.Done():
				return rep, nil
			case <-time.After(jitter):
			}
		}
	}
	_ = store.LogAction("sender_run", "sender", rep)
	return rep, nil
}

func renderMerge(tmpl string, p state.Prospect) string {
	r := strings.NewReplacer(
		"{{first_name}}", p.FirstName,
		"{{last_name}}", p.LastName,
		"{{company}}", p.Company,
		"{{title}}", p.Title,
	)
	return r.Replace(tmpl)
}

func collectAllowedDomains(cfg config.SellbirdConfig) []string {
	out := append([]string{}, cfg.Channels.Email.LinkDomains...)
	if at := strings.LastIndex(cfg.Persona.Email, "@"); at > 0 {
		out = append(out, cfg.Persona.Email[at+1:])
	}
	if cfg.Product.Offer.BookingURL != "" {
		if u, err := url.Parse(cfg.Product.Offer.BookingURL); err == nil && u.Hostname() != "" {
			out = append(out, u.Hostname())
		}
	}
	return out
}

func inSendWindow(w config.SendWindowConfig, p *state.Prospect, fallbackTZ string) bool {
	tzName := fallbackTZ
	if w.RecipientTimezone && p != nil && p.Timezone != "" {
		tzName = p.Timezone
	}
	if tzName == "" {
		tzName = "UTC"
	}
	loc, err := time.LoadLocation(tzName)
	if err != nil {
		loc = time.UTC
	}
	now := time.Now().In(loc)
	if w.WeekdaysOnly && (now.Weekday() == time.Saturday || now.Weekday() == time.Sunday) {
		return false
	}
	cur := now.Format("15:04")
	return cur >= w.Start && cur <= w.End
}
