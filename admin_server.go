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
