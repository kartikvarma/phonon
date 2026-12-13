// Package mcp speaks MCP on stdio and forwards tool calls to the daemon socket.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"time"

	"phonon/internal/query"
)

const instructions = "When message is not `Index ready.`, tell the user that sentence before using the hits."

// Server is one stdio session. A nil Status polls the daemon.
type Server struct {
	Root   string
	Poll   time.Duration
	Status func(context.Context) (query.Response, error)
	ready  bool
}

// Serve reads newline-delimited JSON-RPC until stdin closes. The daemon is left running.
func Serve(ctx context.Context, root string, in io.Reader, out io.Writer) error {
	return (&Server{Root: root}).Serve(ctx, in, out)
}

// Serve runs the session.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var mu sync.Mutex
	go s.watch(ctx, &mu, out)
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		s.handle(line, &mu, out)
	}
	return sc.Err()
}

func (s *Server) pollEvery() time.Duration {
	if s.Poll > 0 {
		return s.Poll
	}
	return 100 * time.Millisecond
}

func (s *Server) fetch(ctx context.Context) (query.Response, error) {
	if s.Status != nil {
		return s.Status(ctx)
	}
	return query.Call(s.Root, query.Request{Op: "status"})
}

func (s *Server) watch(ctx context.Context, mu *sync.Mutex, out io.Writer) {
	tick := time.NewTicker(s.pollEvery())
	defer tick.Stop()
	var prev string
	seen := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			resp, err := s.fetch(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				continue
			}
			msg := resp.Status.Message
			if !seen {
				seen = true
				prev = msg
				continue
			}
			if msg == prev {
				continue
			}
			prev = msg
			level := "info"
			if strings.Contains(msg, "grammar unavailable") {
				level = "warning"
			}
			writeMsg(mu, out, map[string]any{
				"jsonrpc": "2.0",
				"method":  "notifications/message",
				"params":  map[string]any{"level": level, "data": msg},
			})
		}
	}
}

type incoming struct {
	ID     *json.RawMessage `json:"id"`
	Method string           `json:"method"`
	Params json.RawMessage  `json:"params"`
}

func (s *Server) handle(line []byte, mu *sync.Mutex, out io.Writer) {
	var req incoming
	if json.Unmarshal(line, &req) != nil {
		writeMsg(mu, out, rpcError(nil, -32700, "parse error"))
		return
	}
	if req.ID == nil || string(*req.ID) == "null" {
		return
	}
	if !s.ready && req.Method != "initialize" {
		writeMsg(mu, out, rpcError(req.ID, -32600, "not initialized"))
		return
	}
	switch req.Method {
	case "initialize":
		s.ready = true
		writeMsg(mu, out, rpcResult(req.ID, initResult(req.Params)))
	case "tools/list":
		writeMsg(mu, out, rpcResult(req.ID, map[string]any{"tools": toolList()}))
	case "tools/call":
		result, code, msg := s.callTool(req.Params)
		if code != 0 {
			writeMsg(mu, out, rpcError(req.ID, code, msg))
			return
		}
		writeMsg(mu, out, rpcResult(req.ID, result))
	default:
		writeMsg(mu, out, rpcError(req.ID, -32601, "method not found"))
	}
}

func initResult(params json.RawMessage) map[string]any {
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(params, &p)
	ver := p.ProtocolVersion
	if ver == "" {
		ver = "2025-03-26"
	}
	return map[string]any{
		"protocolVersion": ver,
		"capabilities":    map[string]any{"logging": map[string]any{}},
		"serverInfo":      map[string]any{"name": "phonon", "version": "1"},
		"instructions":    instructions,
	}
}

func (s *Server) callTool(params json.RawMessage) (any, int, string) {
	var call struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if json.Unmarshal(params, &call) != nil || !known[call.Name] {
		return nil, -32602, "unknown tool"
	}
	var args toolArgs
	if len(bytes.TrimSpace(call.Arguments)) > 0 && string(call.Arguments) != "null" {
		if json.Unmarshal(call.Arguments, &args) != nil {
			return nil, -32602, "invalid arguments"
		}
	}
	op := call.Name
	if op == "search_text" {
		op = "search"
	}
	if op == "pack_context" {
		op = "pack"
	}
	resp, err := query.Call(s.Root, query.Request{
		Op: op, Query: args.Query, Scope: args.Scope, Limit: args.Limit, Path: args.Path,
		Regex: args.Regex, Case: args.Case, Word: args.Word, Glob: args.Glob, PerFile: args.PerFile,
		Partial: args.Partial, Line: args.Line, Depth: args.Depth, Budget: args.Budget, Direction: args.Direction,
		Tokenizer: args.Tokenizer, Prune: args.Prune, Focal: args.Focal, Semantic: args.Semantic,
	})
	if err != nil {
		return toolBody(query.FormatError(query.Response{Error: &query.Error{Code: "not_ready", Message: err.Error()}}), true), 0, ""
	}
	if !resp.OK {
		return toolBody(query.FormatError(resp), true), 0, ""
	}
	return toolBody(render(call.Name, resp, args), false), 0, ""
}

type toolArgs struct {
	Query     string          `json:"query"`
	Scope     string          `json:"scope"`
	Limit     int             `json:"limit"`
	Path      string          `json:"path"`
	Regex     bool            `json:"regex"`
	Case      bool            `json:"case"`
	Word      bool            `json:"word"`
	Glob      string          `json:"glob"`
	PerFile   int             `json:"per_file"`
	Partial   bool            `json:"partial"`
	Line      int             `json:"line"`
	Depth     int             `json:"depth"`
	Budget    int             `json:"budget"`
	Direction string          `json:"direction"`
	Full      bool            `json:"full"`
	Fields    json.RawMessage `json:"fields"`
	Tokenizer string          `json:"tokenizer"`
	Prune     bool            `json:"prune"`
	Focal     int             `json:"focal"`
	Semantic  bool            `json:"semantic"`
}

func render(name string, resp query.Response, args toolArgs) string {
	fields := fieldList(args.Fields)
	switch name {
	case "find":
		return query.FormatFind(resp, fields)
	case "search_text":
		return query.FormatSearch(resp, args.Full, fields)
	case "define":
		return query.FormatDefine(resp, args.Query, fields)
	case "callers":
		return query.FormatCallers(resp, args.Query, fields)
	case "map":
		return query.FormatMap(resp, fields...)
	case "pack_context":
		return query.FormatPack(resp, fields)
	default:
		return query.FormatStatus("", resp)
	}
}

func fieldList(raw json.RawMessage) []string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return splitFields(one)
	}
	var many []string
	if json.Unmarshal(raw, &many) == nil {
		return many
	}
	return nil
}

func splitFields(raw string) []string {
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func toolBody(text string, isError bool) map[string]any {
	return map[string]any{
		"content": []map[string]string{{"type": "text", "text": text}},
		"isError": isError,
	}
}

var known = map[string]bool{
	"find": true, "search_text": true, "define": true, "callers": true, "map": true, "status": true,
	"pack_context": true,
}

func toolList() []map[string]any {
	desc := map[string]string{
		"find":         "Rank file paths and symbol names.",
		"search_text":  "Search file contents.",
		"define":       "Show where a name is declared.",
		"callers":      "Show call edges for one symbol.",
		"map":          "Rank files for a query and list signatures.",
		"status":       "Show the index phase and message.",
		"pack_context": "Pack exact-budgeted source context for a query.",
	}
	order := []string{"find", "search_text", "define", "callers", "map", "status", "pack_context"}
	prop := func(kind string) map[string]string { return map[string]string{"type": kind} }
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query": prop("string"), "scope": prop("string"), "limit": prop("integer"),
			"path": prop("string"), "regex": prop("boolean"), "case": prop("boolean"),
			"word": prop("boolean"), "glob": prop("string"), "per_file": prop("integer"),
			"partial": prop("boolean"), "line": prop("integer"), "depth": prop("integer"),
			"budget": prop("integer"), "direction": prop("string"), "full": prop("boolean"),
			"fields": prop("string"), "tokenizer": prop("string"), "prune": prop("boolean"),
			"focal": prop("integer"), "semantic": prop("boolean"),
		},
	}
	out := make([]map[string]any, len(order))
	for i, name := range order {
		out[i] = map[string]any{"name": name, "description": desc[name], "inputSchema": schema}
	}
	return out
}

func rpcResult(id *json.RawMessage, result any) map[string]any {
	return map[string]any{"jsonrpc": "2.0", "id": rawID(id), "result": result}
}

func rpcError(id *json.RawMessage, code int, msg string) map[string]any {
	return map[string]any{
		"jsonrpc": "2.0",
		"id":      rawID(id),
		"error":   map[string]any{"code": code, "message": msg},
	}
}

func rawID(id *json.RawMessage) json.RawMessage {
	if id == nil {
		return json.RawMessage("null")
	}
	return *id
}

func writeMsg(mu *sync.Mutex, out io.Writer, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		return
	}
	mu.Lock()
	_, _ = out.Write(append(body, '\n'))
	mu.Unlock()
}
