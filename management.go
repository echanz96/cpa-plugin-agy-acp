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
		rows.WriteString(`<td><a class="btn" href="?toggle=` + urlEscape(a.Name) + "&enabled=" + next + `">` + action + "</a> ")
		rows.WriteString(`<button class="btn" onclick="relogin('` + htmlEscape(a.Name) + `')">` + reloginLabel(a) + "</button> ")
		if a.Name != defaultAccount {
			rows.WriteString(`<button class="btn danger" onclick="delAcct('` + htmlEscape(a.Name) + `')">Delete</button>`)
		}
		rows.WriteString("</td>")
		rows.WriteString("</tr>\n")
	}
	if len(accts) == 0 {
		rows.WriteString(`<tr><td colspan="7" class="muted">No accounts found.</td></tr>`)
	}
	page := strings.ReplaceAll(accountsPageHTML, "{{ROWS}}", rows.String())
	page = strings.Replace(page, "</script></body></html>", aliasesPageJS+"</script></body></html>", 1)
	return []byte(page)
}

func dash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

func reloginLabel(a AccountStatus) string {
	if a.LoggedIn {
		return "Re-login"
	}
	return "Log in"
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
 .btn{display:inline-block;padding:3px 12px;border-radius:6px;border:1px solid var(--line);text-decoration:none;color:var(--fg);background:transparent;cursor:pointer;font:inherit;font-size:13px;margin:1px 0}
 .btn:hover{border-color:var(--accent);color:var(--accent)}
 .btn.danger:hover{border-color:var(--bad);color:var(--bad)}
 .add{margin-top:20px;padding:16px;border:1px solid var(--line);border-radius:10px;background:var(--panel)}
 .add h2{font-size:14px;margin:0 0 10px}
 .add input{font:inherit;padding:6px 10px;border-radius:6px;border:1px solid var(--line);background:var(--bg);color:var(--fg);width:220px}
 .add button{font:inherit;padding:6px 14px;border-radius:6px;border:1px solid var(--accent);background:transparent;color:var(--accent);cursor:pointer}
 .box{margin-top:12px;padding:10px;border:1px dashed var(--line);border-radius:8px;font-size:13px;display:none}
 .box a{color:var(--accent);word-break:break-all}
 .box input{width:100%;box-sizing:border-box;margin-top:8px}
 .st{font-weight:600}
 .st.done{color:var(--ok)} .st.failed{color:var(--bad)} .st.waiting-code,.st.running,.st.pending{color:var(--accent)}
</style></head><body>
<div class="wrap">
 <h1>AGY Accounts</h1>
 <p class="sub">Accounts under <code>~/.gemini</code> and <code>$AGY_HOME/&lt;name&gt;/.gemini</code>. Toggling changes which accounts the agy-acp executor uses.</p>
 <table><thead><tr>
  <th>Account</th><th>Email</th><th>Login</th><th>State</th><th>OK / Fail</th><th>Last error</th><th></th>
 </tr></thead><tbody>
{{ROWS}}
 </tbody></table>

 <div class="add">
  <h2>Add account / re-login</h2>
  <input id="newName" placeholder="e.g. acc-b" autocomplete="off">
  <button onclick="addAcct()">Add &amp; get login link</button>
  <div class="box" id="loginBox">
   <div>Status: <span id="loginState" class="st"></span> <span id="loginErr" class="muted"></span></div>
   <div id="linkRow" style="display:none">1. Open this link and sign in with the <b>target Google account</b>:<br><a id="authLink" target="_blank" rel="noopener"></a></div>
   <div id="codeRow" style="display:none">2. After Google redirects you to the Antigravity page, copy that page's URL (or the code) and paste it here:<br>
    <input id="authCode" placeholder="paste authorization code or full URL" autocomplete="off">
    <button onclick="submitCode()" style="margin-top:8px">Submit code</button></div>
  </div>
 </div>

 <div class="add">
  <h2>Model aliases</h2>
  <p class="sub" style="margin:0 0 10px">Map a name to <code>&lt;model&gt;</code> or <code>&lt;account&gt;:&lt;model&gt;</code>.<br>
  Alias with a <b>dot</b> (e.g. <code>gemini-3.8-flash</code>) is advertised as that bare name and joins the candidate pool of any other upstream serving it (higher priority first, agy as failover).<br>
  Alias <b>without</b> a dot (e.g. <code>fast</code>) becomes <code>agy/fast</code>.</p>
  <input id="aliasName" placeholder="alias, e.g. fast or gemini-3.8-flash" autocomplete="off" style="width:260px">
  <input id="aliasTarget" placeholder="target, e.g. acc-b:gemini-4-neon-high" autocomplete="off" style="width:320px">
  <button onclick="saveAlias()">Save alias</button>
  <table style="margin-top:12px"><thead><tr><th>Alias</th><th>Target</th><th></th></tr></thead>
   <tbody id="aliasRows"><tr><td colspan="3" class="muted">Loading…</td></tr></tbody></table>
 </div>
</div>
<script>
let curName='';
async function addAcct(){
  const name=document.getElementById('newName').value.trim();
  if(!name){alert('account name required');return;}
  await beginLogin(name);
}
async function relogin(name){
  if(!confirm('Re-login "'+name+'"? Signing in with a different Google account will replace the current one.'))return;
  document.getElementById('newName').value=name;
  await beginLogin(name);
}
async function beginLogin(name){
  curName=name;
  const box=document.getElementById('loginBox'); box.style.display='block';
  document.getElementById('authCode').value='';
  setState('pending','');
  box.scrollIntoView({behavior:'smooth',block:'nearest'});
  try{
    const r=await fetch('/accounts/add',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({name})});
    const d=await r.json();
    if(!r.ok){setState('failed',d.error||('HTTP '+r.status));return;}
    showLink(d);
  }catch(e){setState('failed',e.message);}
}
function showLink(d){
  setState(d.state,d.error||'');
  const linkRow=document.getElementById('linkRow'), codeRow=document.getElementById('codeRow');
  if(d.link){document.getElementById('authLink').href=d.link;document.getElementById('authLink').textContent=d.link;linkRow.style.display='block';}
  if(d.state==='waiting-code'){codeRow.style.display='block';}
  if(d.state==='done'){linkRow.style.display='none';codeRow.style.display='none';setTimeout(()=>location.reload(),800);}
}
async function submitCode(){
  const code=document.getElementById('authCode').value.trim();
  if(!code){alert('paste the code or URL');return;}
  setState('running','');
  try{
    const r=await fetch('/accounts/login-code',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({name:curName,code})});
    const d=await r.json();
    if(!r.ok){setState('failed',d.error||('HTTP '+r.status));return;}
    showLink(d);
    if(d.state!=='done'){pollStatus();}
  }catch(e){setState('failed',e.message);}
}
async function pollStatus(){
  for(let i=0;i<30;i++){
    await new Promise(r=>setTimeout(r,1000));
    try{
      const r=await fetch('/accounts/login-status?name='+encodeURIComponent(curName));
      const d=await r.json();
      setState(d.state,d.error||'');
      if(d.state==='done'){location.reload();return;}
      if(d.state==='failed'){return;}
    }catch(e){}
  }
}
function setState(s,err){
  const el=document.getElementById('loginState'); el.textContent=s; el.className='st '+s;
  document.getElementById('loginErr').textContent=err||'';
}
async function delAcct(name){
  if(!confirm('Delete account "'+name+'"? This removes its login and dir.'))return;
  try{
    const r=await fetch('/accounts/delete',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({name,confirm:true})});
    const d=await r.json();
    if(!r.ok){alert('Delete failed: '+(d.error||r.status));return;}
    location.reload();
  }catch(e){alert('Delete failed: '+e.message);}
}
</script></body></html>`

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

// loadAliasesUI, saveAlias and delAlias are injected into the page script below.
const aliasesPageJS = `
async function loadAliases(){
  try{
    const r=await fetch('/aliases'); const d=await r.json();
    const tb=document.getElementById('aliasRows'); tb.innerHTML='';
    const keys=Object.keys(d.aliases||{}).sort();
    if(!keys.length){tb.innerHTML='<tr><td colspan="3" class="muted">No aliases.</td></tr>';return;}
    for(const k of keys){
      const tr=document.createElement('tr');
      tr.innerHTML='<td>agy/'+esc(k)+'</td><td class="muted">'+esc(d.aliases[k])+'</td><td></td>';
      const td=tr.lastChild; const b=document.createElement('button');
      b.className='btn danger'; b.textContent='Delete'; b.onclick=()=>delAlias(k); td.appendChild(b);
      tb.appendChild(tr);
    }
  }catch(e){}
}
async function saveAlias(){
  const alias=document.getElementById('aliasName').value.trim();
  const target=document.getElementById('aliasTarget').value.trim();
  if(!alias||!target){alert('alias and target required');return;}
  const r=await fetch('/aliases',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({alias,target})});
  if(!r.ok){const d=await r.json().catch(()=>({}));alert('Save failed: '+(d.error||r.status));return;}
  document.getElementById('aliasName').value='';document.getElementById('aliasTarget').value='';
  loadAliases();
}
async function delAlias(alias){
  if(!confirm('Delete alias '+alias+'?'))return;
  await fetch('/aliases',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({alias,delete:true})});
  loadAliases();
}
function esc(s){return (s??'').toString().replace(/[&<>"]/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;'}[c]));}
loadAliases();
`
