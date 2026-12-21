// Package brain provides a pluggable AI reasoning backend supporting lightweight CLI agents
// (pi, omp, opencode, antigravity, claude, codex) as well as direct HTTP LLM APIs (openai, anthropic, openrouter, ollama).
package brain

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"sellbird/internal/config"
	"sellbird/internal/state"
)

const (
	DefaultTimeout = 180 * time.Second
	MaxRetries     = 2
)

// Brain executes prompt completion calls with usage tracking and automatic JSON parsing.
type Brain struct {
	Store       *state.Store
	Cfg         config.BrainConfig
	Env         config.EnvConfig
	HTTPClient  *http.Client
	mu          sync.Mutex
	PausedUntil time.Time
	PausedWhy   string
}

// New constructs a Brain using the configured provider or auto-detecting available CLIs/keys.
func New(store *state.Store, cfg config.BrainConfig, env config.EnvConfig) *Brain {
	return &Brain{
		Store:      store,
		Cfg:        cfg,
		Env:        env,
		HTTPClient: &http.Client{Timeout: DefaultTimeout},
	}
}

// ResolvedProvider resolves "auto" into the lightest available backend in preference order:
// direct HTTP API (if API key set) -> pi -> omp -> opencode -> antigravity/agy -> claude -> codex.
func (b *Brain) ResolvedProvider() string {
	p := strings.ToLower(strings.TrimSpace(b.Cfg.Provider))
	if p != "" && p != "auto" {
		return p
	}
	if b.Env.LLMAPIKey != "" || b.Env.OpenAIAPIKey != "" || b.Env.OpenRouterAPIKey != "" {
		if b.Env.OpenRouterAPIKey != "" {
			return "openrouter"
		}
		return "openai"
	}
	if b.Env.AnthropicAPIKey != "" {
		return "anthropic"
	}
	for _, cli := range []string{"pi", "omp", "opencode", "agy", "claude", "codex"} {
		if findExecutablePath(cli) != "" {
			if cli == "agy" {
				return "antigravity"
			}
			return cli
		}
	}
	return "claude"
}

// findExecutablePath searches PATH via os.Stat instead of exec.LookPath to avoid faccessat2 SIGSYS on Android.
func findExecutablePath(name string) string {
	if strings.ContainsRune(name, filepath.Separator) {
		if info, err := os.Stat(name); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return name
		}
		return ""
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" {
			continue
		}
		cand := filepath.Join(dir, name)
		if info, err := os.Stat(cand); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return cand
		}
	}
	return ""
}

// PausedReason returns the active pause reason if the brain is temporarily backed off.
func (b *Brain) PausedReason() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.PausedWhy != "" && time.Now().Before(b.PausedUntil) {
		return b.PausedWhy
	}
	return ""
}

// Think sends prompt to the configured backend and returns raw text output.
func (b *Brain) Think(ctx context.Context, prompt, agent, task string) (string, error) {
	if why := b.PausedReason(); why != "" {
		return "", errors.New(why)
	}
	provider := b.ResolvedProvider()
	var lastErr error
	for attempt := 0; attempt <= MaxRetries; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(time.Duration(attempt*3) * time.Second):
			}
		}
		start := time.Now()
		resp, inTok, outTok, cost, err := b.callOnce(ctx, provider, prompt)
		dur := int(time.Since(start).Milliseconds())
		_ = b.Store.IncrementUsage(provider)
		_ = b.Store.RecordUsageEvent(state.UsageEvent{
			Agent:        agent,
			Task:         task,
			Provider:     provider,
			Model:        b.Cfg.Model,
			InputTokens:  inTok,
			OutputTokens: outTok,
			CostUSD:      cost,
			DurationMS:   dur,
			NumTurns:     1,
			IsError:      err != nil,
			Source:       "go_brain",
		})
		if err == nil && strings.TrimSpace(resp) != "" {
			return strings.TrimSpace(resp), nil
		}
		lastErr = err
		if err != nil && isNonRetryable(err.Error()) {
			b.mu.Lock()
			b.PausedWhy = err.Error()
			b.PausedUntil = time.Now().Add(15 * time.Minute)
			b.mu.Unlock()
			return "", err
		}
	}
	if lastErr == nil {
		lastErr = errors.New("empty response from brain provider")
	}
	return "", lastErr
}

// ThinkJSON sends prompt and unmarshals the JSON response (stripping markdown fences if present).
func (b *Brain) ThinkJSON(ctx context.Context, prompt, agent, task string, target any) error {
	raw, err := b.Think(ctx, prompt, agent, task)
	if err != nil {
		return err
	}
	clean := ExtractJSON(raw)
	if clean == "" {
		return fmt.Errorf("no JSON found in model reply: %.180s", raw)
	}
	return json.Unmarshal([]byte(clean), target)
}

func (b *Brain) callOnce(ctx context.Context, provider, prompt string) (string, int, int, float64, error) {
	switch provider {
	case "openai", "openrouter", "ollama":
		return b.callOpenAICompat(ctx, provider, prompt)
	case "anthropic":
		return b.callAnthropic(ctx, prompt)
	case "pi":
		return b.callCLI(ctx, "pi", []string{"-p"}, prompt)
	case "omp":
		return b.callCLI(ctx, "omp", []string{"-p"}, prompt)
	case "opencode":
		args := []string{"run"}
		if b.Cfg.Model != "" {
			args = append(args, "-m", b.Cfg.Model)
		}
		return b.callCLI(ctx, "opencode", args, prompt)
	case "antigravity", "agy":
		bin := "agy"
		if b.Cfg.Command != "" {
			bin = b.Cfg.Command
		}
		return b.callCLI(ctx, bin, []string{"-p"}, prompt)
	case "codex":
		args := []string{"exec", "-"}
		if b.Cfg.Model != "" {
			args = []string{"exec", "-m", b.Cfg.Model, "-"}
		}
		return b.callCLI(ctx, "codex", args, prompt)
	case "claude":
		args := []string{"-p", "--output-format", "text"}
		if b.Cfg.Model != "" {
			args = append(args, "--model", b.Cfg.Model)
		}
		return b.callCLI(ctx, "claude", args, prompt)
	default:
		if b.Cfg.Command != "" {
			parts := strings.Fields(b.Cfg.Command)
			return b.callCLI(ctx, parts[0], parts[1:], prompt)
		}
		return "", 0, 0, 0, fmt.Errorf("unsupported brain provider %q", provider)
	}
}

func (b *Brain) callCLI(ctx context.Context, bin string, args []string, prompt string) (string, int, int, float64, error) {
	resolved := findExecutablePath(bin)
	if resolved == "" {
		return "", 0, 0, 0, fmt.Errorf("%s CLI not found in PATH", bin)
	}
	cctx, cancel := context.WithTimeout(ctx, DefaultTimeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, resolved, args...)
	cmd.Dir = os.TempDir()
	cmd.Stdin = strings.NewReader(prompt)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", 0, 0, 0, fmt.Errorf("%s CLI failed: %s", bin, msg)
	}
	return stdout.String(), len(prompt) / 4, len(stdout.String()) / 4, 0, nil
}

func (b *Brain) callOpenAICompat(ctx context.Context, provider, prompt string) (string, int, int, float64, error) {
	baseURL := strings.TrimRight(b.Cfg.BaseURL, "/")
	if baseURL == "" {
		baseURL = strings.TrimRight(b.Env.LLMBaseURL, "/")
	}
	apiKey := b.Env.LLMAPIKey
	model := b.Cfg.Model
	if model == "" {
		model = b.Env.LLMModel
	}
	switch provider {
	case "openai":
		if baseURL == "" {
			baseURL = "https://api.openai.com/v1"
		}
		if apiKey == "" {
			apiKey = b.Env.OpenAIAPIKey
		}
		if model == "" {
			model = "gpt-4o-mini"
		}
	case "openrouter":
		if baseURL == "" {
			baseURL = "https://openrouter.ai/api/v1"
		}
		if apiKey == "" {
			apiKey = b.Env.OpenRouterAPIKey
		}
		if model == "" {
			model = "anthropic/claude-3.5-sonnet"
		}
	case "ollama":
		if baseURL == "" {
			baseURL = "http://127.0.0.1:11434/v1"
		}
		if model == "" {
			model = "llama3.1"
		}
	}
	if b.Cfg.APIKeyEnv != "" {
		if v := os.Getenv(b.Cfg.APIKeyEnv); v != "" {
			apiKey = v
		}
	}
	payload := map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "user", "content": prompt},
		},
		"temperature": 0.4,
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", 0, 0, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := b.HTTPClient.Do(req)
	if err != nil {
		return "", 0, 0, 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 400 {
		return "", 0, 0, 0, fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(raw))
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", 0, 0, 0, err
	}
	if len(parsed.Choices) == 0 {
		return "", 0, 0, 0, errors.New("no choices returned")
	}
	return parsed.Choices[0].Message.Content, parsed.Usage.PromptTokens, parsed.Usage.CompletionTokens, 0, nil
}

func (b *Brain) callAnthropic(ctx context.Context, prompt string) (string, int, int, float64, error) {
	apiKey := b.Env.AnthropicAPIKey
	if apiKey == "" {
		apiKey = b.Env.LLMAPIKey
	}
	if apiKey == "" {
		return "", 0, 0, 0, errors.New("ANTHROPIC_API_KEY is missing")
	}
	model := b.Cfg.Model
	if model == "" {
		model = "claude-3-5-sonnet-latest"
	}
	payload := map[string]any{
		"model":      model,
		"max_tokens": 2048,
		"messages": []map[string]string{
			{"role": "user", "content": prompt},
		},
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.anthropic.com/v1/messages", bytes.NewReader(body))
	if err != nil {
		return "", 0, 0, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", apiKey)
	req.Header.Set("anthropic-version", "2023-06-01")
	resp, err := b.HTTPClient.Do(req)
	if err != nil {
		return "", 0, 0, 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 400 {
		return "", 0, 0, 0, fmt.Errorf("Anthropic HTTP %d: %s", resp.StatusCode, string(raw))
	}
	var parsed struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		Usage struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", 0, 0, 0, err
	}
	if len(parsed.Content) == 0 {
		return "", 0, 0, 0, errors.New("empty anthropic content")
	}
	return parsed.Content[0].Text, parsed.Usage.InputTokens, parsed.Usage.OutputTokens, 0, nil
}

// ExtractJSON strips markdown code fences and isolates the first top-level JSON object or array.
func ExtractJSON(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "```") {
		if idx := strings.IndexByte(s, '\n'); idx >= 0 {
			s = s[idx+1:]
		}
		if end := strings.LastIndex(s, "```"); end >= 0 {
			s = s[:end]
		}
		s = strings.TrimSpace(s)
	}
	objStart := strings.IndexByte(s, '{')
	arrStart := strings.IndexByte(s, '[')
	start := -1
	openCh, closeCh := byte('{'), byte('}')
	if objStart >= 0 && (arrStart < 0 || objStart < arrStart) {
		start = objStart
	} else if arrStart >= 0 {
		start = arrStart
		openCh, closeCh = '[', ']'
	}
	if start < 0 {
		return ""
	}
	depth := 0
	inStr := false
	esc := false
	for i := start; i < len(s); i++ {
		c := s[i]
		if esc {
			esc = false
			continue
		}
		if c == '\\' && inStr {
			esc = true
			continue
		}
		if c == '"' {
			inStr = !inStr
			continue
		}
		if inStr {
			continue
		}
		if c == openCh {
			depth++
		} else if c == closeCh {
			depth--
			if depth == 0 {
				return s[start : i+1]
			}
		}
	}
	return s[start:]
}

func isNonRetryable(msg string) bool {
	low := strings.ToLower(msg)
	for _, pat := range []string{"not logged in", "invalid api key", "unauthorized", "claude login"} {
		if strings.Contains(low, pat) {
			return true
		}
	}
	return false
}
