package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.mau.fi/whatsmeow/types"
)

func TestWebRouting(t *testing.T) {
	ctx := context.Background()
	api := &fakeApp{t: t}
	j := job{account: types.NewJID("111", types.DefaultUserServer), to: types.NewJID("222", types.GroupServer)}
	s := sessions{api: api, recipient: j, current: thread{ID: "selected"}, watching: "active"}
	for _, msg := range []string{"/search sports", "/SEARCH\nnew findings", "/browse https://example.com/ What is this?", "/browse", "/search"} {
		j.prompt = msg
		if _, ok := s.handle(ctx, j, nil); ok || s.current.ID != "selected" || s.watching != "active" || len(api.calls) != 0 {
			t.Fatal("changed session for", msg)
		}
	}
	if parseWeb("/searchlight").mode != "" {
		t.Fatal("prefix match")
	}
	if parseWeb("/search   ").hint == "" {
		t.Fatal("empty search")
	}
	if q := parseWeb("/browse example.com/test?q=1\nRead this"); q.prompt != "https://example.com/test?q=1\nRead this" {
		t.Fatal(q)
	}
	for _, raw := range []string{"", "http://localhost", "http://127.0.0.1:81/", "http://printer.local", "https://[::1]/", "https://[::ffff:10.0.0.1]/", "http://169.254.169.254/", "http://192.168.1.2", "file:///private/tmp", "ftp://example.com", "https://user:password@example.com"} {
		if parseWeb("/browse "+raw).hint == "" {
			t.Errorf("allowed %q", raw)
		}
	}
}

// Exercise the production CLI invocation with a local stand-in. It has no
// network access, account requirements, or dependency on live search results.
func TestOfflineWebCLI(t *testing.T) {
	dir := t.TempDir()
	fake := `#!/bin/sh
printf '%s\n' "$@" > "$HOME/flags"
/bin/cat > "$HOME/request"
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","phase":"final_answer","text":"A source citeturn1search0[Example](https://example.com/test)"}}' '{"type":"turn.completed"}'
`
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(fake), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	t.Setenv("CRAB_CODEX", filepath.Join(dir, "codex"))
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for _, tc := range []struct{ prompt, mode, rule, body string }{
		{"/search lighthouses", "live", "Search the live public web now", "lighthouses"},
		{"/browse example.com", "live", "open the exact URL", "https://example.com"},
		{"What happened today?", "live", "built-in live web search", "What happened today?"},
		{"/image a blue kite", "disabled", "image generation tool", "a blue kite"},
	} {
		r, err := respond(context.Background(), nil, tc.prompt, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		flags := read("flags")
		for _, part := range []string{"--sandbox\nread-only", "--disable\nshell_tool", "--disable\nbrowser_use", "--web-search\n" + tc.mode, tc.rule} {
			if !strings.Contains(flags, part) {
				t.Fatalf("%s missing %s", tc.prompt, part)
			}
		}
		if !strings.Contains(read("request"), tc.body) {
			t.Error("missing query")
		}
		if tc.mode == "live" && r.text != "A source Example (https://example.com/test)" {
			t.Errorf("bad formatting %q", r.text)
		}
	}
}

func TestHandoffOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "handoff")
	id := "11111111-1111-1111-1111-111111111111"
	j := localChat()
	j.generation = 2
	s := sessions{reviewPath: path}
	s.selectThread(thread{ID: id}, j, false)
	if takeHandoff(path) != (handoff{id, j.account, j.to, j.generation}) || takeHandoff(path).id != "" {
		t.Fatal("handoff must be single use and scoped to the original chat")
	}
	if err := os.WriteFile(path, []byte(id+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if takeHandoff(path).id != "" {
		t.Fatal("missing destination")
	}
	if err := os.WriteFile(path, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if takeHandoff(path).id != "" {
		t.Fatal("invalid session")
	}
}
