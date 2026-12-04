package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// AccountStatus is the per-account view exposed to the management UI.
type AccountStatus struct {
	Name            string `json:"name"`
	Email           string `json:"email,omitempty"`
	Dir             string `json:"dir"`
	LoggedIn        bool   `json:"logged_in"`
	Enabled         bool   `json:"enabled"`
	LastError       string `json:"last_error,omitempty"`
	LastCheckedUnix int64  `json:"last_checked_unix,omitempty"`
	Requests        int64  `json:"requests"`
	Successes       int64  `json:"successes"`
	Failures        int64  `json:"failures"`
}

// pluginState is persisted to $AGY_HOME/plugin-state.json.
type pluginState struct {
	Accounts map[string]*accountState `json:"accounts"`
}

type accountState struct {
	Enabled         bool   `json:"enabled"`
	LastError       string `json:"last_error,omitempty"`
	LastCheckedUnix int64  `json:"last_checked_unix,omitempty"`
	Requests        int64  `json:"requests"`
	Successes       int64  `json:"successes"`
	Failures        int64  `json:"failures"`
}

var (
	stateMu sync.Mutex
)

func agyHome() string {
	if h := os.Getenv("AGY_HOME"); h != "" {
		return h
	}
	return os.Getenv("HOME") + "/.agy"
}

func statePath() string { return filepath.Join(agyHome(), "plugin-state.json") }

func loadState() *pluginState {
	st := &pluginState{Accounts: map[string]*accountState{}}
	raw, err := os.ReadFile(statePath())
	if err == nil {
		_ = json.Unmarshal(raw, st)
	}
	if st.Accounts == nil {
		st.Accounts = map[string]*accountState{}
	}
	return st
}

func saveState(st *pluginState) error {
	if err := os.MkdirAll(agyHome(), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := statePath() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, statePath())
}

// accountStateFor returns (creating if needed) the persisted state for an account.
// Accounts default to enabled.
func accountStateFor(st *pluginState, name string) *accountState {
	a, ok := st.Accounts[name]
	if !ok {
		a = &accountState{Enabled: true}
		st.Accounts[name] = a
	}
	return a
}

// tokenEmail reads the login email from an account's antigravity-oauth-token.
func tokenEmail(geminiDir string) (string, bool) {
	p := filepath.Join(geminiDir, "antigravity-cli", "antigravity-oauth-token")
	raw, err := os.ReadFile(p)
	if err != nil {
		return "", false
	}
	var d struct {
		IDTokenEmail string `json:"id_token_email"`
		Token        struct {
			AccessToken string `json:"access_token"`
		} `json:"token"`
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		return "", false
	}
	if d.Token.AccessToken == "" {
		return "", false
	}
	return d.IDTokenEmail, true
}

// discoverAccounts enumerates the default account (~/.gemini) and every
// per-account dir under $AGY_HOME/<name>/.gemini.
func discoverAccounts() []AccountStatus {
	st := loadState()
	stateMu.Lock()
	defer stateMu.Unlock()

	var out []AccountStatus
	// default account
	add := func(name, dir string) {
		email, ok := tokenEmail(dir)
		as := accountStateFor(st, name)
		out = append(out, AccountStatus{
			Name:            name,
			Email:           email,
			Dir:             dir,
			LoggedIn:        ok,
			Enabled:         as.Enabled,
			LastError:       as.LastError,
			LastCheckedUnix: as.LastCheckedUnix,
			Requests:        as.Requests,
			Successes:       as.Successes,
			Failures:        as.Failures,
		})
	}
	add(defaultAccount, filepath.Join(os.Getenv("HOME"), ".gemini"))

	home := agyHome()
	if entries, err := os.ReadDir(home); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			name := e.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			dir := filepath.Join(home, name, ".gemini")
			if _, err := os.Stat(dir); err != nil {
				continue
			}
			add(name, dir)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Name == defaultAccount {
			return true
		}
		if out[j].Name == defaultAccount {
			return false
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// accountEnabled reports whether an account may serve requests.
func accountEnabled(name string) bool {
	st := loadState()
	stateMu.Lock()
	defer stateMu.Unlock()
	a, ok := st.Accounts[name]
	if !ok {
		return true // default enabled
	}
	return a.Enabled
}

// setAccountEnabled flips the persisted enabled flag.
func setAccountEnabled(name string, enabled bool) error {
	st := loadState()
	stateMu.Lock()
	defer stateMu.Unlock()
	a := accountStateFor(st, name)
	a.Enabled = enabled
	return saveState(st)
}

// recordResult updates per-account request counters and last error.
func recordResult(name string, ok bool, errMsg string) {
	st := loadState()
	stateMu.Lock()
	defer stateMu.Unlock()
	a := accountStateFor(st, name)
	a.Requests++
	if ok {
		a.Successes++
		a.LastError = ""
	} else {
		a.Failures++
		a.LastError = truncate(errMsg, 300)
	}
	a.LastCheckedUnix = time.Now().Unix()
	_ = saveState(st)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
