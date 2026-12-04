package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// managementRoutes declares the plugin's management API and browser page.
// Management routes live under /v0/management/ (authenticated); the resource
// page lives under /v0/resource/plugins/agy-acp/ (browser, unauthenticated).
func managementRoutes() pluginapi.ManagementRegistrationResponse {
	handler := &agyManagementHandler{}
	return pluginapi.ManagementRegistrationResponse{
		Routes: []pluginapi.ManagementRoute{
			{
				Method:      http.MethodGet,
				Path:        "/agy-acp/accounts",
				Description: "List agy accounts with login/enabled/usage status",
				Handler:     handler,
			},
			{
				Method:      http.MethodPost,
				Path:        "/agy-acp/accounts/toggle",
				Description: "Enable or disable an agy account",
				Handler:     handler,
			},
		},
		Resources: []pluginapi.ResourceRoute{
			{
				Path:        "/accounts",
				Menu:        "AGY Accounts",
				Description: "agy account status and enable/disable",
				Handler:     handler,
			},
		},
	}
}

type agyManagementHandler struct{}

func (h *agyManagementHandler) HandleManagement(_ context.Context, req pluginapi.ManagementRequest) (pluginapi.ManagementResponse, error) {
	// Browser resource page + its GET-based toggle actions.
	if req.Method == http.MethodGet && strings.HasSuffix(req.Path, "/accounts") {
		// ?toggle=<name>&enabled=0|1 performs a toggle from the resource page,
		// then returns the refreshed page. (Resource routes are GET-only.)
		if name := req.Query.Get("toggle"); name != "" {
			enabled := req.Query.Get("enabled") != "0"
			_ = setAccountEnabled(name, enabled)
		}
		return pluginapi.ManagementResponse{
			StatusCode: http.StatusOK,
			Headers:    http.Header{"Content-Type": []string{"text/html; charset=utf-8"}},
			Body:       renderAccountsPage(),
		}, nil
	}

	// Programmatic management API.
	switch {
	case req.Method == http.MethodGet && strings.HasSuffix(req.Path, "/accounts"):
		return jsonResp(http.StatusOK, map[string]any{"accounts": discoverAccounts()})

	case req.Method == http.MethodPost && strings.HasSuffix(req.Path, "/accounts/toggle"):
		var body struct {
			Name    string `json:"name"`
			Enabled *bool  `json:"enabled"`
		}
		if err := json.Unmarshal(req.Body, &body); err != nil || body.Name == "" || body.Enabled == nil {
			return jsonResp(http.StatusBadRequest, map[string]any{
				"error": "body must be {\"name\":\"<account>\",\"enabled\":true|false}",
			})
		}
		if err := setAccountEnabled(body.Name, *body.Enabled); err != nil {
			return jsonResp(http.StatusInternalServerError, map[string]any{"error": err.Error()})
		}
		return jsonResp(http.StatusOK, map[string]any{"name": body.Name, "enabled": *body.Enabled})

	default:
		return jsonResp(http.StatusNotFound, map[string]any{"error": "not found"})
	}
}

func jsonResp(status int, v any) (pluginapi.ManagementResponse, error) {
	b, _ := json.Marshal(v)
	return pluginapi.ManagementResponse{
		StatusCode: status,
		Headers:    http.Header{"Content-Type": []string{"application/json"}},
		Body:       b,
	}, nil
}

// accountsPageHTML is a self-contained page rendered server-side with the
// current account list; toggles navigate to ?toggle=<name>&enabled=<0|1>.
func renderAccountsPage() []byte {
	accts := discoverAccounts()
	var rows strings.Builder
	for _, a := range accts {
		login := `<span class="pill off">not signed in</span>`
		if a.LoggedIn {
			login = `<span class="pill on">signed in</span>`
		}
		state := `<span class="pill off">disabled</span>`
		action := "Enable"
		next := "1"
		if a.Enabled {
			state = `<span class="pill on">enabled</span>`
			action = "Disable"
			next = "0"
		}
		lastErr := a.LastError
		rows.WriteString("<tr>")
		rows.WriteString("<td>" + htmlEscape(a.Name) + "</td>")
		rows.WriteString(`<td class="muted">` + htmlEscape(dash(a.Email)) + "</td>")
		rows.WriteString("<td>" + login + "</td>")
		rows.WriteString("<td>" + state + "</td>")
		rows.WriteString(`<td class="muted">` + itoa(a.Successes) + " / " + itoa(a.Failures) + "</td>")
		rows.WriteString(`<td class="err" title="` + htmlEscape(lastErr) + `">` + htmlEscape(lastErr) + "</td>")
		rows.WriteString(`<td><a class="btn" href="?toggle=` + urlEscape(a.Name) + "&enabled=" + next + `">` + action + "</a></td>")
		rows.WriteString("</tr>\n")
	}
	if len(accts) == 0 {
		rows.WriteString(`<tr><td colspan="7" class="muted">No accounts found.</td></tr>`)
	}
	return []byte(strings.ReplaceAll(accountsPageHTML, "{{ROWS}}", rows.String()))
}

func dash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

const accountsPageHTML = `<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>AGY Accounts</title>
<style>
 :root{--bg:#0f1115;--panel:#171a21;--line:#2a2f3a;--fg:#e6e9ef;--muted:#8b93a3;--ok:#3fb950;--bad:#f85149;--accent:#4493f8}
 @media (prefers-color-scheme:light){:root{--bg:#f6f7f9;--panel:#fff;--line:#e3e6eb;--fg:#1f2328;--muted:#6b7280}}
 body{margin:0;font:14px/1.5 system-ui,-apple-system,Segoe UI,Roboto,sans-serif;background:var(--bg);color:var(--fg)}
 .wrap{max-width:960px;margin:32px auto;padding:0 16px}
 h1{font-size:18px;margin:0 0 4px}
 .sub{color:var(--muted);margin:0 0 20px}
 table{width:100%;border-collapse:collapse;background:var(--panel);border:1px solid var(--line);border-radius:10px;overflow:hidden}
 th,td{padding:10px 12px;text-align:left;border-bottom:1px solid var(--line)}
 th{font-weight:600;color:var(--muted);font-size:12px;text-transform:uppercase;letter-spacing:.04em}
 tr:last-child td{border-bottom:none}
 .pill{display:inline-block;padding:1px 8px;border-radius:999px;font-size:12px;border:1px solid}
 .on{color:var(--ok);border-color:var(--ok)} .off{color:var(--bad);border-color:var(--bad)}
 .muted{color:var(--muted)}
 .err{color:var(--bad);font-size:12px;max-width:260px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
 .btn{display:inline-block;padding:3px 12px;border-radius:6px;border:1px solid var(--line);text-decoration:none;color:var(--fg)}
 .btn:hover{border-color:var(--accent);color:var(--accent)}
</style></head><body>
<div class="wrap">
 <h1>AGY Accounts</h1>
 <p class="sub">Accounts discovered under <code>~/.gemini</code> and <code>$AGY_HOME/&lt;name&gt;/.gemini</code>. Toggling changes which accounts the agy-acp executor will use.</p>
 <table><thead><tr>
  <th>Account</th><th>Email</th><th>Login</th><th>State</th><th>OK / Fail</th><th>Last error</th><th></th>
 </tr></thead><tbody>
{{ROWS}}
 </tbody></table>
</div></body></html>`

// --- small helpers (avoid importing html/url for a few calls) ---

func htmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;")
	return r.Replace(s)
}

func urlEscape(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			b.WriteByte(c)
		} else {
			const hex = "0123456789ABCDEF"
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&0xF])
		}
	}
	return b.String()
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
