// Package main implements the cpa-plugin-agy-acp CLIProxyAPI dynamic plugin.
//
// It exposes agy (Google Antigravity CLI) as a streaming executor: each
// inference request is served by an `agy acp` subprocess speaking the Agent
// Client Protocol (ACP, JSON-RPC over stdio). Requests are stateless on the
// agy side — every request gets a fresh ACP session built from the client's
// full message history — because the downstream clients we target resend the
// whole conversation on every call.
//
// Build (needs Go 1.24+):
//
//	go build -buildmode=c-shared -o agy-acp.so .
//
// Place the .so under CLIProxyAPI's plugins/ dir and add a matching auth file
// with "type": "agy-acp" (see README.md). Account selection: model IDs use the
// form "agy/<account>:<agy-model>", e.g. "agy/acc-b:gemini-4-neon-high"; a bare
// "agy/<agy-model>" uses the default account (plain ~/.gemini).
package main

/*
#include <stdint.h>
#include <stdlib.h>

typedef struct {
	void* ptr;
	size_t len;
} cliproxy_buffer;

typedef int (*cliproxy_host_call_fn)(void*, const char*, const uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_host_free_fn)(void*, size_t);

typedef struct {
	uint32_t abi_version;
	void* host_ctx;
	cliproxy_host_call_fn call;
	cliproxy_host_free_fn free_buffer;
} cliproxy_host_api;

typedef int (*cliproxy_plugin_call_fn)(char*, uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_plugin_free_fn)(void*, size_t);
typedef void (*cliproxy_plugin_shutdown_fn)(void);

typedef struct {
	uint32_t abi_version;
	cliproxy_plugin_call_fn call;
	cliproxy_plugin_free_fn free_buffer;
	cliproxy_plugin_shutdown_fn shutdown;
} cliproxy_plugin_api;

static int agy_call_host(cliproxy_host_api* api, const char* method, const uint8_t* request, size_t request_len, cliproxy_buffer* response) {
	return api->call(api->host_ctx, method, request, request_len, response);
}
static void agy_free_host_buffer(cliproxy_host_api* api, void* ptr, size_t len) {
	api->free_buffer(ptr, len);
}

extern int cliproxyPluginCall(char*, uint8_t*, size_t, cliproxy_buffer*);
extern void cliproxyPluginFree(void*, size_t);
extern void cliproxyPluginShutdown(void);
*/
import "C"

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const (
	providerName = "agy-acp"
	pluginVer    = "0.1.0"

	// modelPrefix is stripped from incoming model IDs before parsing.
	// Incoming IDs look like "agy/acc-b:gemini-4-neon-high".
	modelPrefix = "agy/"

	// defaultAccount maps to agy's default gemini dir (~/.gemini).
	defaultAccount = "default"
)

var (
	hostAPI *C.cliproxy_host_api
	streams sync.Map // streamID -> *streamState
)

// streamState is the per-request bridge between the plugin goroutine and the
// host stream reader. The host pulls chunks by calling plugin methods while
// our goroutine feeds it; a simple channel handoff keeps ordering exact.
type streamState struct {
	ch     chan pluginapi.ExecutorStreamChunk
	closed atomic.Bool
}

// -----------------------------------------------------------------------------
// C ABI exports
// -----------------------------------------------------------------------------

func main() {}

//export cliproxy_plugin_init
func cliproxy_plugin_init(host *C.cliproxy_host_api, plugin *C.cliproxy_plugin_api) C.int {
	if plugin == nil {
		return 1
	}
	hostAPI = host
	plugin.abi_version = C.uint32_t(pluginabi.ABIVersion)
	plugin.call = C.cliproxy_plugin_call_fn(C.cliproxyPluginCall)
	plugin.free_buffer = C.cliproxy_plugin_free_fn(C.cliproxyPluginFree)
	plugin.shutdown = C.cliproxy_plugin_shutdown_fn(C.cliproxyPluginShutdown)
	startAdminServer()
	return 0
}

//export cliproxyPluginCall
func cliproxyPluginCall(method *C.char, request *C.uint8_t, requestLen C.size_t, response *C.cliproxy_buffer) C.int {
	if response != nil {
		response.ptr = nil
		response.len = 0
	}
	if method == nil {
		writeResponse(response, errorEnvelope("invalid_method", "method is required"))
		return 1
	}
	var reqBytes []byte
	if request != nil && requestLen > 0 {
		reqBytes = C.GoBytes(unsafe.Pointer(request), C.int(requestLen))
	}
	raw, errHandle := handleMethod(C.GoString(method), reqBytes)
	if errHandle != nil {
		writeResponse(response, errorEnvelope("plugin_error", errHandle.Error()))
		return 1
	}
	writeResponse(response, raw)
	return 0
}

//export cliproxyPluginFree
func cliproxyPluginFree(ptr unsafe.Pointer, _ C.size_t) {
	if ptr != nil {
		C.free(ptr)
	}
}

//export cliproxyPluginShutdown
func cliproxyPluginShutdown() {}

// -----------------------------------------------------------------------------
// Host calls (async streaming)
// -----------------------------------------------------------------------------

func hostCall(method string, request []byte) ([]byte, error) {
	if hostAPI == nil || hostAPI.call == nil {
		return nil, fmt.Errorf("host API unavailable")
	}
	cMethod := C.CString(method)
	defer C.free(unsafe.Pointer(cMethod))
	var cReq unsafe.Pointer
	var reqLen C.size_t
	if len(request) > 0 {
		cReq = C.CBytes(request)
		defer C.free(cReq)
		reqLen = C.size_t(len(request))
	}
	var resp C.cliproxy_buffer
	rc := C.agy_call_host(hostAPI, cMethod, (*C.uint8_t)(cReq), reqLen, &resp)
	var out []byte
	if resp.ptr != nil && resp.len > 0 {
		out = C.GoBytes(resp.ptr, C.int(resp.len))
	}
	if resp.ptr != nil && hostAPI.free_buffer != nil {
		C.agy_free_host_buffer(hostAPI, resp.ptr, resp.len)
	}
	if rc != 0 {
		return out, fmt.Errorf("host call %s returned %d", method, int(rc))
	}
	return out, nil
}

// -----------------------------------------------------------------------------
// RPC dispatch
// -----------------------------------------------------------------------------

func handleMethod(method string, request []byte) ([]byte, error) {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		return okEnvelope(registration{
			SchemaVersion: negotiatedSchemaVersion(request),
			Metadata: pluginapi.Metadata{
				Name:             providerName,
				Version:          pluginVer,
				Author:           "echanz96",
				GitHubRepository: "https://github.com/echanz96/cpa-plugin-agy-acp",
			},
			Capabilities: registrationCapability{
				ModelProvider:         true,
				Executor:              true,
				Management:            true,
				ExecutorModelScope:    pluginapi.ExecutorModelScopeBoth,
				ExecutorInputFormats:  []string{"chat-completions"},
				ExecutorOutputFormats: []string{"chat-completions"},
			},
		})
	case pluginabi.MethodModelStatic, pluginabi.MethodModelForAuth:
		return okEnvelope(pluginapi.ModelResponse{Provider: providerName, Models: staticModels()})
	case pluginabi.MethodManagementRegister:
		return okEnvelope(managementRoutes())
	case pluginabi.MethodManagementHandle:
		return handleManagement(request)
	case pluginabi.MethodExecutorIdentifier:
		return okEnvelope(identifierResponse{Identifier: providerName})
	case pluginabi.MethodExecutorExecute:
		return handleExecute(request)
	case pluginabi.MethodExecutorExecuteStream:
		return handleExecuteStream(request)
	case pluginabi.MethodExecutorCountTokens:
		return errorEnvelope("unsupported", "count_tokens is not implemented"), nil
	case pluginabi.MethodExecutorHTTPRequest:
		return errorEnvelope("unsupported", "http_request is not implemented"), nil
	default:
		return errorEnvelope("unknown_method", "unknown method: "+method), nil
	}
}

// negotiatedSchemaVersion returns the JSON contract version to advertise. It is
// never newer than the SDK this plugin was built against, and never newer than
// the host's own schema (the host sends its version on register/reconfigure).
// This plugin only uses APIs present since schema 6, so a 6.x host works too.
func negotiatedSchemaVersion(request []byte) uint32 {
	version := pluginabi.SchemaVersion
	var req struct {
		SchemaVersion uint32 `json:"schema_version"`
	}
	if len(request) > 0 && json.Unmarshal(request, &req) == nil && req.SchemaVersion > 0 && req.SchemaVersion < version {
		version = req.SchemaVersion
	}
	return version
}

// -----------------------------------------------------------------------------
// Envelopes & registration
// -----------------------------------------------------------------------------

type envelope struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *envelopeError  `json:"error,omitempty"`
}

type envelopeError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type identifierResponse struct {
	Identifier string `json:"identifier"`
}

type registration struct {
	SchemaVersion uint32                 `json:"schema_version"`
	Metadata      pluginapi.Metadata     `json:"metadata"`
	Capabilities  registrationCapability `json:"capabilities"`
}

type registrationCapability struct {
	ModelProvider         bool                         `json:"model_provider"`
	Executor              bool                         `json:"executor"`
	Management            bool                         `json:"management_api"`
	ExecutorModelScope    pluginapi.ExecutorModelScope `json:"executor_model_scope"`
	ExecutorInputFormats  []string                     `json:"executor_input_formats,omitempty"`
	ExecutorOutputFormats []string                     `json:"executor_output_formats,omitempty"`
}

// handleManagement dispatches management.handle RPCs to the handler.
func handleManagement(request []byte) ([]byte, error) {
	var req pluginapi.ManagementRequest
	if err := json.Unmarshal(request, &req); err != nil {
		return nil, fmt.Errorf("decode management request: %w", err)
	}
	resp, err := (&agyManagementHandler{}).HandleManagement(context.Background(), req)
	if err != nil {
		return nil, err
	}
	return okEnvelope(resp)
}

func okEnvelope(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return json.Marshal(envelope{OK: true, Result: raw})
}

func errorEnvelope(code, msg string) []byte {
	b, _ := json.Marshal(envelope{OK: false, Error: &envelopeError{Code: code, Message: msg}})
	return b
}

func writeResponse(resp *C.cliproxy_buffer, data []byte) {
	if resp == nil {
		return
	}
	if len(data) == 0 {
		return
	}
	ptr := C.CBytes(data)
	resp.ptr = ptr
	resp.len = C.size_t(len(data))
}

// -----------------------------------------------------------------------------
// Models
// -----------------------------------------------------------------------------

// The agy model catalogue is dynamic (it depends on the logged-in tier), so we
// publish a stable subset with bare model IDs. Account-prefixed variants are
// still routable even if not listed here.
func staticModels() []pluginapi.ModelInfo {
	specs := []struct{ id, name string }{
		{"gemini-4-neon-high", "Gemini 4 Neon (High)"},
		{"gemini-4-neon-medium", "Gemini 4 Neon (Medium)"},
		{"gemini-4-neon-low", "Gemini 4 Neon (Low)"},
		{"gemini-4-carbon-high", "Gemini 4 Carbon (High)"},
		{"gemini-4-hydrogen-high", "Gemini 4 Hydrogen (High)"},
		{"gemini-4-hydrogen-medium", "Gemini 4 Hydrogen (Medium)"},
		{"gemini-4-hydrogen-low", "Gemini 4 Hydrogen (Low)"},
		{"gemini-pro-orchestrator", "Orchestrator (Carbon)"},
		{"gemini-pro-orchestrator-neon", "Orchestrator (Neon)"},
		{"claude-opus-5-5-medium", "Claude Opus 5.5 (Medium)"},
		{"claude-sonnet-5-5-medium", "Claude Sonnet 5.5 (Medium)"},
	}
	out := make([]pluginapi.ModelInfo, 0, len(specs))
	for _, s := range specs {
		out = append(out, pluginapi.ModelInfo{
			ID:                  modelPrefix + s.id,
			Object:              "model",
			Type:                providerName,
			DisplayName:         s.name,
			Name:                s.id,
			ContextLength:       1048576,
			MaxCompletionTokens: 65536,
		})
	}
	out = append(out, aliasModelInfos()...)
	// Bare compatibility names: put agy in the candidate pool for names that
	// also exist on other upstreams (higher-priority upstreams are tried first;
	// agy serves as failover). IDs are bare (no agy/ prefix) on purpose.
	for id, target := range builtinLegacyModels {
		out = append(out, pluginapi.ModelInfo{
			ID:                  id,
			Object:              "model",
			Type:                providerName,
			DisplayName:         id + " (agy → " + target + ")",
			Name:                id,
			ContextLength:       1048576,
			MaxCompletionTokens: 65536,
		})
	}
	return out
}

// -----------------------------------------------------------------------------
// Model routing: "agy/<account>:<agy-model>" or "agy/<agy-model>"
// -----------------------------------------------------------------------------

func geminiDir(account string) string {
	if account == "" || account == defaultAccount {
		return "" // agy default (~/.gemini)
	}
	// Same layout as agy-multi.sh: $AGY_HOME/<account>/.gemini
	home := os.Getenv("AGY_HOME")
	if home == "" {
		home = os.Getenv("HOME") + "/.agy"
	}
	return home + "/" + account + "/.gemini"
}

// -----------------------------------------------------------------------------
// Executor
// -----------------------------------------------------------------------------

func handleExecute(raw []byte) ([]byte, error) {
	var req pluginapi.ExecutorRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	account, agyModel := resolveModel(strings.TrimPrefix(strings.TrimSpace(req.Model), modelPrefix))
	if !accountEnabled(account) {
		return nil, fmt.Errorf("account %q is disabled in agy-acp", account)
	}
	conv, err := parseOpenAIChat(req.OriginalRequest, req.Payload)
	if err != nil {
		return nil, fmt.Errorf("parse request: %w", err)
	}
	text, err := runACPOnce(account, agyModel, conv)
	if err != nil {
		recordResult(account, false, err.Error())
		return nil, err
	}
	recordResult(account, true, "")
	body := buildCompletionJSON(agyModel, text)
	return okEnvelope(pluginapi.ExecutorResponse{Payload: body})
}

func handleExecuteStream(raw []byte) ([]byte, error) {
	var req pluginapi.ExecutorRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	account, agyModel := resolveModel(strings.TrimPrefix(strings.TrimSpace(req.Model), modelPrefix))
	if !accountEnabled(account) {
		return nil, fmt.Errorf("account %q is disabled in agy-acp", account)
	}
	conv, err := parseOpenAIChat(req.OriginalRequest, req.Payload)
	if err != nil {
		return nil, fmt.Errorf("parse request: %w", err)
	}

	// The ACP turn runs synchronously inside runACPOnce; we buffer the chunks
	// it produces and return them in order. The host iterates Chunks after this
	// method returns, so buffering (not async emit) keeps ordering exact and
	// avoids depending on host.stream.emit availability.
	chunks, err := runACPStream(account, agyModel, conv)
	if err != nil {
		recordResult(account, false, err.Error())
		return nil, err
	}
	recordResult(account, true, "")
	return okEnvelope(streamResponse{
		Headers: http.Header{"Content-Type": []string{"text/event-stream"}},
		Chunks:  chunks,
	})
}

type streamResponse struct {
	Headers http.Header                     `json:"headers,omitempty"`
	Chunks  []pluginapi.ExecutorStreamChunk `json:"chunks,omitempty"`
}

// -----------------------------------------------------------------------------
// OpenAI chat parsing -> ACP prompt
// -----------------------------------------------------------------------------

type chatMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

type chatRequest struct {
	Model    string        `json:"model"`
	Messages []chatMessage `json:"messages"`
}

// conversation is the flattened request we hand to agy: the client's system
// prompt (to append) plus one prompt string carrying the user/assistant turns.
type conversation struct {
	System string
	Prompt string
}

func parseOpenAIChat(original, payload []byte) (*conversation, error) {
	src := original
	if len(src) == 0 {
		src = payload
	}
	var req chatRequest
	if err := json.Unmarshal(src, &req); err != nil {
		return nil, err
	}
	var sys []string
	var turns []string
	for _, m := range req.Messages {
		text := contentToString(m.Content)
		switch m.Role {
		case "system", "developer":
			if text != "" {
				sys = append(sys, text)
			}
		case "user":
			turns = append(turns, "USER:\n"+text)
		case "assistant":
			turns = append(turns, "ASSISTANT:\n"+text)
		case "tool":
			turns = append(turns, "TOOL RESULT:\n"+text)
		default:
			if text != "" {
				turns = append(turns, m.Role+":\n"+text)
			}
		}
	}
	return &conversation{
		System: strings.Join(sys, "\n\n"),
		Prompt: strings.Join(turns, "\n\n"),
	}, nil
}

func contentToString(c any) string {
	switch v := c.(type) {
	case string:
		return v
	case []any:
		var b strings.Builder
		for _, part := range v {
			if m, ok := part.(map[string]any); ok {
				if t, ok := m["text"].(string); ok {
					b.WriteString(t)
				}
			}
		}
		return b.String()
	case nil:
		return ""
	default:
		raw, _ := json.Marshal(v)
		return string(raw)
	}
}

// buildCompletionJSON wraps a plain text answer in an OpenAI chat.completion.
func buildCompletionJSON(model, text string) []byte {
	resp := map[string]any{
		"object": "chat.completion",
		"model":  model,
		"choices": []map[string]any{{
			"index":         0,
			"message":       map[string]any{"role": "assistant", "content": text},
			"finish_reason": "stop",
		}},
	}
	b, _ := json.Marshal(resp)
	return b
}

// -----------------------------------------------------------------------------
// ACP client
// -----------------------------------------------------------------------------

// acpProc is a minimal ACP (JSON-RPC over stdio) client around `agy acp`.
type acpProc struct {
	cmd    *acpCmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	lines  *bufio.Reader
	nextID int64
	mu     sync.Mutex
}

func (p *acpProc) call(method string, params any) (json.RawMessage, error) {
	p.mu.Lock()
	id := p.nextID
	p.nextID++
	p.mu.Unlock()

	msg := map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}
	b, _ := json.Marshal(msg)
	if _, err := p.stdin.Write(append(b, '\n')); err != nil {
		return nil, err
	}
	// Read until we see the response with our id; forward notifications.
	for {
		line, err := p.lines.ReadBytes('\n')
		if err != nil {
			return nil, err
		}
		line = trimSpace(line)
		if len(line) == 0 {
			continue
		}
		var env struct {
			ID     *int64          `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(line, &env); err != nil {
			continue
		}
		if env.ID == nil || *env.ID != id {
			continue // notification or unrelated
		}
		if env.Error != nil {
			return nil, fmt.Errorf("acp %s: %s (code %d)", method, env.Error.Message, env.Error.Code)
		}
		return env.Result, nil
	}
}

func (p *acpProc) close() {
	if p.stdin != nil {
		_ = p.stdin.Close()
	}
	if p.cmd != nil {
		p.cmd.kill()
	}
}

func trimSpace(b []byte) []byte {
	start := 0
	for start < len(b) && (b[start] == ' ' || b[start] == '\t' || b[start] == '\r' || b[start] == '\n') {
		start++
	}
	end := len(b)
	for end > start && (b[end-1] == '\r' || b[end-1] == '\n' || b[end-1] == ' ') {
		end--
	}
	return b[start:end]
}

// -----------------------------------------------------------------------------
// One ACP turn: initialize -> session/new -> session/prompt
// -----------------------------------------------------------------------------

type acpTurnResult struct {
	text     string
	chunks   []pluginapi.ExecutorStreamChunk
	streamed bool
}

// runACPOnce performs one stateless turn and returns the full text.
func runACPOnce(account, agyModel string, conv *conversation) (string, error) {
	res, err := runTurn(account, agyModel, conv, false)
	if err != nil {
		return "", err
	}
	return res.text, nil
}

// runACPStream performs one turn and returns OpenAI-style SSE chunks.
func runACPStream(account, agyModel string, conv *conversation) ([]pluginapi.ExecutorStreamChunk, error) {
	res, err := runTurn(account, agyModel, conv, true)
	if err != nil {
		return nil, err
	}
	return res.chunks, nil
}

func runTurn(account, agyModel string, conv *conversation, stream bool) (*acpTurnResult, error) {
	p, err := startACP(account)
	if err != nil {
		return nil, err
	}
	defer p.close()

	if _, err := p.call("initialize", map[string]any{
		"protocolVersion":    1,
		"clientCapabilities": map[string]any{},
	}); err != nil {
		return nil, fmt.Errorf("initialize: %w", err)
	}

	newParams := map[string]any{
		"cwd":        "/tmp",
		"mcpServers": []any{},
	}
	if conv.System != "" {
		newParams["_meta"] = map[string]any{"acp_system_prompt": conv.System}
	}
	rawNew, err := p.call("session/new", newParams)
	if err != nil {
		return nil, fmt.Errorf("session/new: %w", err)
	}
	var sess struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(rawNew, &sess); err != nil || sess.SessionID == "" {
		return nil, fmt.Errorf("session/new: missing sessionId")
	}

	if agyModel != "" {
		_, _ = p.call("session/set_model", map[string]any{
			"sessionId": sess.SessionID,
			"modelId":   agyModel,
		})
	}

	// session/prompt streams notifications until the response arrives; we need
	// a reader that surfaces notifications while waiting for the result.
	text, err := p.prompt(sess.SessionID, conv.Prompt)
	if err != nil {
		return nil, fmt.Errorf("session/prompt: %w", err)
	}

	res := &acpTurnResult{text: text}
	if stream {
		// Chunks carry bare OpenAI JSON payloads; the host applies SSE framing
		// ("data: ...\n\n") and emits the terminal [DONE] itself.
		res.chunks = []pluginapi.ExecutorStreamChunk{
			{Payload: streamChunkJSON(agyModel, text, false)},
			{Payload: streamChunkJSON(agyModel, "", true)},
		}
	}
	return res, nil
}

// prompt sends session/prompt and accumulates agent_message_chunk text until
// the matching response (stopReason) is read.
func (p *acpProc) prompt(sessionID, text string) (string, error) {
	p.mu.Lock()
	id := p.nextID
	p.nextID++
	p.mu.Unlock()

	msg := map[string]any{
		"jsonrpc": "2.0", "id": id, "method": "session/prompt",
		"params": map[string]any{
			"sessionId": sessionID,
			"prompt":    []any{map[string]any{"type": "text", "text": text}},
		},
	}
	b, _ := json.Marshal(msg)
	if _, err := p.stdin.Write(append(b, '\n')); err != nil {
		return "", err
	}
	var sb strings.Builder
	for {
		line, err := p.lines.ReadBytes('\n')
		if err != nil {
			return sb.String(), err
		}
		line = trimSpace(line)
		if len(line) == 0 {
			continue
		}
		var env struct {
			ID     *int64 `json:"id"`
			Method string `json:"method"`
			Params struct {
				Update struct {
					SessionUpdate string `json:"sessionUpdate"`
					Content       struct {
						Type string `json:"type"`
						Text string `json:"text"`
					} `json:"content"`
				} `json:"update"`
			} `json:"params"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(line, &env); err != nil {
			continue
		}
		if env.ID != nil && *env.ID == id {
			if env.Error != nil {
				return sb.String(), fmt.Errorf("%s", env.Error.Message)
			}
			return sb.String(), nil
		}
		if env.Method == "session/update" && env.Params.Update.SessionUpdate == "agent_message_chunk" {
			if env.Params.Update.Content.Type == "text" {
				sb.WriteString(env.Params.Update.Content.Text)
			}
		}
	}
}

// streamChunkJSON encodes one OpenAI stream chunk as a bare JSON payload. The
// host owns SSE framing, so no "data: " prefix or trailing blank line here.
func streamChunkJSON(model, delta string, final bool) []byte {
	chunk := map[string]any{
		"object": "chat.completion.chunk",
		"model":  model,
		"choices": []map[string]any{{
			"index": 0,
			"delta": map[string]any{"content": delta},
		}},
	}
	if final {
		chunk["choices"] = []map[string]any{{
			"index":         0,
			"delta":         map[string]any{},
			"finish_reason": "stop",
		}}
	}
	b, _ := json.Marshal(chunk)
	return b
}

// hostLog emits a diagnostic log line through the host (best-effort).
func hostLog(level, msg string) {
	body, _ := json.Marshal(map[string]any{"level": level, "message": msg})
	_, _ = hostCall(pluginabi.MethodHostLog, body)
}
