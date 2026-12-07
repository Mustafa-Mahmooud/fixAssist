package main

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

// The supervisor reaches Fix Assistant's supervisor tools and nothing else:
// no other MCP server, no file, shell or web tool.
func TestSupervisorLockedDown(t *testing.T) {
	args := supervisorArgs("/tmp/x/mcp.json")
	flag := func(name string) string {
		i := slices.Index(args, name)
		if i < 0 || i+1 >= len(args) {
			t.Fatalf("missing %s in %v", name, args)
		}
		return args[i+1]
	}
	if !slices.Contains(args, "--strict-mcp-config") {
		t.Error("other MCP servers would load")
	}
	if flag("--mcp-config") != "/tmp/x/mcp.json" || flag("--permission-mode") != "dontAsk" || flag("--max-turns") == "" {
		t.Errorf("args = %v", args)
	}
	if allowed := flag("--allowedTools"); allowed != "mcp__fixassist" {
		t.Errorf("allowed tools = %q", allowed)
	}
	denied := strings.Split(flag("--disallowedTools"), ",")
	for _, tool := range []string{"Bash", "Read", "Edit", "Write", "Glob", "Grep", "WebFetch", "WebSearch", "Task"} {
		if !slices.Contains(denied, tool) {
			t.Errorf("%s isn't denied: %v", tool, denied)
		}
	}

	dir := t.TempDir()
	path, err := writeMCPConfig(dir, "https://fix.example.com/", "fs_key")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		MCPServers map[string]struct {
			Type    string            `json:"type"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	s, ok := cfg.MCPServers["fixassist"]
	if len(cfg.MCPServers) != 1 || !ok || s.Type != "http" || s.URL != "https://fix.example.com/agent/v1/supervisor/mcp" || s.Headers["Authorization"] != "Bearer fs_key" {
		t.Errorf("config = %s", b)
	}
}

func TestSupervisorSummary(t *testing.T) {
	for _, c := range []struct{ out, want string }{
		{`{"result":"Looked at 3 issues.\nSUMMARY: Sent a fixer for the checkout error.","is_error":false}`, "Sent a fixer for the checkout error."},
		{`{"result":"Nothing needed doing.","is_error":false}`, "Nothing needed doing."},
		{`{"result":"too many turns","is_error":true,"subtype":"error_max_turns"}`, "The agent stopped (error_max_turns): too many turns"},
	} {
		if got := supervisorSummary([]byte(c.out)); got != c.want {
			t.Errorf("summary(%s) = %q, want %q", c.out, got, c.want)
		}
	}
}
