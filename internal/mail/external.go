package mail

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"sellbird/internal/config"
	"sellbird/internal/state"
)

// InstantlyClient wraps Instantly API v2 for legacy campaigns.
type InstantlyClient struct {
	APIKey string
	Client *http.Client
}

func NewInstantlyClient(apiKey string) *InstantlyClient {
	return &InstantlyClient{APIKey: apiKey, Client: &http.Client{Timeout: 15 * time.Second}}
}

func (c *InstantlyClient) TestConnection(ctx context.Context) error {
	if c.APIKey == "" {
		return fmt.Errorf("INSTANTLY_API_KEY not set")
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.instantly.ai/api/v2/accounts", nil)
	req.Header.Set("Authorization", "Bearer "+c.APIKey)
	resp, err := c.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("Instantly HTTP %d", resp.StatusCode)
	}
	return nil
}

// PreclearedCheck runs optional per-recipient cold-email legal compliance verification via precleared.dev.
func PreclearedCheck(ctx context.Context, store *state.Store, cfg config.SellbirdConfig, env config.EnvConfig, email, country, company, recipientName string) (bool, string) {
	pc := cfg.Compliance.Precleared
	if !pc.Enabled {
		return true, ""
	}
	fp := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s|%s|%s", pc.SenderCountry, pc.AddressSource, country, company, cfg.Product.Description)))
	cacheKey := "precleared:" + strings.ToLower(email) + ":" + hex.EncodeToString(fp[:8])
	if cached, err := store.GetSetting(cacheKey); err == nil && cached != "" {
		return cached == "ok_to_email", cached
	}
	payload, _ := json.Marshal(map[string]any{
		"email":             email,
		"sender_country":    pc.SenderCountry,
		"address_source":    pc.AddressSource,
		"recipient_country": country,
		"company_name":      company,
		"recipient_name":    recipientName,
		"offer_description": cfg.Product.Description,
	})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://precleared.dev/api/v1/check", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "sellbird-go/1.0")
	if env.PreclearedAPIKey != "" {
		req.Header.Set("Authorization", "Bearer "+env.PreclearedAPIKey)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return false, "precleared unavailable: " + err.Error()
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if resp.StatusCode >= 400 {
		return false, fmt.Sprintf("precleared HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		Verdict string `json:"verdict"`
		Reason  string `json:"reason"`
	}
	if json.Unmarshal(raw, &parsed) != nil || parsed.Verdict == "" {
		return false, "precleared unreadable reply"
	}
	if parsed.Verdict == "ok_to_email" {
		_ = store.SetSetting(cacheKey, "ok_to_email")
		return true, ""
	}
	if parsed.Verdict == "consent_needed" || parsed.Verdict == "blocked" {
		_ = store.SetSetting(cacheKey, parsed.Verdict)
	}
	reason := parsed.Reason
	if reason == "" {
		reason = parsed.Verdict
	}
	return false, reason
}

// TrulyInboxStatus fetches warmup status for the sending mailbox when TRULYINBOX_API_KEY is configured.
func TrulyInboxStatus(ctx context.Context, env config.EnvConfig, address string) (map[string]any, error) {
	if env.TrulyInboxAPIKey == "" {
		return nil, fmt.Errorf("TRULYINBOX_API_KEY not configured")
	}
	client := &http.Client{Timeout: 15 * time.Second}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://lynx-api.trulyinbox.com/v2/accounts?limit=25", nil)
	req.Header.Set("Authorization", env.TrulyInboxAPIKey)
	if env.TrulyInboxWorkspaceID != "" {
		req.Header.Set("X-Workspace-Id", env.TrulyInboxWorkspaceID)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("TrulyInbox HTTP %d", resp.StatusCode)
	}
	var parsed map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, err
	}
	return parsed, nil
}
