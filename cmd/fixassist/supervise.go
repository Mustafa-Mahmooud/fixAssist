package main

// The supervisor agent (docs/autonomous-autofix-fdr.md). For a "supervise"
// task the daemon runs Claude Code as the agent that decides: it looks at
// the app's issues through Fix Assistant's supervisor tools and starts
// fixes, defers issues or asks the founder. The tools enforce the limits;
// this file makes sure the supervisor can do nothing else:
//
//   - it runs in an empty temporary directory, not the repository: it has
//     no reason to read code (the fixer does that), and anything it read
//     could leave the computer in a tool argument;
//   - --strict-mcp-config loads only Fix Assistant's supervisor endpoint,
//     none of the founder's own MCP servers;
//   - every built-in tool that reads, writes, runs or fetches is denied, and
//     dontAsk refuses anything not allowed instead of prompting;
//   - the session key works only for this session's supervisor tools, and
//     its file is deleted when the session ends.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	supervisorTimeout  = 10 * time.Minute
	supervisorMaxTurns = "40"
	// mcpServerName is how Claude Code names the tools: mcp__fixassist__start_fix.
	mcpServerName = "fixassist"
)

// supervisorDenied are the built-in tools the supervisor never gets.
var supervisorDenied = []string{"Bash", "Edit", "Write", "MultiEdit", "NotebookEdit", "Read", "Glob", "Grep", "LS", "WebFetch", "WebSearch", "Task"}

// supervisorArgs is the supervisor's command line; mcpFile holds its one
// MCP server.
func supervisorArgs(mcpFile string) []string {
	return []string{"-p", "--output-format", "json",
		"--strict-mcp-config", "--mcp-config", mcpFile,
		"--permission-mode", "dontAsk",
		"--allowedTools", "mcp__" + mcpServerName,
		"--disallowedTools", strings.Join(supervisorDenied, ","),
		"--max-turns", supervisorMaxTurns}
}

// writeMCPConfig writes the supervisor's MCP configuration into dir,
// readable by the founder only.
func writeMCPConfig(dir, server, key string) (string, error) {
	cfg := map[string]any{"mcpServers": map[string]any{
		mcpServerName: map[string]any{
			"type":    "http",
			"url":     strings.TrimRight(server, "/") + "/agent/v1/supervisor/mcp",
			"headers": map[string]string{"Authorization": "Bearer " + key},
		},
	}}
	b, err := json.Marshal(cfg)
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "mcp.json")
	return path, os.WriteFile(path, b, 0o600)
}

// supervise runs one supervisor session and reports how it ended.
func (w *worker) supervise(ctx context.Context, t *Task) {
	w.logf("agent session %d: looking after the app's issues", t.SessionID)
	outcome := w.supervisor(ctx, t)
	w.logf("agent session %d: %s", t.SessionID, outcome)
	endCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := w.c.endSession(endCtx, t.SessionID, outcome); err != nil {
		w.logf("agent session %d: couldn't report its end: %v", t.SessionID, err)
	}
}

// supervisor runs Claude Code as the supervisor and returns its summary,
// or why it stopped.
func (w *worker) supervisor(ctx context.Context, t *Task) string {
	if t.SessionKey == "" || t.Prompt == "" {
		return "The task had no session key or prompt."
	}
	dir, err := os.MkdirTemp("", "fixassist-agent-")
	if err != nil {
		return fmt.Sprintf("Couldn't make a working directory: %v", err)
	}
	defer os.RemoveAll(dir)
	mcpFile, err := writeMCPConfig(dir, w.p.Server, t.SessionKey)
	if err != nil {
		return fmt.Sprintf("Couldn't write the agent's configuration: %v", err)
	}
	// The session's own directory holds only the config: the agent works in
	// a subdirectory with nothing in it.
	work := filepath.Join(dir, "work")
	if err := os.Mkdir(work, 0o700); err != nil {
		return fmt.Sprintf("Couldn't make a working directory: %v", err)
	}
	ctx, cancel := context.WithTimeout(ctx, supervisorTimeout)
	defer cancel()
	out, err := run(ctx, work, strings.NewReader(t.Prompt), "claude", supervisorArgs(mcpFile)...)
	if ctx.Err() == context.DeadlineExceeded {
		return fmt.Sprintf("The agent didn't finish within %s.", supervisorTimeout)
	}
	if lim, ok := usageLimit(out, time.Now()); ok {
		return "Claude Code usage limit: " + lim.Error()
	}
	if err != nil {
		if msg := agentError(out); msg != "" {
			return "The agent stopped: " + msg
		}
		return fmt.Sprintf("Claude Code: %v", err)
	}
	return supervisorSummary(out)
}

// supervisorSummary is the SUMMARY line of `claude -p --output-format json`,
// or the end of its answer.
func supervisorSummary(out []byte) string {
	var r struct {
		Result  string `json:"result"`
		IsError bool   `json:"is_error"`
		Subtype string `json:"subtype"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(out))), &r); err != nil {
		return fmt.Sprintf("Couldn't read the agent's answer: %v", err)
	}
	if r.IsError {
		return fmt.Sprintf("The agent stopped (%s): %s", r.Subtype, clip(strings.TrimSpace(r.Result), 500))
	}
	ls := lines(r.Result)
	for i := len(ls) - 1; i >= 0; i-- {
		if s, ok := strings.CutPrefix(strings.Trim(ls[i], " *`_"), "SUMMARY:"); ok {
			if s = strings.Trim(s, " *`_"); s != "" {
				return clip(s, 900)
			}
		}
	}
	return clip(strings.TrimSpace(r.Result), 900)
}
