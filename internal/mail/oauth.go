package mail

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"sellbird/internal/config"
)

// GmailProvider talks to Gmail REST API v1 using stored OAuth2 tokens (data/gmail_token.json).
type GmailProvider struct {
	Home   string
	Cfg    config.SellbirdConfig
	Env    config.EnvConfig
	Client *http.Client
}

func NewGmailProvider(home string, cfg config.SellbirdConfig, env config.EnvConfig) *GmailProvider {
	return &GmailProvider{Home: home, Cfg: cfg, Env: env, Client: &http.Client{Timeout: 20 * time.Second}}
}

func (g *GmailProvider) Name() string { return "gmail" }

func (g *GmailProvider) tokenPath() string {
	return filepath.Join(g.Home, "data", "gmail_token.json")
}

func (g *GmailProvider) IsConfigured() bool {
	if g.Env.GmailClientID == "" || g.Env.GmailClientSecret == "" {
		return false
	}
	_, err := os.Stat(g.tokenPath())
	return err == nil
}

type oauthToken struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenURI     string `json:"token_uri,omitempty"`
	Expiry       string `json:"expiry,omitempty"`
}

func (g *GmailProvider) accessToken(ctx context.Context) (string, error) {
	b, err := os.ReadFile(g.tokenPath())
	if err != nil {
		return "", err
	}
	var tok oauthToken
	if err := json.Unmarshal(b, &tok); err != nil {
		return "", err
	}
	if tok.RefreshToken == "" {
		return tok.AccessToken, nil
	}
	form := url.Values{
		"client_id":     {g.Env.GmailClientID},
		"client_secret": {g.Env.GmailClientSecret},
		"refresh_token": {tok.RefreshToken},
		"grant_type":    {"refresh_token"},
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://oauth2.googleapis.com/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := g.Client.Do(req)
	if err != nil {
		return tok.AccessToken, nil
	}
	defer resp.Body.Close()
	var refreshed struct {
		AccessToken string `json:"access_token"`
	}
	if json.NewDecoder(resp.Body).Decode(&refreshed) == nil && refreshed.AccessToken != "" {
		tok.AccessToken = refreshed.AccessToken
		if updated, err := json.MarshalIndent(tok, "", "  "); err == nil {
			_ = os.WriteFile(g.tokenPath(), updated, 0o600)
		}
	}
	return tok.AccessToken, nil
}

func (g *GmailProvider) SendEmail(ctx context.Context, toEmail, subject, body, threadRef, inReplyTo string) SendResult {
	tok, err := g.accessToken(ctx)
	if err != nil {
		return SendResult{Error: "Gmail auth required: " + err.Error()}
	}
	fromAddr := g.Cfg.Persona.Email
	fromHeader := fromAddr
	if g.Cfg.Persona.Name != "" {
		fromHeader = (&mail.Address{Name: g.Cfg.Persona.Name, Address: fromAddr}).String()
	}
	var raw strings.Builder
	raw.WriteString("From: " + fromHeader + "\r\n")
	raw.WriteString("To: " + toEmail + "\r\n")
	raw.WriteString("Subject: " + strings.ReplaceAll(strings.ReplaceAll(subject, "\r", ""), "\n", "") + "\r\n")
	if inReplyTo != "" {
		raw.WriteString("In-Reply-To: " + inReplyTo + "\r\n")
		raw.WriteString("References: " + inReplyTo + "\r\n")
	}
	raw.WriteString("MIME-Version: 1.0\r\n")
	if htmlBody, ok := BuildHTMLWithSignature(g.Home, body, g.Cfg.Channels.Email.Signature, g.Cfg.Persona.Company); ok {
		raw.WriteString("Content-Type: text/html; charset=UTF-8\r\n\r\n" + htmlBody)
	} else {
		raw.WriteString("Content-Type: text/plain; charset=UTF-8\r\n\r\n" + body)
	}
	payload := map[string]any{
		"raw": base64.RawURLEncoding.EncodeToString([]byte(raw.String())),
	}
	if threadRef != "" {
		payload["threadId"] = threadRef
	}
	jb, _ := json.Marshal(payload)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://gmail.googleapis.com/gmail/v1/users/me/messages/send", bytes.NewReader(jb))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := g.Client.Do(req)
	if err != nil {
		return SendResult{Error: err.Error(), Uncertain: true}
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return SendResult{Error: fmt.Sprintf("Gmail HTTP %d: %s", resp.StatusCode, string(rb))}
	}
	var res struct {
		ID       string `json:"id"`
		ThreadID string `json:"threadId"`
	}
	_ = json.Unmarshal(rb, &res)
	return SendResult{OK: true, MessageID: res.ID, ThreadRef: res.ThreadID}
}

func (g *GmailProvider) FetchReplies(ctx context.Context) ([]InboundMessage, error) {
	tok, err := g.accessToken(ctx)
	if err != nil {
		return nil, err
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://gmail.googleapis.com/gmail/v1/users/me/messages?q=is:unread+in:inbox&maxResults=25", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := g.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var list struct {
		Messages []struct {
			ID       string `json:"id"`
			ThreadID string `json:"threadId"`
		} `json:"messages"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return nil, err
	}
	var out []InboundMessage
	for _, m := range list.Messages {
		mReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://gmail.googleapis.com/gmail/v1/users/me/messages/"+m.ID+"?format=full", nil)
		mReq.Header.Set("Authorization", "Bearer "+tok)
		mResp, err := g.Client.Do(mReq)
		if err != nil {
			continue
		}
		var detail struct {
			ID       string `json:"id"`
			ThreadID string `json:"threadId"`
			Snippet  string `json:"snippet"`
			Payload  struct {
				Headers []struct {
					Name  string `json:"name"`
					Value string `json:"value"`
				} `json:"headers"`
				Body struct {
					Data string `json:"data"`
				} `json:"body"`
				Parts []struct {
					MimeType string `json:"mimeType"`
					Body     struct {
						Data string `json:"data"`
					} `json:"body"`
				} `json:"parts"`
			} `json:"payload"`
		}
		_ = json.NewDecoder(mResp.Body).Decode(&detail)
		_ = mResp.Body.Close()

		var from, subj, msgID, inReplyTo string
		for _, h := range detail.Payload.Headers {
			switch strings.ToLower(h.Name) {
			case "from":
				from = h.Value
			case "subject":
				subj = h.Value
			case "message-id":
				msgID = h.Value
			case "in-reply-to":
				inReplyTo = h.Value
			}
		}
		fromEmail, fromName := from, ""
		if addr, err := mail.ParseAddress(from); err == nil {
			fromEmail = strings.ToLower(addr.Address)
			fromName = addr.Name
		}
		bodyText := detail.Snippet
		if detail.Payload.Body.Data != "" {
			if raw, err := base64.RawURLEncoding.DecodeString(detail.Payload.Body.Data); err == nil {
				bodyText = string(raw)
			}
		} else {
			for _, pt := range detail.Payload.Parts {
				if strings.HasPrefix(pt.MimeType, "text/plain") && pt.Body.Data != "" {
					if raw, err := base64.RawURLEncoding.DecodeString(pt.Body.Data); err == nil {
						bodyText = string(raw)
						break
					}
				}
			}
		}
		out = append(out, InboundMessage{
			ID:        detail.ID,
			FromEmail: fromEmail,
			FromName:  fromName,
			ToEmail:   g.Cfg.Persona.Email,
			Subject:   subj,
			Body:      StripQuotedReply(bodyText),
			MessageID: msgID,
			InReplyTo: inReplyTo,
			ThreadRef: detail.ThreadID,
			IsBounce:  LooksLikeBounce(fromEmail, subj, bodyText),
		})
	}
	return out, nil
}

// MicrosoftProvider talks to Microsoft Graph API using stored OAuth2 tokens (data/m365_token.json).
type MicrosoftProvider struct {
	Home   string
	Cfg    config.SellbirdConfig
	Env    config.EnvConfig
	Client *http.Client
}

func NewMicrosoftProvider(home string, cfg config.SellbirdConfig, env config.EnvConfig) *MicrosoftProvider {
	return &MicrosoftProvider{Home: home, Cfg: cfg, Env: env, Client: &http.Client{Timeout: 20 * time.Second}}
}

func (m *MicrosoftProvider) Name() string { return "microsoft" }

func (m *MicrosoftProvider) tokenPath() string {
	return filepath.Join(m.Home, "data", "m365_token.json")
}

func (m *MicrosoftProvider) IsConfigured() bool {
	if m.Env.M365ClientID == "" {
		return false
	}
	_, err := os.Stat(m.tokenPath())
	return err == nil
}

func (m *MicrosoftProvider) accessToken(ctx context.Context) (string, error) {
	b, err := os.ReadFile(m.tokenPath())
	if err != nil {
		return "", err
	}
	var tok oauthToken
	if err := json.Unmarshal(b, &tok); err != nil {
		return "", err
	}
	if tok.RefreshToken == "" {
		return tok.AccessToken, nil
	}
	tenant := m.Env.M365TenantID
	if tenant == "" {
		tenant = "common"
	}
	form := url.Values{
		"client_id":     {m.Env.M365ClientID},
		"refresh_token": {tok.RefreshToken},
		"grant_type":    {"refresh_token"},
		"scope":         {"Mail.Send Mail.ReadWrite offline_access"},
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://login.microsoftonline.com/"+tenant+"/oauth2/v2.0/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := m.Client.Do(req)
	if err != nil {
		return tok.AccessToken, nil
	}
	defer resp.Body.Close()
	var refreshed struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	if json.NewDecoder(resp.Body).Decode(&refreshed) == nil && refreshed.AccessToken != "" {
		tok.AccessToken = refreshed.AccessToken
		if refreshed.RefreshToken != "" {
			tok.RefreshToken = refreshed.RefreshToken
		}
		if updated, err := json.MarshalIndent(tok, "", "  "); err == nil {
			_ = os.WriteFile(m.tokenPath(), updated, 0o600)
		}
	}
	return tok.AccessToken, nil
}

func (m *MicrosoftProvider) SendEmail(ctx context.Context, toEmail, subject, body, threadRef, inReplyTo string) SendResult {
	tok, err := m.accessToken(ctx)
	if err != nil {
		return SendResult{Error: "Microsoft auth required: " + err.Error()}
	}
	contentType := "Text"
	content := body
	if htmlBody, ok := BuildHTMLWithSignature(m.Home, body, m.Cfg.Channels.Email.Signature, m.Cfg.Persona.Company); ok {
		contentType = "HTML"
		content = htmlBody
	}
	payload := map[string]any{
		"message": map[string]any{
			"subject": subject,
			"body": map[string]string{
				"contentType": contentType,
				"content":     content,
			},
			"toRecipients": []map[string]any{
				{"emailAddress": map[string]string{"address": toEmail}},
			},
		},
		"saveToSentItems": true,
	}
	jb, _ := json.Marshal(payload)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://graph.microsoft.com/v1.0/me/sendMail", bytes.NewReader(jb))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.Client.Do(req)
	if err != nil {
		return SendResult{Error: err.Error(), Uncertain: true}
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		rb, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return SendResult{Error: fmt.Sprintf("M365 HTTP %d: %s", resp.StatusCode, string(rb))}
	}
	return SendResult{OK: true, MessageID: fmt.Sprintf("m365-%d", time.Now().UnixNano()), ThreadRef: threadRef}
}

func (m *MicrosoftProvider) FetchReplies(ctx context.Context) ([]InboundMessage, error) {
	tok, err := m.accessToken(ctx)
	if err != nil {
		return nil, err
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://graph.microsoft.com/v1.0/me/mailFolders/inbox/messages?$filter=isRead+eq+false&$top=25", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := m.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var parsed struct {
		Value []struct {
			ID             string `json:"id"`
			ConversationID string `json:"conversationId"`
			Subject        string `json:"subject"`
			BodyPreview    string `json:"bodyPreview"`
			InternetMsgID  string `json:"internetMessageId"`
			From           struct {
				EmailAddress struct {
					Name    string `json:"name"`
					Address string `json:"address"`
				} `json:"emailAddress"`
			} `json:"from"`
		} `json:"value"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, err
	}
	var out []InboundMessage
	for _, item := range parsed.Value {
		from := strings.ToLower(item.From.EmailAddress.Address)
		out = append(out, InboundMessage{
			ID:        item.ID,
			FromEmail: from,
			FromName:  item.From.EmailAddress.Name,
			ToEmail:   m.Cfg.Persona.Email,
			Subject:   item.Subject,
			Body:      StripQuotedReply(item.BodyPreview),
			MessageID: item.InternetMsgID,
			ThreadRef: item.ConversationID,
			IsBounce:  LooksLikeBounce(from, item.Subject, item.BodyPreview),
		})
	}
	return out, nil
}
