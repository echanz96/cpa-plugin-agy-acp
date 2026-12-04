package main

import (
	"encoding/json"
	"log"
	"net"
	"net/http"
	"os"
	"sync"
	"time"
)

// startAdminServer launches a small standalone admin HTTP server on
// 127.0.0.1:$AGY_ACP_ADMIN_PORT (default 8765). It exposes the account list
// and enable/disable toggles without depending on CLIProxyAPI's plugin
// management-route machinery, which does not reliably deliver routes for
// c-shared plugins on some 8.x builds.
//
// Endpoints:
//
//	GET  /                -> HTML page
//	GET  /accounts        -> JSON list
//	POST /accounts/toggle -> {"name":"<acct>","enabled":true|false}
//	GET  /accounts/toggle?name=<acct>&enabled=0|1  (used by the page links)
//
// Set AGY_ACP_ADMIN_PORT=0 or AGY_ACP_ADMIN_DISABLE=1 to disable.
func startAdminServer() {
	if os.Getenv("AGY_ACP_ADMIN_DISABLE") == "1" {
		return
	}
	port := os.Getenv("AGY_ACP_ADMIN_PORT")
	if port == "" {
		port = "8765"
	}
	if port == "0" {
		return
	}
	addr := net.JoinHostPort("127.0.0.1", port)
	mux := http.NewServeMux()
	mux.HandleFunc("/", serveAdminPage)
	mux.HandleFunc("/accounts", serveAccountsJSON)
	mux.HandleFunc("/accounts/toggle", serveToggle)
	mux.HandleFunc("/accounts/add", serveAdd)
	mux.HandleFunc("/accounts/login-code", serveLoginCode)
	mux.HandleFunc("/accounts/login-status", serveLoginStatus)
	mux.HandleFunc("/accounts/delete", serveDelete)
	mux.HandleFunc("/aliases", serveAliases)

	var once sync.Once
	once.Do(func() {
		go func() {
			srv := &http.Server{
				Addr:              addr,
				Handler:           mux,
				ReadHeaderTimeout: 5 * time.Second,
			}
			if err := srv.ListenAndServe(); err != nil {
				log.Printf("agy-acp admin server (%s) stopped: %v", addr, err)
			}
		}()
	})
}

func serveAdminPage(w http.ResponseWriter, r *http.Request) {
	// Resource-style GET toggle from the page.
	if r.Method == http.MethodGet {
		if name := r.URL.Query().Get("toggle"); name != "" {
			enabled := r.URL.Query().Get("enabled") != "0"
			if err := setAccountEnabled(name, enabled); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
	}
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(renderAccountsPage())
}

func serveAccountsJSON(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"accounts": discoverAccounts()})
}

func serveToggle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := r.URL.Query().Get("name")
	var enabled bool
	if r.Method == http.MethodPost {
		var body struct {
			Name    string `json:"name"`
			Enabled *bool  `json:"enabled"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Name == "" || body.Enabled == nil {
			http.Error(w, `body must be {"name":"<account>","enabled":true|false}`, http.StatusBadRequest)
			return
		}
		name, enabled = body.Name, *body.Enabled
	} else {
		if name == "" {
			http.Error(w, "name required", http.StatusBadRequest)
			return
		}
		enabled = r.URL.Query().Get("enabled") != "0"
	}
	if err := setAccountEnabled(name, enabled); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"name": name, "enabled": enabled})
}

// POST /accounts/add {"name":"acc-b"} -> starts login, returns {name,state,link}
func serveAdd(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Name == "" {
		writeJSONErr(w, http.StatusBadRequest, `body must be {"name":"acc-b"}`)
		return
	}
	_, err := startLogin(body.Name)
	if err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// Give the subprocess a moment to print the link.
	for i := 0; i < 50; i++ {
		if s := loginSnapshot(body.Name); s != nil && (s.Link != "" || s.State == "failed") {
			break
		}
		time.Sleep(time.Duration(100e6))
	}
	snap := loginSnapshot(body.Name)
	writeJSON(w, http.StatusOK, loginJSON(snap))
}

// POST /accounts/login-code {"name":"acc-b","code":"<code or url>"}
// GET  /accounts/login-code?name=acc-b&code=...  (rarely used)
func serveLoginCode(w http.ResponseWriter, r *http.Request) {
	var name, code string
	if r.Method == http.MethodPost {
		var body struct {
			Name string `json:"name"`
			Code string `json:"code"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSONErr(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		name, code = body.Name, body.Code
	} else {
		name, code = r.URL.Query().Get("name"), r.URL.Query().Get("code")
	}
	s := getLogin(name)
	if s == nil {
		writeJSONErr(w, http.StatusNotFound, "no login session for "+name)
		return
	}
	if err := s.submitCode(code); err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// Wait briefly for completion.
	for i := 0; i < 100; i++ {
		snap := loginSnapshot(name)
		if snap != nil && (snap.State == "done" || snap.State == "failed") {
			break
		}
		time.Sleep(time.Duration(100e6))
	}
	writeJSON(w, http.StatusOK, loginJSON(loginSnapshot(name)))
}

// GET /accounts/login-status?name=acc-b
func serveLoginStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, loginJSON(loginSnapshot(r.URL.Query().Get("name"))))
}

// POST /accounts/delete {"name":"acc-b","confirm":true}
func serveDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Name    string `json:"name"`
		Confirm bool   `json:"confirm"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Name == "" {
		writeJSONErr(w, http.StatusBadRequest, `body must be {"name":"acc-b","confirm":true}`)
		return
	}
	if !body.Confirm {
		writeJSONErr(w, http.StatusBadRequest, "set confirm:true to delete")
		return
	}
	if err := deleteAccount(body.Name); err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": body.Name})
}

func loginJSON(s *loginSession) map[string]any {
	if s == nil {
		return map[string]any{"state": "none"}
	}
	return map[string]any{
		"name":  s.Name,
		"state": s.State,
		"link":  s.Link,
		"email": func() string { e, _ := tokenEmail(s.Dir); return e }(),
		"error": s.Error,
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

// /aliases
//
//	GET                 -> {"aliases":{alias:target,...}}
//	POST {"alias","target"} -> set
//	POST {"alias","delete":true} -> delete
func serveAliases(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"aliases": loadAliases()})
	case http.MethodPost:
		var body struct {
			Alias  string `json:"alias"`
			Target string `json:"target"`
			Delete bool   `json:"delete"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Alias == "" {
			writeJSONErr(w, http.StatusBadRequest, "alias required")
			return
		}
		var err error
		if body.Delete {
			err = deleteAlias(body.Alias)
		} else {
			err = setAlias(body.Alias, body.Target)
		}
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"aliases": loadAliases()})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}
