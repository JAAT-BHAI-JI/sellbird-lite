// Package loop implements Sellbird'\''s main autonomous heartbeat loop, quiet hours, and deterministic action scheduler.
package loop

import (
	"context"
	"embed"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"sellbird/internal/agents"
	"sellbird/internal/brain"
	"sellbird/internal/collectors"
	"sellbird/internal/config"
	"sellbird/internal/state"
)

// InQuietHours reports whether local time in usage.quiet_hours.timezone falls inside quiet hours.
func InQuietHours(cfg config.SellbirdConfig) bool {
	qh := cfg.Usage.QuietHours
	loc, err := time.LoadLocation(qh.Timezone)
	if err != nil {
		loc = time.UTC
	}
	cur := time.Now().In(loc).Format("15:04")
	if qh.Start <= qh.End {
		return cur >= qh.Start && cur <= qh.End
	}
	return cur >= qh.Start || cur <= qh.End
}

// DecideNextAction deterministically picks the highest-priority pipeline stage.
func DecideNextAction(store *state.Store, cfg config.SellbirdConfig) (string, string) {
	sum, err := store.GetStateSummary(cfg.Channels.Email.SendToRisky, cfg.Channels.Email.MinWriteScore)
	if err != nil {
		return "idle", "state read failed"
	}
	held := !cfg.Channels.Email.Enabled ||
		(cfg.Channels.Email.Provider == "instantly" && cfg.Channels.Email.RequireApproval) ||
		sum.SendingPaused != "" || sum.SendsHeld != ""
	deployable := sum.DraftCampaigns
	if held {
		deployable = 0
	}
	if deployable > 0 {
		return "send_campaign", fmt.Sprintf("%d draft campaign(s) ready", deployable)
	}
	if sum.WritableProspects > 0 {
		return "write_campaign", fmt.Sprintf("%d writable new prospect(s)", sum.WritableProspects)
	}
	if sum.RecentUnusableProspects >= 20 {
		return "idle", "unusable prospect backlog"
	}
	return "prospect", "finding/enriching prospects"
}

// RunOnce executes one bounded heartbeat cycle (replies -> profile -> next action -> sender drain).
func RunOnce(ctx context.Context, home string, store *state.Store, br *brain.Brain, cfg config.SellbirdConfig, env config.EnvConfig, embedded embed.FS) {
	cctx, cancel := context.WithTimeout(ctx, 8*time.Minute)
	defer cancel()

	// Phase 1: Always check inbound replies first so stop-on-reply runs before sending
	if _, err := agents.RunHandler(cctx, home, store, br, cfg, env, embedded); err != nil {
		log.Printf("[handler] %v", err)
	}

	// Phase 2: Free site profiling (0 AI tokens)
	if pending, err := store.CompaniesNeedingProfile(50, 90); err == nil && len(pending) > 0 {
		_, _, _ = collectors.ProfileCompanies(cctx, store, pending, cfg, env)
	}

	// Phase 3: Decide next primary action
	action, reason := DecideNextAction(store, cfg)
	log.Printf("[heartbeat] action=%s (%s)", action, reason)

	switch action {
	case "write_campaign":
		if _, err := agents.RunWriter(cctx, home, store, br, cfg, embedded); err != nil {
			log.Printf("[writer] %v", err)
		}
	case "prospect":
		if _, err := agents.RunScout(cctx, home, store, br, cfg, env, embedded); err != nil {
			log.Printf("[scout] %v", err)
		}
	}

	// Phase 4: Always drain approved/due outbox items
	if _, err := agents.RunSender(cctx, home, store, cfg, env); err != nil {
		log.Printf("[sender] %v", err)
	}
}

// RunForever runs the Sellbird autonomous loop with pidfile management and quiet-hours sleep.
func RunForever(ctx context.Context, home string, store *state.Store, br *brain.Brain, embedded embed.FS) error {
	pidFile := filepath.Join(home, "data", "sellbird.pid")
	_ = os.MkdirAll(filepath.Dir(pidFile), 0o755)
	_ = os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o644)
	defer os.Remove(pidFile)

	backoff := 60 * time.Second
	for {
		if ctx.Err() != nil {
			return nil
		}
		cfg, err := config.LoadConfig(home)
		if err != nil {
			cfg = config.DefaultConfig()
		}
		env := config.LoadEnv(home)

		if InQuietHours(cfg) && !(cfg.Channels.Email.SendWindow != nil && cfg.Channels.Email.SendWindow.RecipientTimezone) {
			log.Printf("[heartbeat] quiet hours active, sleeping 5m")
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(5 * time.Minute):
				continue
			}
		}

		RunOnce(ctx, home, store, br, cfg, env, embedded)

		interval := time.Duration(cfg.Usage.HeartbeatIntervalMinutes) * time.Minute
		if interval <= 0 {
			interval = 15 * time.Minute
		}
		_ = backoff
		log.Printf("[heartbeat] sleeping %s", interval)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(interval):
		}
	}
}

// ReadRunningPID checks if a loop PID file points to a live process.
func ReadRunningPID(home string) int {
	b, err := os.ReadFile(filepath.Join(home, "data", "sellbird.pid"))
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		return 0
	}
	proc, err := os.FindProcess(pid)
	if err != nil || proc == nil {
		return 0
	}
	return pid
}
