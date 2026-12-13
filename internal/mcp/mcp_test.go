package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"phonon/internal/daemon"
	"phonon/internal/query"
)

func TestToolsListAndFindMatchTheCLI(t *testing.T) {
	root := shortRoot(t)
	if err := os.WriteFile(filepath.Join(root, "alpha.go"), []byte("package alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go daemon.Serve(ctx, root)
	waitSocket(t, root)
	deadline := time.Now().Add(2 * time.Second)
	var cli string
	for {
		resp, err := query.Call(root, query.Request{Op: "find", Query: "alpha", Scope: "path", Limit: 50})
		if err == nil && resp.OK && resp.Status.Message == "Index ready." {
			cli = query.FormatFind(resp, nil)
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("index %v %s", err, resp.Status.Message)
		}
		time.Sleep(20 * time.Millisecond)
	}

	session := startSession(t, ctx, root)
	init := session.call(1, "initialize", map[string]any{"protocolVersion": "2025-03-26"})
	result := object(t, init, "result")
	instr, _ := result["instructions"].(string)
	if !strings.Contains(instr, "Index ready.") {
		t.Fatalf("instructions %q", instr)
	}
	caps := object(t, result, "capabilities")
	if _, ok := caps["logging"]; !ok {
		t.Fatalf("capabilities %+v", caps)
	}

	listed := session.call(2, "tools/list", map[string]any{})
	var names []string
	for _, item := range listed["result"].(map[string]any)["tools"].([]any) {
		names = append(names, item.(map[string]any)["name"].(string))
	}
	if strings.Join(names, ",") != "find,search_text,define,callers,map,status,pack_context" {
		t.Fatalf("tools %v", names)
	}

	called := session.call(3, "tools/call", map[string]any{
		"name":      "find",
		"arguments": map[string]any{"query": "alpha", "scope": "path", "limit": 50},
	})
	text := toolText(t, called)
	if text != cli {
		t.Fatalf("mcp\n%s\ncli\n%s", text, cli)
	}
	if !strings.Contains(text, "hits[1]{path,kind,line}:") || !strings.Contains(text, "  alpha.go,path,0") {
		t.Fatalf("%s", text)
	}

	packResp, err := query.Call(root, query.Request{Op: "pack", Query: "alpha"})
	if err != nil || !packResp.OK {
		t.Fatalf("pack %v %+v", err, packResp.Error)
	}
	packed := session.call(4, "tools/call", map[string]any{
		"name":      "pack_context",
		"arguments": map[string]any{"query": "alpha"},
	})
	if text := toolText(t, packed); text != query.FormatPack(packResp, nil) {
		t.Fatalf("mcp\n%s\ncli\n%s", text, query.FormatPack(packResp, nil))
	}

	searched := session.call(5, "tools/call", map[string]any{
		"name":      "search_text",
		"arguments": map[string]any{"query": "package"},
	})
	if object(t, searched, "result")["isError"] == true || !strings.Contains(toolText(t, searched), "alpha.go") {
		t.Fatalf("%+v", searched)
	}

	semResp, err := query.Call(root, query.Request{Op: "search", Query: "missing", Semantic: true})
	if err != nil || !semResp.OK {
		t.Fatalf("semantic %v %+v", err, semResp.Error)
	}
	semCall := session.call(7, "tools/call", map[string]any{
		"name":      "search_text",
		"arguments": map[string]any{"query": "missing", "semantic": true},
	})
	semText := toolText(t, semCall)
	if semText != query.FormatSearch(semResp, false, nil) || !strings.Contains(semText, "--semantic") {
		t.Fatalf("mcp\n%s\ncli\n%s", semText, query.FormatSearch(semResp, false, nil))
	}

	missing := session.call(6, "resources/list", map[string]any{})
	errObj := object(t, missing, "error")
	if errObj["code"].(float64) != -32601 {
		t.Fatalf("%+v", errObj)
	}

	session.close()
	still, err := query.Call(root, query.Request{Op: "status"})
	if err != nil || !still.OK || still.Status.Phase != "ready" {
		t.Fatalf("daemon stopped: %v %+v", err, still.Status)
	}
}

func TestMapFieldsMatchesCLI(t *testing.T) {
	root := shortRoot(t)
	if err := os.WriteFile(filepath.Join(root, "alpha.go"), []byte("package alpha\nfunc Alpha() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go daemon.Serve(ctx, root)
	waitSocket(t, root)
	deadline := time.Now().Add(2 * time.Second)
	var cliDefault, cliFields string
	for {
		resp, err := query.Call(root, query.Request{Op: "map", Query: "Alpha"})
		if err == nil && resp.OK && resp.Status.Message == "Index ready." {
			cliDefault = query.FormatMap(resp)
			cliFields = query.FormatMap(resp, "path", "line")
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("index %v %s", err, resp.Status.Message)
		}
		time.Sleep(20 * time.Millisecond)
	}

	session := startSession(t, ctx, root)
	defer session.close()
	session.call(1, "initialize", map[string]any{"protocolVersion": "2025-03-26"})

	defCall := session.call(2, "tools/call", map[string]any{
		"name":      "map",
		"arguments": map[string]any{"query": "Alpha"},
	})
	if text := toolText(t, defCall); text != cliDefault || !strings.Contains(text, "lines[1]:\n  func Alpha() {}") {
		t.Fatalf("default map mismatch:\n%s", text)
	}

	fieldCall := session.call(3, "tools/call", map[string]any{
		"name":      "map",
		"arguments": map[string]any{"query": "Alpha", "fields": "path,line"},
	})
	if text := toolText(t, fieldCall); text != cliFields || !strings.Contains(text, "symbols[1]{path,line,sig}:\n  alpha.go,2,func Alpha() {}") {
		t.Fatalf("fields map mismatch:\n%s", text)
	}
}

func TestPhaseChangeNotifiesOnceAndGrammarWarns(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	next := make(chan query.Response)
	session := startServer(t, ctx, &Server{
		Poll: time.Millisecond,
		Status: func(ctx context.Context) (query.Response, error) {
			select {
			case <-ctx.Done():
				return query.Response{}, ctx.Err()
			case resp := <-next:
				return resp, nil
			}
		},
	})
	session.call(1, "initialize", map[string]any{"protocolVersion": "2025-03-26"})
	next <- statusResp("ready", "Index ready.")
	next <- statusResp("symbols", "Search ready. Symbols 0/1.")
	note := session.note()
	if note["method"] != "notifications/message" {
		t.Fatalf("%+v", note)
	}
	params := note["params"].(map[string]any)
	if params["level"] != "info" || params["data"] != "Search ready. Symbols 0/1." {
		t.Fatalf("%+v", params)
	}
	select {
	case extra := <-session.notes:
		t.Fatalf("extra notification %+v", extra)
	case <-time.After(30 * time.Millisecond):
	}
	next <- statusResp("ready", "Index ready. java grammar unavailable; names in that language use the line outline.")
	warn := session.note()
	if warn["params"].(map[string]any)["level"] != "warning" {
		t.Fatalf("%+v", warn)
	}
}

func TestSocketFailureIsToolError(t *testing.T) {
	root := shortRoot(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	session := startSession(t, ctx, root)
	session.call(1, "initialize", map[string]any{})
	called := session.call(2, "tools/call", map[string]any{
		"name":      "find",
		"arguments": map[string]any{"query": "alpha"},
	})
	result := object(t, called, "result")
	if result["isError"] != true {
		t.Fatalf("%+v", result)
	}
	text := toolText(t, called)
	if !strings.Contains(text, "ok: false") || !strings.Contains(text, "error: not_ready") {
		t.Fatalf("%s", text)
	}
}

func statusResp(phase, message string) query.Response {
	return query.Response{OK: true, Status: query.Status{Phase: phase, Message: message}}
}

type session struct {
	t     *testing.T
	in    io.WriteCloser
	resp  chan map[string]any
	notes chan map[string]any
}

func startSession(t *testing.T, ctx context.Context, root string) *session {
	t.Helper()
	return startServer(t, ctx, &Server{Root: root})
}

func startServer(t *testing.T, ctx context.Context, srv *Server) *session {
	t.Helper()
	serverIn, clientToServer := io.Pipe()
	clientFromServer, serverOut := io.Pipe()
	s := &session{
		t:     t,
		in:    clientToServer,
		resp:  make(chan map[string]any, 8),
		notes: make(chan map[string]any, 64),
	}
	go func() {
		sc := bufio.NewScanner(clientFromServer)
		for sc.Scan() {
			var msg map[string]any
			if json.Unmarshal(sc.Bytes(), &msg) != nil {
				continue
			}
			if _, ok := msg["id"]; ok {
				s.resp <- msg
			} else {
				s.notes <- msg
			}
		}
	}()
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ctx, serverIn, serverOut) }()
	t.Cleanup(func() {
		clientToServer.Close()
		select {
		case <-errc:
		case <-time.After(2 * time.Second):
			t.Fatal("mcp did not exit after stdio closed")
		}
	})
	return s
}

func (s *session) call(id int, method string, params any) map[string]any {
	s.t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		s.t.Fatal(err)
	}
	if _, err := s.in.Write(append(body, '\n')); err != nil {
		s.t.Fatal(err)
	}
	select {
	case msg := <-s.resp:
		return msg
	case <-time.After(2 * time.Second):
		s.t.Fatalf("timeout waiting for %s", method)
	}
	return nil
}

func (s *session) note() map[string]any {
	s.t.Helper()
	select {
	case msg := <-s.notes:
		return msg
	case <-time.After(2 * time.Second):
		s.t.Fatal("timeout waiting for notification")
	}
	return nil
}

func (s *session) close() {
	s.in.Close()
}

func object(t *testing.T, msg map[string]any, key string) map[string]any {
	t.Helper()
	got, ok := msg[key].(map[string]any)
	if !ok {
		t.Fatalf("missing %s in %+v", key, msg)
	}
	return got
}

func toolText(t *testing.T, msg map[string]any) string {
	t.Helper()
	result := object(t, msg, "result")
	content, ok := result["content"].([]any)
	if !ok || len(content) != 1 {
		t.Fatalf("content %+v", result["content"])
	}
	block := content[0].(map[string]any)
	if block["type"] != "text" {
		t.Fatalf("block %+v", block)
	}
	return block["text"].(string)
}

func shortRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ce")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func waitSocket(t *testing.T, root string) {
	t.Helper()
	sock := filepath.Join(root, ".phonon", "daemon.sock")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(sock); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("socket did not appear")
}
