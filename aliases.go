package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// Aliases maps a user-facing model name to a target. Target forms:
//
//	"gemini-4-neon-high"          -> default account, that agy model
//	"acc-b:gemini-4-neon-high"    -> account acc-b, that agy model
//
// Alias key forms:
//
//	"fast"                 -> advertised as "agy/fast" (own namespace)
//	"gemini-3.8-flash"     -> advertised as the bare name, so it joins the
//	                          candidate pool of any other upstream serving it
//	                          (higher-priority upstreams first, agy as failover)
//
// Stored in $AGY_HOME/aliases.json:
//
//	{ "fast": "acc-b:gemini-4-neon-low", "gemini-3.8-flash": "gemini-4-hydrogen-low" }
type aliasFile struct {
	Aliases map[string]string `json:"aliases"`
}

func aliasesPath() string { return filepath.Join(agyHome(), "aliases.json") }

func loadAliases() map[string]string {
	out := map[string]string{}
	raw, err := os.ReadFile(aliasesPath())
	if err != nil {
		return out
	}
	var f aliasFile
	if json.Unmarshal(raw, &f) == nil && f.Aliases != nil {
		for k, v := range f.Aliases {
			k, v = strings.TrimSpace(k), strings.TrimSpace(v)
			if k != "" && v != "" {
				out[k] = v
			}
		}
	}
	return out
}

func saveAliases(m map[string]string) error {
	if err := os.MkdirAll(agyHome(), 0o755); err != nil {
		return err
	}
	raw, _ := json.MarshalIndent(aliasFile{Aliases: m}, "", "  ")
	tmp := aliasesPath() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, aliasesPath())
}

func setAlias(alias, target string) error {
	alias = strings.TrimSpace(alias)
	target = strings.TrimSpace(target)
	if alias == "" || target == "" {
		return errStr("alias and target are required")
	}
	if strings.ContainsAny(alias, " :") {
		return errStr("alias must not contain spaces or ':'")
	}
	m := loadAliases()
	m[alias] = target
	return saveAliases(m)
}

func deleteAlias(alias string) error {
	m := loadAliases()
	delete(m, alias)
	return saveAliases(m)
}

// aliasTargets returns alias -> parsed (account, agyModel).
func aliasTargets() map[string][2]string {
	out := map[string][2]string{}
	for k, v := range loadAliases() {
		acct, model := parseTarget(v)
		out[k] = [2]string{acct, model}
	}
	return out
}

// parseTarget parses "account:model" or "model".
func parseTarget(s string) (account, model string) {
	s = strings.TrimSpace(strings.TrimPrefix(s, modelPrefix))
	account = defaultAccount
	if i := strings.Index(s, ":"); i >= 0 {
		if i > 0 {
			account = s[:i]
		}
		s = s[i+1:]
	}
	return account, s
}

// resolveModel resolves an incoming model ID (already prefix-stripped) to an
// account + agy model via the alias table. If no alias matches, the id is
// treated as an agy model on the default account.
func resolveModel(id string) (account, agyModel string) {
	id = strings.TrimSpace(id)
	if target, ok := loadAliases()[id]; ok {
		return parseTarget(target)
	}
	return parseTarget(id)
}

// aliasModelInfos returns ModelInfo entries for aliases so they show up in
// /v1/models. An alias key containing a dot is advertised bare (joins the
// candidate pool of any same-named upstream); otherwise it is advertised as
// "agy/<alias>".
func aliasModelInfos() []pluginapi.ModelInfo {
	type kv struct{ alias, target string }
	var list []kv
	for a, t := range loadAliases() {
		list = append(list, kv{a, t})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].alias < list[j].alias })
	out := make([]pluginapi.ModelInfo, 0, len(list))
	for _, e := range list {
		_, model := parseTarget(e.target)
		id := modelPrefix + e.alias
		if strings.Contains(e.alias, ".") {
			id = e.alias // bare: participate in same-name pools
		}
		out = append(out, pluginapi.ModelInfo{
			ID:                  id,
			Object:              "model",
			Type:                providerName,
			DisplayName:         id + " → " + model,
			Name:                e.alias,
			ContextLength:       1048576,
			MaxCompletionTokens: 65536,
		})
	}
	return out
}

type errStr string

func (e errStr) Error() string { return string(e) }
