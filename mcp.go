package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"
)

// version is set by the release build (-ldflags "-X main.version=1.0.0").
var version = "dev"

var protocolVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

type Server struct {
	cfg      *ConfigStore
	run      Runner
	root     string // prefix for /proc and /sys reads (tests)
	statfs   func(path string) (total, free uint64, err error)
	approver func(ctx context.Context, title, text string) (bool, error)
	log      *slog.Logger
	timers   *timerManager
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type tool struct {
	Name        string         `json:"name"`
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations,omitempty"`

	group   string // specs, live, network, apps, control:<name>, always
	handler func(ctx context.Context, args map[string]any) (any, error)
}

func (s *Server) authorized(r *http.Request) bool {
	token := s.cfg.Get().Token
	h := r.Header.Get("Authorization")
	got, ok := strings.CutPrefix(h, "Bearer ")
	if !ok || token == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(strings.TrimSpace(got)), []byte(token)) == 1
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/mcp" && r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if !s.authorized(r) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="phone-mcp"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	switch r.Method {
	case http.MethodPost:
	case http.MethodDelete:
		w.WriteHeader(http.StatusOK)
		return
	default:
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil || req.JSONRPC != "2.0" || req.Method == "" {
		writeJSON(w, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{-32700, "parse error"}})
		return
	}
	if len(req.ID) == 0 || string(req.ID) == "null" {
		w.WriteHeader(http.StatusAccepted) // notification
		return
	}

	res, rerr := s.dispatch(r.Context(), req)
	resp := rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: res, Error: rerr}
	writeJSON(w, resp)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) dispatch(ctx context.Context, req rpcRequest) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		pv := protocolVersions[0]
		if slices.Contains(protocolVersions, p.ProtocolVersion) {
			pv = p.ProtocolVersion
		}
		return map[string]any{
			"protocolVersion": pv,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "phone-mcp", "title": "Phone", "version": version},
			"instructions": "The user's Android phone (through Termux). Use phone_overview first for questions like " +
				"'what can my phone handle' or 'can my phone run X'. Controls may need the user's approval on the phone; " +
				"wait for the result. Hidden fields (IP/MAC, carrier, IDs) are hidden on purpose — don't ask for them.",
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		list := []tool{}
		for _, t := range s.visibleTools() {
			list = append(list, t)
		}
		return map[string]any{"tools": list}, nil
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, &rpcError{-32602, "invalid params"}
		}
		return s.callTool(ctx, p.Name, p.Arguments), nil
	}
	return nil, &rpcError{-32601, "method not found: " + req.Method}
}

func (s *Server) visibleTools() []tool {
	cfg := s.cfg.Get()
	var out []tool
	for _, t := range s.tools() {
		if s.groupEnabled(cfg, t.group) {
			out = append(out, t)
		}
	}
	return out
}

func (s *Server) groupEnabled(cfg *Config, group string) bool {
	switch group {
	case "specs":
		return cfg.ShowSpecs
	case "live":
		return cfg.ShowLive
	case "network":
		return cfg.ShowNetwork
	case "apps":
		return cfg.ShowApps
	case "always":
		return true
	}
	if name, ok := strings.CutPrefix(group, "control:"); ok {
		return cfg.Controls[name] != ModeOff
	}
	if group == "settings" {
		return len(enabledSettings(cfg)) > 0
	}
	return false
}

func (s *Server) callTool(ctx context.Context, name string, args map[string]any) map[string]any {
	if args == nil {
		args = map[string]any{}
	}
	var found *tool
	for _, t := range s.visibleTools() {
		if t.Name == name {
			found = &t
			break
		}
	}
	if found == nil {
		return toolError("unknown or turned-off tool: " + name)
	}
	start := time.Now()
	res, err := found.handler(ctx, args)
	s.log.Info("tool call", "tool", name, "ok", err == nil, "ms", time.Since(start).Milliseconds())
	if err != nil {
		return toolError(err.Error())
	}
	b, _ := json.MarshalIndent(res, "", " ")
	return map[string]any{"content": []map[string]any{{"type": "text", "text": string(b)}}}
}

func toolError(msg string) map[string]any {
	return map[string]any{"isError": true, "content": []map[string]any{{"type": "text", "text": msg}}}
}

var errOff = errors.New("this control is turned off in the settings app")

// args helpers

func argInt(args map[string]any, key string, def, min, max int) (int, error) {
	v, ok := args[key]
	if !ok || v == nil {
		return def, nil
	}
	f, ok := v.(float64)
	if !ok || f != float64(int(f)) {
		return 0, errors.New(key + " must be a whole number")
	}
	n := int(f)
	if n < min || n > max {
		return 0, errors.New(key + " is out of range")
	}
	return n, nil
}

func argBool(args map[string]any, key string) (bool, error) {
	v, ok := args[key].(bool)
	if !ok {
		return false, errors.New(key + " must be true or false")
	}
	return v, nil
}

func argEnum(args map[string]any, key string, def string, allowed []string) (string, error) {
	v, ok := args[key]
	if !ok || v == nil {
		if def != "" {
			return def, nil
		}
		return "", errors.New(key + " is required")
	}
	str, ok := v.(string)
	if !ok || !slices.Contains(allowed, str) {
		return "", errors.New(key + " must be one of " + strings.Join(allowed, ", "))
	}
	return str, nil
}
