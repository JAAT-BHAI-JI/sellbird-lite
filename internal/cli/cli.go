// Package cli implements Sellbird'\''s command-line interface.
package cli

import (
	"bufio"
	"context"
	"embed"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"sellbird/internal/agents"
	"sellbird/internal/brain"
	"sellbird/internal/collectors"
	"sellbird/internal/config"
	"sellbird/internal/dashboard"
	"sellbird/internal/extras"
	"sellbird/internal/loop"
	"sellbird/internal/mail"
	"sellbird/internal/mcp"
	"sellbird/internal/state"
)

const Version = "0.5.0-go"

// Run dispatches the Sellbird CLI command.
func Run(args []string, embedded embed.FS) int {
	home := config.HomeDir()
	seedHome(home, embedded)

	if len(args) == 0 {
		printHelp()
		return 0
	}
	cmd := args[0]
	rest := args[1:]

	switch cmd {
	case "help", "-h", "--help":
		printHelp()
		return 0
	case "version", "--version", "-v":
		fmt.Printf("sellbird %s\n", Version)
		return 0
	case "setup":
		return cmdSetup(home)
	case "recommended":
		fmt.Println("Recommended services:")
		fmt.Println("  Email verification : Reoon (600 free/mo) / ZeroBounce / Hunter")
		fmt.Println("  Businesses         : OpenStreetMap (free) / DataForSEO")
		fmt.Println("  Warmup             : TrulyInbox — https://trulyinbox.com/?via=sellbird (affiliate link)")
		return 0
	}

	store, err := state.Open(config.DBPath(home))
	if err != nil {
		fmt.Fprintf(os.Stderr, "database error: %v\n", err)
		return 1
	}
	defer store.Close()

	cfg, cfgErr := config.LoadConfig(home)
	if cfgErr != nil {
		cfg = config.DefaultConfig()
	}
	env := config.LoadEnv(home)
	br := brain.New(store, cfg.Brain, env)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch cmd {
	case "run":
		fmt.Printf("Starting Sellbird heartbeat loop (brain=%s, mail=%s)...\n", br.ResolvedProvider(), cfg.Channels.Email.Provider)
		if err := loop.RunForever(ctx, home, store, br, embedded); err != nil {
			fmt.Fprintf(os.Stderr, "run failed: %v\n", err)
			return 1
		}
	case "once":
		loop.RunOnce(ctx, home, store, br, cfg, env, embedded)
		fmt.Println("Single cycle complete.")
	case "dashboard":
		return cmdDashboard(ctx, rest, home, store, br, embedded)
	case "status":
		return cmdStatus(store, br, cfg)
	case "train":
		return cmdTrain(ctx, rest, home, br)
	case "discover":
		return cmdDiscover(ctx, rest, store, cfg, env)
	case "profile":
		return cmdProfile(ctx, rest, store, cfg, env)
	case "scout":
		rep, err := agents.RunScout(ctx, home, store, br, cfg, env, embedded)
		if err != nil {
			fmt.Fprintf(os.Stderr, "scout failed: %v\n", err)
			return 1
		}
		fmt.Printf("Scout: %d companies checked, %d prospects added, %d verified, %d scored\n",
			rep.CompaniesChecked, rep.ProspectsAdded, rep.VerifiedEmails, rep.Scored)
	case "write":
		rep, err := agents.RunWriter(ctx, home, store, br, cfg, embedded)
		if err != nil {
			fmt.Fprintf(os.Stderr, "writer failed: %v\n", err)
			return 1
		}
		fmt.Printf("Writer: %d campaigns, %d emails drafted, %d skipped\n", rep.Campaigns, rep.Drafted, rep.Skipped)
	case "send":
		rep, err := agents.RunSender(ctx, home, store, cfg, env)
		if err != nil {
			fmt.Fprintf(os.Stderr, "sender failed: %v\n", err)
			return 1
		}
		fmt.Printf("Sender: %d staged, %d sent, %d skipped, %d failed\n", rep.Staged, rep.Sent, rep.Skipped, rep.Failed)
	case "replies":
		rep, err := agents.RunHandler(ctx, home, store, br, cfg, env, embedded)
		if err != nil {
			fmt.Fprintf(os.Stderr, "handler failed: %v\n", err)
			return 1
		}
		fmt.Printf("Handler: %d fetched, %d opt-outs, %d bounces, %d drafted, %d escalated\n",
			rep.Fetched, rep.OptOuts, rep.Bounces, rep.Drafted, rep.Escalated)
	case "outbox":
		return cmdOutbox(rest, store)
	case "signals":
		return cmdSignals(rest, store)
	case "sending":
		return cmdSending(rest, store)
	case "warmup":
		return cmdWarmup(ctx, cfg, env)
	case "usage":
		return cmdUsage(store, br)
	case "import":
		if len(rest) == 0 {
			fmt.Fprintln(os.Stderr, "usage: sellbird import <file.csv>")
			return 2
		}
		n, err := extras.ImportProspectsCSV(store, rest[0])
		if err != nil {
			fmt.Fprintf(os.Stderr, "import failed: %v\n", err)
			return 1
		}
		fmt.Printf("Imported %d new prospect(s) (nobody emailed).\n", n)
	case "suppressions":
		return cmdSuppressions(rest, store)
	case "leads":
		return cmdLeads(rest, store)
	case "mentions":
		return cmdMentions(ctx, rest, store)
	case "social":
		return cmdSocial(rest, store)
	case "mcp":
		if err := mcp.ServeStdio(home, store, br, embedded); err != nil {
			fmt.Fprintf(os.Stderr, "mcp error: %v\n", err)
			return 1
		}
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n", cmd)
		printHelp()
		return 2
	}
	return 0
}

func seedHome(home string, embedded embed.FS) {
	_ = os.MkdirAll(filepath.Join(home, "data"), 0o755)
	for _, name := range []string{"sellbird.yaml", ".env.example"} {
		dst := filepath.Join(home, name)
		if _, err := os.Stat(dst); os.IsNotExist(err) {
			if b, err := embedded.ReadFile(name); err == nil {
				_ = os.WriteFile(dst, b, 0o644)
			}
		}
	}
	for _, dir := range []string{"prompts", "skills"} {
		_ = os.MkdirAll(filepath.Join(home, dir), 0o755)
		_ = fs.WalkDir(embedded, dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			dst := filepath.Join(home, p)
			if _, err := os.Stat(dst); os.IsNotExist(err) {
				if b, err := embedded.ReadFile(p); err == nil {
					_ = os.WriteFile(dst, b, 0o644)
				}
			}
			return nil
		})
	}
}

func cmdDashboard(ctx context.Context, args []string, home string, store *state.Store, br *brain.Brain, embedded embed.FS) int {
	fsFlags := flag.NewFlagSet("dashboard", flag.ContinueOnError)
	port := fsFlags.Int("port", 5555, "port to listen on")
	urlOnly := fsFlags.Bool("url", false, "print the URL and exit")
	_ = fsFlags.Parse(args)

	tokens, err := dashboard.EnsureTokens(home)
	if err != nil {
		fmt.Fprintf(os.Stderr, "token error: %v\n", err)
		return 1
	}
	dashURL := fmt.Sprintf("http://127.0.0.1:%d/#token=%s", *port, tokens.UserToken)
	fmt.Printf("\n  Sellbird dashboard: %s\n\n", dashURL)
	if *urlOnly {
		return 0
	}
	srv := &dashboard.Server{
		Home: home, Store: store, Brain: br, Tokens: tokens, Embedded: embedded,
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", *port))
	if err != nil {
		fmt.Fprintf(os.Stderr, "listen failed: %v\n", err)
		return 1
	}
	httpSrv := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		_ = httpSrv.Close()
	}()
	if err := httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
		fmt.Fprintf(os.Stderr, "server error: %v\n", err)
		return 1
	}
	return 0
}

func cmdStatus(store *state.Store, br *brain.Brain, cfg config.SellbirdConfig) int {
	sum, _ := store.GetStateSummary(cfg.Channels.Email.SendToRisky, cfg.Channels.Email.MinWriteScore)
	fmt.Printf("Sellbird %s\n", Version)
	fmt.Printf("  Brain    : %s (%s)\n", br.ResolvedProvider(), cfg.Brain.Model)
	fmt.Printf("  Mail     : %s (approval=%v, daily_cap=%d)\n", cfg.Channels.Email.Provider, cfg.Channels.Email.RequireApproval, cfg.Channels.Email.MaxDailySends)
	fmt.Printf("  Prospects: %v (writable=%d)\n", sum.Prospects, sum.WritableProspects)
	fmt.Printf("  Outbox   : %d pending review, %d approved\n", sum.OutboxPending, sum.OutboxApproved)
	fmt.Printf("  Convos   : %d open\n", sum.OpenConversations)
	if sum.SendingPaused != "" {
		fmt.Printf("  PAUSED   : %s\n", sum.SendingPaused)
	}
	return 0
}

func cmdTrain(ctx context.Context, args []string, home string, br *brain.Brain) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: sellbird train <url> [--max-pages N]")
		return 2
	}
	fsFlags := flag.NewFlagSet("train", flag.ContinueOnError)
	maxPages := fsFlags.Int("max-pages", 5, "max pages to crawl")
	_ = fsFlags.Parse(args[1:])
	cfg, err := extras.TrainFromURL(ctx, home, br, args[0], *maxPages)
	if err != nil {
		fmt.Fprintf(os.Stderr, "train failed: %v\n", err)
		return 1
	}
	fmt.Printf("Trained on %s -> company=%q, product=%q, offer=%q\n", args[0], cfg.Persona.Company, cfg.Product.Name, cfg.Product.Offer.Entry)
	return 0
}

func cmdDiscover(ctx context.Context, args []string, store *state.Store, cfg config.SellbirdConfig, env config.EnvConfig) int {
	fsFlags := flag.NewFlagSet("discover", flag.ContinueOnError)
	prov := fsFlags.String("provider", "osm", "osm|firecrawl|serper|dataforseo|tinyfish")
	preset := fsFlags.String("preset", "", "yc|hiring|funding")
	maxSpend := fsFlags.Float64("max-spend", 1.0, "max spend USD")
	dryRun := fsFlags.Bool("dry-run", false, "estimate cost only")
	_ = fsFlags.Parse(args)
	rep, err := collectors.RunDiscovery(ctx, store, cfg, env, *prov, collectors.BuildQueries(cfg, nil, 30, 50, *preset), *maxSpend, *dryRun)
	if err != nil {
		fmt.Fprintf(os.Stderr, "discover failed: %v\n", err)
		return 1
	}
	fmt.Printf("Discover (%s): queries=%d/%d est=$%.3f found=%d new=%d known=%d obs=%d\n",
		rep.Provider, rep.QueriesRan, rep.Queries, rep.EstimatedCost, rep.Found, rep.NewCompanies, rep.KnownCompanies, rep.Observations)
	return 0
}

func cmdProfile(ctx context.Context, args []string, store *state.Store, cfg config.SellbirdConfig, env config.EnvConfig) int {
	fsFlags := flag.NewFlagSet("profile", flag.ContinueOnError)
	limit := fsFlags.Int("limit", 100, "max companies to profile")
	_ = fsFlags.Parse(args)
	pending, _ := store.CompaniesNeedingProfile(*limit, 90)
	obs, rid, err := collectors.ProfileCompanies(ctx, store, pending, cfg, env)
	if err != nil {
		fmt.Fprintf(os.Stderr, "profile failed: %v\n", err)
		return 1
	}
	fmt.Printf("Profiled %d companies -> %d observations (run %s)\n", len(pending), obs, rid)
	return 0
}

func cmdOutbox(args []string, store *state.Store) int {
	if len(args) >= 2 && args[0] == "approve" {
		if args[1] == "all" {
			n, _ := store.ApproveAllOutbox("you")
			fmt.Printf("Approved %d email(s).\n", n)
			return 0
		}
		_ = store.ApproveOutboxItem(args[1], "you")
		fmt.Printf("Approved %s.\n", args[1])
		return 0
	}
	if len(args) >= 2 && args[0] == "reject" {
		_ = store.RejectOutboxItem(args[1], "rejected via cli")
		fmt.Printf("Rejected %s.\n", args[1])
		return 0
	}
	items, _ := store.GetOutbox("pending_review", 50)
	fmt.Printf("Pending review (%d):\n", len(items))
	for _, it := range items {
		fmt.Printf("  [%s] to=%s subj=%q\n", it.ID, it.ToEmail, it.Subject)
	}
	return 0
}

func cmdSignals(args []string, store *state.Store) int {
	_ = collectors.SeedSignals(store)
	fsFlags := flag.NewFlagSet("signals", flag.ContinueOnError)
	confirm := fsFlags.String("confirm", "", "free or comma-separated codes")
	_ = fsFlags.Parse(args)
	if *confirm == "free" {
		_ = collectors.ConfirmFreeSignals(store)
		fmt.Println("Confirmed all free signals.")
		return 0
	} else if *confirm != "" {
		for _, c := range strings.Split(*confirm, ",") {
			_ = store.SetSignalStatus(strings.TrimSpace(c), "confirmed")
		}
		fmt.Println("Confirmed:", *confirm)
		return 0
	}
	list, _ := store.ListSignalCodes()
	for _, sc := range list {
		fmt.Printf("  %-22s %-10s (%s) %s\n", sc.Code, sc.Status, sc.Category, sc.Label)
	}
	return 0
}

func cmdSending(args []string, store *state.Store) int {
	if len(args) > 0 && args[0] == "pause" {
		_ = store.SetSetting("sending_paused", "paused via cli")
		fmt.Println("Sending paused.")
		return 0
	}
	if len(args) > 0 && args[0] == "resume" {
		_ = store.DeleteSetting("sending_paused")
		fmt.Println("Sending resumed.")
		return 0
	}
	paused, _ := store.GetSetting("sending_paused")
	if paused != "" {
		fmt.Println("Sending is PAUSED:", paused)
	} else {
		fmt.Println("Sending is ACTIVE.")
	}
	return 0
}

func cmdWarmup(ctx context.Context, cfg config.SellbirdConfig, env config.EnvConfig) int {
	w := cfg.Channels.Email.Warmup
	days := w.DaysIn(time.Now())
	capNow := cfg.Channels.Email.ColdDailyCap(time.Now())
	fmt.Printf("Warmup: start_date=%q days_in=%d cold_daily_cap=%d\n", w.StartDate, days, capNow)
	if env.TrulyInboxAPIKey != "" {
		if res, err := mail.TrulyInboxStatus(ctx, env, cfg.Persona.Email); err == nil {
			fmt.Printf("TrulyInbox connected: %v\n", res)
		} else {
			fmt.Printf("TrulyInbox check: %v\n", err)
		}
	}
	return 0
}

func cmdUsage(store *state.Store, br *brain.Brain) int {
	var calls, inTok, outTok int
	_ = store.DB().QueryRow("SELECT COUNT(*), COALESCE(SUM(input_tokens),0), COALESCE(SUM(output_tokens),0) FROM usage_events").Scan(&calls, &inTok, &outTok)
	fmt.Printf("Brain provider: %s | total_calls=%d input_tokens=%d output_tokens=%d\n",
		br.ResolvedProvider(), calls, inTok, outTok)
	return 0
}

func cmdSuppressions(args []string, store *state.Store) int {
	if len(args) >= 2 && args[0] == "add" {
		val := args[1]
		kind := "domain"
		if strings.Contains(val, "@") {
			kind = "email"
		}
		_ = store.AddSuppression(kind, val, "manual", "cli")
		fmt.Println("Added suppression:", val)
		return 0
	}
	list, _ := store.ListSuppressions(200)
	for _, s := range list {
		fmt.Printf("  [%s] %-6s %s (%s)\n", s.ID, s.Kind, s.Value, s.Reason)
	}
	return 0
}

func cmdLeads(args []string, store *state.Store) int {
	if len(args) >= 2 && args[0] == "add" {
		id, _ := store.AddLead(state.Lead{Email: args[1], Source: "manual", Name: strings.Join(args[2:], " ")})
		fmt.Println("Added lead:", id)
		return 0
	}
	list, _ := store.ListLeads(50)
	for _, l := range list {
		fmt.Printf("  [%s] %s <%s> (%s)\n", l.ID, l.Name, l.Email, l.Status)
	}
	return 0
}

func cmdMentions(ctx context.Context, args []string, store *state.Store) int {
	if len(args) >= 2 && args[0] == "watch" {
		id, _ := store.AddMentionWatch(strings.Join(args[1:], " "), "brand", "you")
		fmt.Println("Watching:", id)
		return 0
	}
	if len(args) >= 1 && args[0] == "check" {
		n, _ := extras.CheckMentions(ctx, store)
		fmt.Printf("Found %d new mention(s).\n", n)
		return 0
	}
	list, _ := store.ListMentions("", 50)
	for _, m := range list {
		fmt.Printf("  [%s] (%s) %s — %s\n", m.Source, m.Term, m.Title, m.URL)
	}
	return 0
}

func cmdSocial(args []string, store *state.Store) int {
	posts, _ := store.ListSocialPosts(50)
	fmt.Printf("Social posts (%d):\n", len(posts))
	for _, p := range posts {
		fmt.Printf("  [%s] %s (%s): %.60s\n", p.ID, p.Platform, p.Status, p.Body)
	}
	return 0
}

func cmdSetup(home string) int {
	in := bufio.NewReader(os.Stdin)
	ask := func(label, def string) string {
		if def != "" {
			fmt.Printf("  %s [%s]: ", label, def)
		} else {
			fmt.Printf("  %s: ", label)
		}
		line, _ := in.ReadString('\n')
		line = strings.TrimSpace(line)
		if line == "" {
			return def
		}
		return line
	}
	cfg, _ := config.LoadConfig(home)
	fmt.Println("\nSellbird Lite Interactive Setup")
	cfg.Persona.Company = ask("Your company name", cfg.Persona.Company)
	cfg.Persona.Name = ask("Sender name", cfg.Persona.Name)
	cfg.Persona.Email = ask("Sender email", cfg.Persona.Email)
	cfg.Product.Name = ask("Product name", cfg.Product.Name)
	cfg.Product.Description = ask("Product one-line description", cfg.Product.Description)
	cfg.Channels.Email.Provider = ask("Email provider (smtp|gmail|microsoft|instantly)", cfg.Channels.Email.Provider)
	cfg.Brain.Provider = ask("AI brain (auto|pi|omp|opencode|antigravity|claude|codex|openai|anthropic|openrouter|ollama)", cfg.Brain.Provider)
	_ = config.SaveConfig(filepath.Join(home, "sellbird.local.yaml"), cfg)
	fmt.Println("Saved sellbird.local.yaml.")
	return 0
}

func printHelp() {
	fmt.Printf(`sellbird %s — ultra-lightweight Go outreach platform

Usage:
  sellbird <command> [flags]

Core commands:
  setup               Interactive configuration wizard
  train <url>         Crawl website and generate sellbird.local.yaml + skills
  dashboard [--port]  Start embedded web dashboard (default 127.0.0.1:5555)
  run                 Start autonomous heartbeat loop
  once                Run a single heartbeat cycle and exit
  status              Show pipeline summary
  mcp                 Run stdio MCP server for pi/omp/opencode/antigravity/claude

Pipeline & data commands:
  discover            Find businesses (--provider osm|firecrawl|serper|dataforseo|tinyfish)
  profile             Profile unprofiled websites for free buying signals
  scout               Run people-finder + verification + scoring
  write               Draft personalized sequences for writable prospects
  send                Stage campaigns and drain approved outbox
  replies             Poll inbox for replies, bounces, and opt-outs
  outbox              List / approve / reject queued emails
  signals             List or confirm signals (--confirm free)
  sending             Pause / resume sending kill switch
  warmup              Show warmup cap & TrulyInbox status
  import <file.csv>   Import prospects from CSV
  leads | mentions | social | suppressions | usage | recommended | version
`, Version)
}
