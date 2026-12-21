// Package mcp exposes Sellbird'\''s pipeline and outbox as a lightweight stdio JSON-RPC 2.0 MCP server.
package mcp

import (
	"bufio"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"sellbird/internal/brain"
	"sellbird/internal/collectors"
	"sellbird/internal/config"
	"sellbird/internal/extras"
	"sellbird/internal/state"
)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string `json:"jsonrpc"`
	ID      any    `json:"id"`
	Result  any    `json:"result,omitempty"`
	Error   any    `json:"error,omitempty"`
}

// ServeStdio runs the MCP JSON-RPC 2.0 loop over stdin/stdout.
func ServeStdio(home string, store *state.Store, br *brain.Brain, embedded embed.FS) error {
	reader := bufio.NewReader(os.Stdin)
	encoder := json.NewEncoder(os.Stdout)
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		trimmed := strings.TrimSpace(string(line))
		if trimmed == "" {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal([]byte(trimmed), &req); err != nil {
			continue
		}
		if req.ID == nil {
			continue // notification
		}
		resp := handleReq(home, store, br, embedded, req)
		_ = encoder.Encode(resp)
	}
}

func handleReq(home string, store *state.Store, br *brain.Brain, embedded embed.FS, req rpcRequest) rpcResponse {
	switch req.Method {
	case "initialize":
		return rpcResponse{
			JSONRPC: "2.0", ID: req.ID,
			Result: map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]string{"name": "sellbird-go", "version": "1.0.0"},
			},
		}
	case "tools/list":
		return rpcResponse{
			JSONRPC: "2.0", ID: req.ID,
			Result: map[string]any{"tools": toolSpecs()},
		}
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		_ = json.Unmarshal(req.Params, &p)
		txt, isErr := callTool(home, store, br, p.Name, p.Arguments)
		return rpcResponse{
			JSONRPC: "2.0", ID: req.ID,
			Result: map[string]any{
				"content": []map[string]string{{"type": "text", "text": txt}},
				"isError": isErr,
			},
		}
	default:
		return rpcResponse{
			JSONRPC: "2.0", ID: req.ID,
			Error: map[string]any{"code": -32601, "message": "method not found"},
		}
	}
}

func toolSpecs() []map[string]any {
	tool := func(name, desc string, props map[string]any) map[string]any {
		return map[string]any{
			"name": name, "description": desc,
			"inputSchema": map[string]any{"type": "object", "properties": props},
		}
	}
	return []map[string]any{
		tool("status", "Show Sellbird pipeline summary and sending state", map[string]any{}),
		tool("outbox", "List emails in the outbox (pending_review, approved, sent, failed)", map[string]any{"status": map[string]string{"type": "string"}}),
		tool("approve_outbox", "Approve one outbox item by id or 'all'", map[string]any{"id": map[string]string{"type": "string"}}),
		tool("discover", "Run business discovery (osm, firecrawl, serper, dataforseo, tinyfish)", map[string]any{"provider": map[string]string{"type": "string"}, "dry_run": map[string]string{"type": "boolean"}}),
		tool("profile", "Profile unprofiled company websites for free buying signals", map[string]any{"limit": map[string]string{"type": "integer"}}),
		tool("prospects", "List prospects with optional status filter", map[string]any{"status": map[string]string{"type": "string"}}),
		tool("signals", "List signal definitions and their status", map[string]any{}),
		tool("confirm_signals", "Confirm free signals or specific signal codes", map[string]any{"codes": map[string]string{"type": "string"}}),
		tool("mentions_check", "Check Hacker News and News RSS for active brand mention watches", map[string]any{}),
		tool("suppressions", "List or add suppressed email/domain", map[string]any{"add": map[string]string{"type": "string"}}),
	}
}

func callTool(home string, store *state.Store, br *brain.Brain, name string, args map[string]any) (string, bool) {
	cfg, err := config.LoadConfig(home)
	if err != nil {
		cfg = config.DefaultConfig()
	}
	env := config.LoadEnv(home)
	strArg := func(k string) string {
		if v, ok := args[k]; ok && v != nil {
			return fmt.Sprint(v)
		}
		return ""
	}
	switch name {
	case "status":
		sum, _ := store.GetStateSummary(cfg.Channels.Email.SendToRisky, cfg.Channels.Email.MinWriteScore)
		b, _ := json.MarshalIndent(sum, "", "  ")
		return string(b), false
	case "outbox":
		st := strArg("status")
		if st == "" {
			st = "pending_review"
		}
		items, _ := store.GetOutbox(st, 50)
		b, _ := json.MarshalIndent(items, "", "  ")
		return string(b), false
	case "approve_outbox":
		id := strArg("id")
		if id == "all" {
			n, _ := store.ApproveAllOutbox("agent")
			return fmt.Sprintf("Approved %d email(s).", n), false
		}
		if id == "" {
			return "missing id", true
		}
		_ = store.ApproveOutboxItem(id, "agent")
		return "Approved " + id, false
	case "discover":
		prov := strArg("provider")
		if prov == "" {
			prov = "osm"
		}
		dry := args["dry_run"] == true
		rep, err := collectors.RunDiscovery(context.Background(), store, cfg, env, prov, nil, 1.0, dry)
		if err != nil {
			return err.Error(), true
		}
		b, _ := json.MarshalIndent(rep, "", "  ")
		return string(b), false
	case "profile":
		pending, _ := store.CompaniesNeedingProfile(50, 90)
		obs, rid, _ := collectors.ProfileCompanies(context.Background(), store, pending, cfg, env)
		return fmt.Sprintf("Profiled %d companies (%d observations, run %s)", len(pending), obs, rid), false
	case "prospects":
		list, _ := store.ListProspects(strArg("status"), 100)
		b, _ := json.MarshalIndent(list, "", "  ")
		return string(b), false
	case "signals":
		_ = collectors.SeedSignals(store)
		list, _ := store.ListSignalCodes()
		b, _ := json.MarshalIndent(list, "", "  ")
		return string(b), false
	case "confirm_signals":
		codes := strArg("codes")
		if codes == "" || codes == "free" {
			_ = collectors.ConfirmFreeSignals(store)
			return "Confirmed all free signals.", false
		}
		for _, c := range strings.Split(codes, ",") {
			_ = store.SetSignalStatus(strings.TrimSpace(c), "confirmed")
		}
		return "Confirmed: " + codes, false
	case "mentions_check":
		n, _ := extras.CheckMentions(context.Background(), store)
		return fmt.Sprintf("Added %d new mention(s).", n), false
	case "suppressions":
		if add := strArg("add"); add != "" {
			kind := "domain"
			if strings.Contains(add, "@") {
				kind = "email"
			}
			_ = store.AddSuppression(kind, add, "mcp", "agent")
			return "Suppressed: " + add, false
		}
		list, _ := store.ListSuppressions(200)
		b, _ := json.MarshalIndent(list, "", "  ")
		return string(b), false
	default:
		_ = br
		return "unknown tool: " + name, true
	}
}
