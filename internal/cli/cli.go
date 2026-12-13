// Package cli is the phonon command line.
package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"phonon/internal/daemon"
	"phonon/internal/embed"
	"phonon/internal/mcp"
	"phonon/internal/query"
)

var spawnPrefetch = embed.SpawnPrefetch

// modelPinned reports whether the artifact table has URL and SHA-256 pins.
var modelPinned = embed.Pinned

var prefetchArtifacts = embed.Artifacts

// openSetupTTY is the model prompt. Production opens /dev/tty so `curl | bash` still asks.
var openSetupTTY = func() (io.ReadWriteCloser, error) {
	return os.OpenFile("/dev/tty", os.O_RDWR, 0)
}

// Run executes one invocation. args does not include the program name.
func Run(args []string, stdout io.Writer) int {
	if len(args) == 0 {
		return runStatus(nil, stdout, true)
	}
	switch args[0] {
	case "--help", "-h", "help":
		fmt.Fprint(stdout, helpText)
		return 0
	case "daemon":
		return runDaemon(args[1:], stdout)
	case "find":
		return runFind(args[1:], stdout)
	case "search":
		return runSearch(args[1:], stdout)
	case "define":
		return runDefine(args[1:], stdout)
	case "callers":
		return runCallers(args[1:], stdout)
	case "map":
		return runMap(args[1:], stdout)
	case "pack":
		return runPack(args[1:], stdout)
	case "tokens":
		return runTokens(args[1:], stdout)
	case "status":
		return runStatus(args[1:], stdout, false)
	case "setup":
		return runSetup(args[1:], stdout)
	case "prefetch":
		return runPrefetch(args[1:], stdout)
	case "mcp":
		return runMCP(args[1:], stdout)
	default:
		if strings.HasPrefix(args[0], "-") {
			return runStatus(args, stdout, true)
		}
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "unknown_command", Message: "unknown command"}}))
		return 2
	}
}

func runMCP(args []string, stdout io.Writer) int {
	args = reorderFlags(args, "root")
	if code := rejectUnknown(args, stdout, "root", "help", "h"); code != 0 {
		return code
	}
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	rootFlag := fs.String("root", "", "worktree root")
	help := fs.Bool("help", false, "show flags")
	if err := fs.Parse(args); err != nil {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "unknown_flag", Message: err.Error()}}))
		return 2
	}
	if *help {
		fmt.Fprint(stdout, mcpHelp)
		return 0
	}
	root, err := resolveRoot(*rootFlag)
	if err != nil {
		return rootMissing(stdout)
	}
	if err := mcp.Serve(context.Background(), root, os.Stdin, stdout); err != nil {
		return 1
	}
	return 0
}

func runSetup(args []string, stdout io.Writer) int {
	args = reorderFlags(args, "model")
	if code := rejectUnknown(args, stdout, "model", "yes", "help", "h"); code != 0 {
		return code
	}
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	model := fs.String("model", "", "gemma2, qwen3, or none")
	yes := fs.Bool("yes", false, "skip the prompt")
	help := fs.Bool("help", false, "show help")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			fmt.Fprint(stdout, setupHelp)
			return 0
		}
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "unknown_flag", Message: err.Error()}}))
		return 2
	}
	if *help {
		fmt.Fprint(stdout, setupHelp)
		return 0
	}
	if len(fs.Args()) > 0 {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "unknown_flag", Message: "unexpected argument"}}))
		return 2
	}
	id, err := selectModel(*model, *yes)
	if err != nil {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "invalid_query", Message: err.Error()}}))
		return 2
	}
	spec, err := embed.Lookup(id)
	if err != nil {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "invalid_query", Message: err.Error()}}))
		return 2
	}
	dims := spec.DefaultDims
	if dims == 0 {
		dims = 256
	}
	if err := embed.SaveConfig(embed.Config{Model: id, Dims: dims, Accelerator: "auto"}); err != nil {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "io_error", Message: err.Error()}}))
		return 1
	}
	if id == "none" {
		return 0
	}
	if !modelPinned(id) {
		fmt.Fprint(stdout, "prefetch skipped: artifact digests are not pinned\n")
		return 0
	}
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "io_error", Message: err.Error()}}))
		return 1
	}
	if err := spawnPrefetch(exe, id); err != nil {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "io_error", Message: err.Error()}}))
		return 1
	}
	return 0
}

func selectModel(flagModel string, yes bool) (string, error) {
	h := embed.Probe()
	if flagModel != "" {
		return embed.Choose(h, flagModel, nil)
	}
	if !yes {
		if tty, err := openSetupTTY(); err == nil {
			defer tty.Close()
			fmt.Fprint(tty, embed.OfferText(h))
			fmt.Fprint(tty, "Select model [1]: ")
			return embed.Choose(h, "", tty)
		}
	}
	m := os.Getenv("PHONON_MODEL")
	if m == "" {
		m = "gemma2"
	}
	return embed.Choose(h, m, nil)
}

func runPrefetch(args []string, stdout io.Writer) int {
	args = reorderFlags(args, "model")
	if code := rejectUnknown(args, stdout, "model", "help", "h"); code != 0 {
		return code
	}
	fs := flag.NewFlagSet("prefetch", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	model := fs.String("model", "", "gemma2 or qwen3")
	help := fs.Bool("help", false, "show help")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			fmt.Fprint(stdout, prefetchHelp)
			return 0
		}
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "unknown_flag", Message: err.Error()}}))
		return 2
	}
	if *help {
		fmt.Fprint(stdout, prefetchHelp)
		return 0
	}
	if len(fs.Args()) > 0 {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "unknown_flag", Message: "unexpected argument"}}))
		return 2
	}
	id := *model
	if id == "" {
		if cfg, err := embed.LoadConfig(); err == nil {
			id = cfg.Model
		}
	}
	if id == "" {
		id = os.Getenv("PHONON_MODEL")
	}
	if id == "" || id == "none" {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "invalid_query", Message: "no model to prefetch"}}))
		return 2
	}
	if _, err := embed.Lookup(id); err != nil {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "invalid_query", Message: err.Error()}}))
		return 2
	}
	cache, err := embed.CacheDir()
	if err != nil {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "io_error", Message: err.Error()}}))
		return 1
	}
	if err := embed.Prefetch(context.Background(), id, cache, prefetchArtifacts(id), nil); err != nil {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "io_error", Message: err.Error()}}))
		return 1
	}
	return 0
}

func runDaemon(args []string, stdout io.Writer) int {
	root, _, code := parseRoot(args, stdout)
	if code != 0 {
		return code
	}
	if root == "" {
		return rootMissing(stdout)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := daemon.Serve(ctx, root); err != nil {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "root_missing", Message: err.Error()}}))
		return 1
	}
	return 0
}

func runStatus(args []string, stdout io.Writer, withIntro bool) int {
	args = reorderFlags(args, "root")
	if code := rejectUnknown(args, stdout, "root", "json", "help", "h"); code != 0 {
		return code
	}
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	rootFlag := fs.String("root", "", "worktree root")
	asJSON := fs.Bool("json", false, "print the socket object")
	help := fs.Bool("help", false, "show help")
	if err := fs.Parse(args); err != nil {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "unknown_flag", Message: err.Error()}}))
		return 2
	}
	if *help {
		fmt.Fprint(stdout, helpText)
		return 0
	}
	if len(fs.Args()) > 0 {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "unknown_flag", Message: "unexpected argument"}}))
		return 2
	}
	root, err := resolveRoot(*rootFlag)
	if err != nil {
		return rootMissing(stdout)
	}
	resp, err := query.Call(root, query.Request{Op: "status"})
	if err != nil {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "not_ready", Message: err.Error()}}))
		return 1
	}
	if *asJSON {
		json.NewEncoder(stdout).Encode(resp)
		if !resp.OK {
			return 1
		}
		return 0
	}
	if !resp.OK {
		fmt.Fprint(stdout, query.FormatError(resp))
		return 1
	}
	bin := ""
	if withIntro {
		bin = os.Args[0]
	}
	fmt.Fprint(stdout, query.FormatStatus(bin, resp))
	return 0
}

func runFind(args []string, stdout io.Writer) int {
	args = reorderFlags(args, "root", "scope", "limit", "fields")
	if code := rejectUnknown(args, stdout, "root", "scope", "limit", "fields", "json", "help", "h"); code != 0 {
		return code
	}
	fs := flag.NewFlagSet("find", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	rootFlag := fs.String("root", "", "worktree root")
	scope := fs.String("scope", "path", "path, symbol, or both")
	limit := fs.Int("limit", 50, "maximum hits")
	fields := fs.String("fields", "", "extra columns")
	asJSON := fs.Bool("json", false, "print the socket object")
	help := fs.Bool("help", false, "show flags")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			fmt.Fprint(stdout, findHelp)
			return 0
		}
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "unknown_flag", Message: err.Error()}}))
		return 2
	}
	if *help {
		fmt.Fprint(stdout, findHelp)
		return 0
	}
	root, err := resolveRoot(*rootFlag)
	if err != nil {
		return rootMissing(stdout)
	}
	if *limit < 1 {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "invalid_query", Message: "limit must be at least 1"}}))
		return 1
	}
	req := query.Request{Op: "find", Query: strings.Join(fs.Args(), " "), Scope: *scope, Limit: *limit}
	resp, err := query.Call(root, req)
	if err != nil {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "not_ready", Message: err.Error()}}))
		return 1
	}
	return writeResp(stdout, resp, *asJSON, query.FormatFind(resp, splitFields(*fields)))
}

func runSearch(args []string, stdout io.Writer) int {
	args = reorderFlags(args, "root", "glob", "fields")
	if code := rejectUnknown(args, stdout, "root", "regex", "case", "word", "glob", "partial", "full", "semantic", "fields", "json", "help", "h"); code != 0 {
		return code
	}
	fs := flag.NewFlagSet("search", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	rootFlag := fs.String("root", "", "worktree root")
	regex := fs.Bool("regex", false, "treat the query as a regexp")
	caseSensitive := fs.Bool("case", false, "match case")
	word := fs.Bool("word", false, "match a whole word")
	glob := fs.String("glob", "", "path pattern")
	partial := fs.Bool("partial", false, "search before trigrams finish")
	full := fs.Bool("full", false, "include pre, post, and symbol")
	semantic := fs.Bool("semantic", false, "rank symbols with vectors and PageRank")
	fields := fs.String("fields", "", "extra columns")
	asJSON := fs.Bool("json", false, "print the socket object")
	help := fs.Bool("help", false, "show flags")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			fmt.Fprint(stdout, searchHelp)
			return 0
		}
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "unknown_flag", Message: err.Error()}}))
		return 2
	}
	if *help {
		fmt.Fprint(stdout, searchHelp)
		return 0
	}
	root, err := resolveRoot(*rootFlag)
	if err != nil {
		return rootMissing(stdout)
	}
	req := query.Request{
		Op: "search", Query: strings.Join(fs.Args(), " "), Regex: *regex, Case: *caseSensitive,
		Word: *word, Glob: *glob, Partial: *partial, Semantic: *semantic,
	}
	resp, err := query.Call(root, req)
	if err != nil {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "not_ready", Message: err.Error()}}))
		return 1
	}
	return writeResp(stdout, resp, *asJSON, query.FormatSearch(resp, *full, splitFields(*fields)))
}

func runDefine(args []string, stdout io.Writer) int {
	args = reorderFlags(args, "root", "fields")
	if code := rejectUnknown(args, stdout, "root", "partial", "fields", "json", "help", "h"); code != 0 {
		return code
	}
	fs := flag.NewFlagSet("define", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	rootFlag := fs.String("root", "", "worktree root")
	partial := fs.Bool("partial", false, "return before the symbol pass starts")
	fields := fs.String("fields", "", "extra columns")
	asJSON := fs.Bool("json", false, "print the socket object")
	help := fs.Bool("help", false, "show flags")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			fmt.Fprint(stdout, defineHelp)
			return 0
		}
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "unknown_flag", Message: err.Error()}}))
		return 2
	}
	if *help {
		fmt.Fprint(stdout, defineHelp)
		return 0
	}
	root, err := resolveRoot(*rootFlag)
	if err != nil {
		return rootMissing(stdout)
	}
	name := strings.Join(fs.Args(), " ")
	resp, err := query.Call(root, query.Request{Op: "define", Query: name, Partial: *partial})
	if err != nil {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "not_ready", Message: err.Error()}}))
		return 1
	}
	return writeResp(stdout, resp, *asJSON, query.FormatDefine(resp, name, splitFields(*fields)))
}

func runCallers(args []string, stdout io.Writer) int {
	args = reorderFlags(args, "root", "depth", "path", "line", "fields")
	if code := rejectUnknown(args, stdout, "root", "out", "depth", "path", "line", "fields", "json", "help", "h"); code != 0 {
		return code
	}
	fs := flag.NewFlagSet("callers", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	rootFlag := fs.String("root", "", "worktree root")
	out := fs.Bool("out", false, "walk callees")
	depth := fs.Int("depth", 0, "edge depth")
	path := fs.String("path", "", "relative path")
	line := fs.Int("line", 0, "line")
	fields := fs.String("fields", "", "extra columns")
	asJSON := fs.Bool("json", false, "print the socket object")
	help := fs.Bool("help", false, "show flags")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			fmt.Fprint(stdout, callersHelp)
			return 0
		}
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "unknown_flag", Message: err.Error()}}))
		return 2
	}
	if *help {
		fmt.Fprint(stdout, callersHelp)
		return 0
	}
	root, err := resolveRoot(*rootFlag)
	if err != nil {
		return rootMissing(stdout)
	}
	name := strings.Join(fs.Args(), " ")
	direction := "in"
	if *out {
		direction = "out"
	}
	resp, err := query.Call(root, query.Request{
		Op: "callers", Query: name, Direction: direction, Depth: *depth, Path: *path, Line: *line,
	})
	if err != nil {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "not_ready", Message: err.Error()}}))
		return 1
	}
	return writeResp(stdout, resp, *asJSON, query.FormatCallers(resp, name, splitFields(*fields)))
}

func runMap(args []string, stdout io.Writer) int {
	args = reorderFlags(args, "root", "tokens", "tokenizer", "fields")
	if code := rejectUnknown(args, stdout, "root", "tokens", "tokenizer", "fields", "json", "help", "h"); code != 0 {
		return code
	}
	fs := flag.NewFlagSet("map", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	rootFlag := fs.String("root", "", "worktree root")
	tokens := fs.Int("tokens", 0, "token budget")
	tokenizer := fs.String("tokenizer", "", "tokenizer name or path")
	fields := fs.String("fields", "", "extra columns")
	asJSON := fs.Bool("json", false, "print the socket object")
	help := fs.Bool("help", false, "show flags")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			fmt.Fprint(stdout, mapHelp)
			return 0
		}
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "unknown_flag", Message: err.Error()}}))
		return 2
	}
	if *help {
		fmt.Fprint(stdout, mapHelp)
		return 0
	}
	root, err := resolveRoot(*rootFlag)
	if err != nil {
		return rootMissing(stdout)
	}
	tokSpec, err := resolveTokenizerSpec(*tokenizer)
	if err != nil {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "invalid_query", Message: err.Error()}}))
		return 1
	}
	resp, err := query.Call(root, query.Request{Op: "map", Query: strings.Join(fs.Args(), " "), Budget: *tokens, Tokenizer: tokSpec})
	if err != nil {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "not_ready", Message: err.Error()}}))
		return 1
	}
	return writeResp(stdout, resp, *asJSON, query.FormatMap(resp, splitFields(*fields)...))
}

func runPack(args []string, stdout io.Writer) int {
	args = reorderFlags(args, "root", "tokens", "tokenizer", "focal", "fields")
	if code := rejectUnknown(args, stdout, "root", "tokens", "tokenizer", "prune", "focal", "partial", "fields", "json", "help", "h"); code != 0 {
		return code
	}
	fs := flag.NewFlagSet("pack", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	rootFlag := fs.String("root", "", "worktree root")
	tokens := fs.Int("tokens", 0, "token budget")
	tokenizer := fs.String("tokenizer", "", "tokenizer name or path")
	prune := fs.Bool("prune", false, "strip comment lines and extra blank lines")
	focal := fs.Int("focal", 0, "tier 1 budget percentage")
	partial := fs.Bool("partial", false, "pack before symbols finish")
	fields := fs.String("fields", "", "focal columns")
	asJSON := fs.Bool("json", false, "print the socket object")
	help := fs.Bool("help", false, "show flags")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			fmt.Fprint(stdout, packHelp)
			return 0
		}
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "unknown_flag", Message: err.Error()}}))
		return 2
	}
	if *help {
		fmt.Fprint(stdout, packHelp)
		return 0
	}
	root, err := resolveRoot(*rootFlag)
	if err != nil {
		return rootMissing(stdout)
	}
	if *tokens < 0 {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "invalid_query", Message: "tokens must be non-negative"}}))
		return 1
	}
	if *focal < 0 || *focal > 100 {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "invalid_query", Message: "focal must be between 0 and 100"}}))
		return 1
	}
	tokSpec, err := resolveTokenizerSpec(*tokenizer)
	if err != nil {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "invalid_query", Message: err.Error()}}))
		return 1
	}
	resp, err := query.Call(root, query.Request{
		Op:        "pack",
		Query:     strings.Join(fs.Args(), " "),
		Budget:    *tokens,
		Tokenizer: tokSpec,
		Prune:     *prune,
		Focal:     *focal,
		Partial:   *partial,
	})
	if err != nil {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "not_ready", Message: err.Error()}}))
		return 1
	}
	return writeResp(stdout, resp, *asJSON, query.FormatPack(resp, splitFields(*fields)))
}

func runTokens(args []string, stdout io.Writer) int {
	args = reorderFlags(args, "root", "format", "dtype", "tokens", "tokenizer")
	if code := rejectUnknown(args, stdout, "root", "format", "dtype", "tokens", "tokenizer", "prune", "partial", "json", "help", "h"); code != 0 {
		return code
	}
	fs := flag.NewFlagSet("tokens", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	rootFlag := fs.String("root", "", "worktree root")
	format := fs.String("format", "ids", "export format (ids or vec)")
	dtype := fs.String("dtype", "fp16", "vector dtype (fp16 or int8)")
	tokens := fs.Int("tokens", 0, "token budget")
	tokenizer := fs.String("tokenizer", "", "tokenizer name or path")
	prune := fs.Bool("prune", false, "strip comment lines and extra blank lines")
	partial := fs.Bool("partial", false, "export before symbols finish")
	asJSON := fs.Bool("json", false, "print the socket object")
	help := fs.Bool("help", false, "show flags")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			fmt.Fprint(stdout, tokensHelp)
			return 0
		}
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "unknown_flag", Message: err.Error()}}))
		return 2
	}
	if *help {
		fmt.Fprint(stdout, tokensHelp)
		return 0
	}
	root, err := resolveRoot(*rootFlag)
	if err != nil {
		return rootMissing(stdout)
	}
	if *tokens < 0 {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "invalid_query", Message: "tokens must be non-negative"}}))
		return 1
	}
	tokSpec, err := resolveTokenizerSpec(*tokenizer)
	if err != nil {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "invalid_query", Message: err.Error()}}))
		return 1
	}
	resp, err := query.Call(root, query.Request{
		Op:        "tokens",
		Query:     strings.Join(fs.Args(), " "),
		Format:    *format,
		DType:     *dtype,
		Budget:    *tokens,
		Tokenizer: tokSpec,
		Prune:     *prune,
		Partial:   *partial,
	})
	if err != nil {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "not_ready", Message: err.Error()}}))
		return 1
	}
	return writeResp(stdout, resp, *asJSON, query.FormatTokens(resp))
}

func writeResp(stdout io.Writer, resp query.Response, asJSON bool, text string) int {
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.Encode(resp)
		if !resp.OK {
			return exitCode(resp)
		}
		return 0
	}
	if !resp.OK {
		fmt.Fprint(stdout, query.FormatError(resp))
		return exitCode(resp)
	}
	fmt.Fprint(stdout, text)
	return 0
}

func exitCode(resp query.Response) int {
	if resp.Error != nil && (resp.Error.Code == "unknown_flag" || resp.Error.Code == "unknown_command") {
		return 2
	}
	return 1
}

func parseRoot(args []string, stdout io.Writer) (string, []string, int) {
	fs := flag.NewFlagSet("phonon", flag.ContinueOnError)
	var discard bytes.Buffer
	fs.SetOutput(&discard)
	rootFlag := fs.String("root", "", "worktree root")
	help := fs.Bool("help", false, "show help")
	if err := fs.Parse(args); err != nil {
		fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "unknown_flag", Message: err.Error()}}))
		return "", nil, 2
	}
	if *help {
		fmt.Fprint(stdout, helpText)
		return "", nil, 0
	}
	root, err := resolveRoot(*rootFlag)
	if err != nil {
		return "", nil, rootMissing(stdout)
	}
	return root, fs.Args(), 0
}

func resolveRoot(flagRoot string) (string, error) {
	root := flagRoot
	if root == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		root = wd
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("root is not a directory")
	}
	return root, nil
}

func rootMissing(stdout io.Writer) int {
	fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "root_missing", Message: "root is not a directory"}}))
	return 1
}

func resolveTokenizerSpec(spec string) (string, error) {
	switch spec {
	case "", "o200k_base", "cl100k_base":
		return spec, nil
	default:
		return filepath.Abs(spec)
	}
}

func reorderFlags(args []string, valued ...string) []string {
	takesValue := map[string]bool{}
	for _, name := range valued {
		takesValue[name] = true
	}
	var flags, positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			positional = append(positional, arg)
			continue
		}
		flags = append(flags, arg)
		name := strings.TrimLeft(arg, "-")
		name, _, hasEq := strings.Cut(name, "=")
		if !hasEq && takesValue[name] && i+1 < len(args) {
			i++
			flags = append(flags, args[i])
		}
	}
	return append(flags, positional...)
}

func rejectUnknown(args []string, stdout io.Writer, known ...string) int {
	ok := map[string]bool{}
	for _, name := range known {
		ok[name] = true
	}
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if !strings.HasPrefix(arg, "-") {
			continue
		}
		name := strings.TrimLeft(arg, "-")
		name, _, _ = strings.Cut(name, "=")
		if !ok[name] {
			fmt.Fprint(stdout, query.FormatError(query.Response{Error: &query.Error{Code: "unknown_flag", Message: "unknown flag: " + arg}}))
			return 2
		}
	}
	return 0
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

const helpText = `phonon [--root PATH]
phonon find QUERY [--root PATH] [--scope path|symbol|both] [--limit N] [--fields LIST] [--json]
phonon search QUERY [--root PATH] [--regex] [--case] [--word] [--glob PATTERN] [--partial] [--full] [--fields LIST] [--json]
phonon define NAME [--root PATH] [--fields LIST] [--json]
phonon callers NAME [--root PATH] [--out] [--depth N] [--path REL] [--line N] [--fields LIST] [--json]
phonon map [QUERY] [--root PATH] [--tokens N] [--tokenizer NAME|PATH] [--fields LIST] [--json]
phonon pack QUERY [--root PATH] [--tokens N] [--tokenizer NAME|PATH] [--prune] [--focal N] [--partial] [--fields LIST] [--json]
phonon tokens QUERY [--root PATH] [--format ids|vec] [--dtype fp16|int8] [--tokens N] [--tokenizer NAME|PATH] [--prune] [--partial] [--json]
phonon status [--root PATH] [--json]
phonon setup [--model gemma2|qwen3|none] [--yes]
phonon prefetch [--model gemma2|qwen3]
phonon mcp --root PATH
phonon daemon --root PATH
`

const setupHelp = `phonon setup [--model gemma2|qwen3|none] [--yes]
`

const prefetchHelp = `phonon prefetch [--model gemma2|qwen3]
`

const defineHelp = `phonon define NAME [--root PATH] [--partial] [--fields LIST] [--json]
`

const callersHelp = `phonon callers NAME [--root PATH] [--out] [--depth N] [--path REL] [--line N] [--fields LIST] [--json]
`

const mapHelp = `phonon map [QUERY] [--root PATH] [--tokens N] [--tokenizer NAME|PATH] [--fields LIST] [--json]
`

const packHelp = `phonon pack QUERY [--root PATH] [--tokens N] [--tokenizer NAME|PATH] [--prune] [--focal N] [--partial] [--fields LIST] [--json]
`

const tokensHelp = `phonon tokens QUERY [--root PATH] [--format ids|vec] [--dtype fp16|int8] [--tokens N] [--tokenizer NAME|PATH] [--prune] [--partial] [--json]
`

const findHelp = `phonon find QUERY [--root PATH] [--scope path|symbol|both] [--limit N] [--fields LIST] [--json]
`

const searchHelp = `phonon search QUERY [--root PATH] [--regex] [--case] [--word] [--glob PATTERN] [--partial] [--full] [--semantic] [--fields LIST] [--json]
`

const mcpHelp = `phonon mcp --root PATH
`
