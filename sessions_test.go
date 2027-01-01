package main

import (
	"context"
	"encoding/json"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeApp struct {
	t                            *testing.T
	thread                       thread
	turns                        []sessionTurn
	calls                        []string
	wantReviewer, activeReviewer string
	rejectAuto                   bool
}

func (f *fakeApp) call(_ context.Context, method string, p params, out any) error {
	f.calls = append(f.calls, method)
	var r any
	switch method {
	case "thread/list":
		if p["currentAccountOnly"] != true {
			f.t.Fatal("missing account restriction")
		}
		r = params{"data": []thread{f.thread}}
	case "thread/read":
		if p["threadId"] != f.thread.ID {
			f.t.Fatal("wrong thread")
		}
		r = params{"thread": f.thread}
	case "thread/turns/list":
		r = params{"data": f.turns}
	case "thread/unsubscribe":
		if len(p) != 1 || p["threadId"] == "" {
			f.t.Fatal("missing thread ID")
		}
		return nil
	case "thread/resume":
		if p["approvalsReviewer"] != nil || p["approvalPolicy"] != nil {
			f.t.Fatal("changed review on resume")
		}
		reviewer := f.activeReviewer
		if reviewer == "" {
			reviewer = "user"
		}
		r = params{"thread": f.thread, "approvalPolicy": "on-request", "approvalsReviewer": reviewer, "sandbox": params{"type": "workspaceWrite"}}
	case "turn/start":
		want := f.wantReviewer
		if want == "" {
			want = "user"
		}
		if p["approvalsReviewer"] != want || p["approvalPolicy"] != "on-request" || p["sandboxPolicy"] != nil || p["permissions"] != nil {
			f.t.Fatal("wrong approval policy")
		}
		if f.rejectAuto && want == "auto_review" {
			return rpcError(-32602)
		}
		r = params{"turn": sessionTurn{ID: "run", Status: "inProgress"}}
	default:
		f.t.Fatalf("unexpected method %s", method)
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}
func TestSessionControls(t *testing.T) {
	ctx := context.Background()
	f := &fakeApp{t: t, thread: thread{ID: "11111111-1111-1111-1111-111111111111", Name: "Example", Cwd: "/project", Status: sessionStatus{Type: "idle"}}}
	s := sessions{api: f, reviewPath: filepath.Join(t.TempDir(), "review")}
	j := job{account: types.NewJID("111", types.DefaultUserServer), to: types.NewJID("222", types.GroupServer)}
	run := func(prompt, contains string, handled bool) {
		t.Helper()
		j.prompt = prompt
		answer, ok := s.handle(ctx, j, nil)
		if ok != handled || !strings.Contains(answer, contains) {
			t.Fatalf("unexpected %q for %s", answer, prompt)
		}
	}
	j.to = types.NewJID("222", types.DefaultUserServer)
	run("/sessions", "", false)
	j.to = types.NewJID("222", types.GroupServer)
	j.voice = &waE2E.AudioMessage{}
	run("/sessions", "", false)
	j.voice = nil
	run("hello", "", false)
	run("/use 1", "/sessions", true)
	if len(f.calls) != 0 {
		t.Fatal("session access before selection")
	}
	run("/sessions", "1. project", true)
	original := j.to
	j.to = j.account
	run("/use 1", "/sessions", true)
	run("/sessions", "1. project", true)
	j.to = original
	run("/use 1", "/sessions", true)
	run("/sessions", "1. project", true)
	j.to = types.NewJID("333", types.GroupServer)
	run("/use 1", "/sessions", true)
	j.to = original
	run("/use 1", "Connected", true)
	run("What is 21 + 21?", "Working", true)
	f.thread.Status = sessionStatus{Type: "active", ActiveFlags: []string{"waitingOnApproval"}}
	f.turns = []sessionTurn{{ID: "run", Status: "inProgress"}}
	notice, err := s.poll(ctx)
	if err != nil || !strings.Contains(notice, "Review.command") {
		t.Fatal("no local approval alert")
	}
	if notice, _ = s.poll(ctx); notice != "" {
		t.Fatal("duplicate alert")
	}
	run("yes", "Review.command", true)
	run("/approve", "/help", true)
	f.thread.Status = sessionStatus{Type: "idle"}
	f.turns = []sessionTurn{{ID: "run", Status: "completed", Items: []sessionItem{{Type: "reasoning", Text: "private"}, {Type: "commandExecution", Text: "private"}, {Type: "agentMessage", Phase: "commentary", Text: "private"}, {Type: "agentMessage", Phase: "final_answer", Text: "42"}}}}
	if notice, _ = s.poll(ctx); notice != "42" {
		t.Fatal("wrong notification", notice)
	}
	if notice, _ = s.poll(ctx); notice != "" {
		t.Fatal("duplicate result")
	}
	run("/history", "Codex · 42", true)
	if strings.Contains(historyText(f.turns), "private") {
		t.Fatal("internal item in history")
	}
	run("/stop", "No active", true)
	run("/chat", "ordinary chat", true)
	run("hello", "", false)
	if body, err := os.ReadFile(s.reviewPath); err != nil || len(body) != 0 {
		t.Fatal("review target not cleared")
	}
}
func TestProjectScope(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, "Projects")
	if err := os.MkdirAll(filepath.Join(root, "fm1"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(home, filepath.Join(root, "linked")); err != nil {
		t.Fatal(err)
	}
	if p, err := projectDir(root, "fm1"); err != nil || p != filepath.Join(root, "fm1") {
		t.Fatal("local project")
	}
	for _, name := range []string{"", "/", "..", "../etc", "fm1/..", "linked", ".hidden", "unknown"} {
		if _, err := projectDir(root, name); err == nil {
			t.Fatalf("accepted %q", name)
		}
	}
}

func TestReviewPreference(t *testing.T) {
	f := &fakeApp{t: t, thread: thread{ID: "11111111-1111-1111-1111-111111111111", Name: "Tests", Cwd: "/project", Status: sessionStatus{Type: "idle"}}}
	s := sessions{api: f}
	j := localChat()
	run := func(msg, want string) {
		t.Helper()
		j.prompt = msg
		answer, ok := s.handle(t.Context(), j, nil)
		if !ok || !strings.Contains(answer, want) {
			t.Fatalf("got %q for %q", answer, msg)
		}
	}
	run(autoReviewText, "Select a coding session")
	if s.autoReview || automaticRequest(j, false) {
		t.Fatal("unselected session")
	}
	s.selectThread(f.thread, j, false)
	j.quote = "earlier"
	run(autoReviewText, "separate text")
	j.quote = ""
	j.voice = &waE2E.AudioMessage{}
	run(autoReviewText, "separate text")
	j.voice = nil
	j.photo = &waE2E.ImageMessage{}
	run(autoReviewText, "separate text")
	j.photo = nil
	if s.autoReview || len(f.calls) != 0 {
		t.Fatal("unexpected reviewer or RPC")
	}
	run("Use Codex auto-review", "pending approvals are unchanged")
	if !s.autoReview || len(f.calls) != 0 {
		t.Fatal("preference sent RPC")
	}
	f.wantReviewer = "auto_review"
	run("review the changes", "Working")
	run("/status", "Next task · Codex Auto-review")
	f.thread.Status = sessionStatus{Type: "active", ActiveFlags: []string{"waitingOnApproval"}}
	run(manualReviewText, "manual review")
	run("yes", "Review.command")
	if f.calls[len(f.calls)-1] != "thread/resume" {
		t.Fatal("unexpected response to pending approval")
	}
	f.thread.Status = sessionStatus{Type: "idle"}
	f.activeReviewer = "auto_review"
	f.wantReviewer = "user"
	run("check results", "Working")
	run(autoReviewText, "Auto-review")
	s.selectThread(f.thread, j, false)
	if s.autoReview {
		t.Fatal("preference leaked across selections")
	}
	run(autoReviewText, "Auto-review")
	run("/chat", "ordinary chat")
	if s.autoReview {
		t.Fatal("preference leaked after detach")
	}
}

func TestReviewNoFallback(t *testing.T) {
	f := &fakeApp{t: t, wantReviewer: "auto_review", rejectAuto: true, thread: thread{ID: "11111111-1111-1111-1111-111111111111", Cwd: "/project", Status: sessionStatus{Type: "idle"}}}
	s := sessions{api: f}
	j := localChat()
	s.selectThread(f.thread, j, true)
	s.fresh = &selectedThread{Thread: f.thread, ApprovalPolicy: "on-request", ApprovalsReviewer: "user"}
	s.fresh.Sandbox.Type = "workspaceWrite"
	j.prompt = autoReviewText
	s.chooseReview(j)
	j.prompt = "check files"
	msg, err := s.submit(t.Context(), j, nil)
	if err != nil || !strings.Contains(msg, "rejected") || len(f.calls) != 1 || f.calls[0] != "turn/start" || s.watching != "" {
		t.Fatal(msg, err, f.calls)
	}
	s.fresh.Sandbox.Type = "dangerFullAccess"
	if msg, _ := s.submit(t.Context(), j, nil); !strings.Contains(msg, "No prompt") || len(f.calls) != 1 {
		t.Fatal("unsafe sandbox accepted")
	}
	s.fresh.Sandbox.Type = "workspaceWrite"
	s.fresh.ApprovalPolicy = "never"
	if msg, _ := s.submit(t.Context(), j, nil); !strings.Contains(msg, "No prompt") || len(f.calls) != 1 {
		t.Fatal("unsafe policy accepted")
	}
}

func TestExpiredReviewPreference(t *testing.T) {
	m := testMail(t, t.TempDir())
	j := localChat()
	j.id = "expired-review"
	text := autoReviewText
	if err := m.push(j, &waE2E.Message{Conversation: &text}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.db.Exec("UPDATE inbox SET ts=1"); err != nil {
		t.Fatal(err)
	}
	if _, status, err := m.next(j); err != nil || status != "expired" {
		t.Fatal(status, err)
	}
}
