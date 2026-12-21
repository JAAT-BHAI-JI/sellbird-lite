package collectors

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"golang.org/x/net/websocket"
)

// LooksLikeSPAShell detects minimal HTML responses that require JS execution (e.g., React/Next/Vite empty shells).
func LooksLikeSPAShell(htmlBody string) bool {
	low := strings.ToLower(htmlBody)
	if len(htmlBody) > 12000 {
		return false
	}
	hasRoot := strings.Contains(low, `id="root"`) || strings.Contains(low, `id="app"`) || strings.Contains(low, `id="__next"`)
	hasScript := strings.Contains(low, "<script")
	hasEnableJS := strings.Contains(low, "enable javascript") || strings.Contains(low, "requires javascript")
	return (hasRoot && hasScript && len(htmlBody) < 6000) || hasEnableJS
}

// FetchViaObscuraCDP optionally connects to a running Obscura/CDP browser endpoint
// (e.g. http://127.0.0.1:9222) to render a JS-only page without bundling Chromium.
func FetchViaObscuraCDP(ctx context.Context, cdpBaseURL, targetURL string) (string, error) {
	cdpBaseURL = strings.TrimRight(strings.TrimSpace(cdpBaseURL), "/")
	if cdpBaseURL == "" {
		return "", fmt.Errorf("OBSCURA_CDP_URL not configured")
	}
	client := &http.Client{Timeout: 15 * time.Second}

	var wsURL string
	if strings.HasPrefix(cdpBaseURL, "ws://") || strings.HasPrefix(cdpBaseURL, "wss://") {
		wsURL = cdpBaseURL
	} else {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, cdpBaseURL+"/json/new?"+targetURL, nil)
		resp, err := client.Do(req)
		if err != nil {
			req2, _ := http.NewRequestWithContext(ctx, http.MethodGet, cdpBaseURL+"/json/list", nil)
			resp, err = client.Do(req2)
			if err != nil {
				return "", err
			}
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		var single struct {
			ID                   string `json:"id"`
			WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
		}
		if err := json.Unmarshal(raw, &single); err == nil && single.WebSocketDebuggerURL != "" {
			wsURL = single.WebSocketDebuggerURL
			if single.ID != "" {
				defer func() {
					closeReq, _ := http.NewRequest(http.MethodGet, cdpBaseURL+"/json/close/"+single.ID, nil)
					if cr, err := client.Do(closeReq); err == nil {
						_ = cr.Body.Close()
					}
				}()
			}
		} else {
			var list []struct {
				WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
			}
			if err := json.Unmarshal(raw, &list); err == nil && len(list) > 0 {
				wsURL = list[0].WebSocketDebuggerURL
			}
		}
	}
	if wsURL == "" {
		return "", fmt.Errorf("no CDP WebSocket target returned by %s", cdpBaseURL)
	}

	ws, err := websocket.Dial(wsURL, "", "http://localhost/")
	if err != nil {
		return "", err
	}
	defer ws.Close()
	_ = ws.SetDeadline(time.Now().Add(20 * time.Second))

	sendCmd := func(id int, method string, params map[string]any) (map[string]any, error) {
		msg, _ := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
		if _, err := ws.Write(msg); err != nil {
			return nil, err
		}
		for {
			var reply string
			if err := websocket.Message.Receive(ws, &reply); err != nil {
				return nil, err
			}
			var parsed map[string]any
			if err := json.Unmarshal([]byte(reply), &parsed); err != nil {
				continue
			}
			if rid, ok := parsed["id"].(float64); ok && int(rid) == id {
				return parsed, nil
			}
		}
	}

	if _, err := sendCmd(1, "Page.enable", map[string]any{}); err != nil {
		return "", err
	}
	if _, err := sendCmd(2, "Page.navigate", map[string]any{"url": targetURL}); err != nil {
		return "", err
	}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(2500 * time.Millisecond):
	}
	res, err := sendCmd(3, "Runtime.evaluate", map[string]any{
		"expression":    "document.documentElement ? document.documentElement.outerHTML : ''",
		"returnByValue": true,
	})
	if err != nil {
		return "", err
	}
	if resultObj, ok := res["result"].(map[string]any); ok {
		if inner, ok := resultObj["result"].(map[string]any); ok {
			if val, ok := inner["value"].(string); ok {
				return val, nil
			}
		}
	}
	return "", fmt.Errorf("empty DOM returned from CDP")
}
