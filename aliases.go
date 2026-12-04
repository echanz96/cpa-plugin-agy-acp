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
// The alias is what clients call; the target is what agy receives. Aliases
// are stored in $AGY_HOME/aliases.json:
//
//	{ "fast": "acc-b:gemini-4-neon-low", "smart": "gemini-pro-orchestrator" }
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

// builtinLegacyModels maps well-known client model names (that also exist on
// other upstreams) to a real agy model. They are advertised as bare model IDs
// so CLIProxyAPI can put agy in the candidate pool for those names: a higher
// priority upstream is tried first and agy serves as failover.
var builtinLegacyModels = map[string]string{
	"gemini-3.8-flash":  "gemini-4-hydrogen-low",
	"gemini-4-hydrogen": "gemini-4-hydrogen-low",
}

// resolveModel resolves an incoming model ID (already prefix-stripped) to an
// account + agy model, following one level of aliasing.
func resolveModel(id string) (account, agyModel string) {
	id = strings.TrimSpace(id)
	acct, model := parseTarget(id)
	if aliases := loadAliases(); aliases != nil {
		// Only bare alias names (no ':' and no account prefix already applied
		// to a real model) are looked up; an alias wins over a same-named model.
		if target, ok := aliases[id]; ok {
			return parseTarget(target)
		}
	}
	// Built-in compatibility names (default account).
	if m, ok := builtinLegacyModels[id]; ok {
		return defaultAccount, m
	}
	return acct, model
}

// aliasModelInfos returns ModelInfo entries for aliases, so they show up in
// /v1/models alongside the real models.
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
		out = append(out, pluginapi.ModelInfo{
			ID:                  modelPrefix + e.alias,
			Object:              "model",
			Type:                providerName,
			DisplayName:         e.alias + " → " + model,
			Name:                e.alias,
			ContextLength:       1048576,
			MaxCompletionTokens: 65536,
		})
	}
	return out
}

type errStr string

func (e errStr) Error() string { return string(e) }
