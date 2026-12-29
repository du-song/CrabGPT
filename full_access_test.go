package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

type permissionsApp struct {
	*fakeApp
	full   bool
	starts []string
}

func (a *permissionsApp) call(ctx context.Context, method string, p params, out any) error {
	switch method {
	case "thread/start":
		if p["sandbox"] != "workspace-write" || p["approvalPolicy"] != "on-request" || p["approvalsReviewer"] != "auto_review" || p["cwd"] != a.thread.Cwd {
			a.t.Fatal("new session policy", p)
		}
		r := out.(*selectedThread)
		r.Thread = a.thread
		r.Sandbox.Type = "workspaceWrite"
		r.ApprovalPolicy = "on-request"
		r.ApprovalsReviewer = "auto_review"
		return nil
	case "thread/resume":
		if len(p) != 2 || p["threadId"] != a.thread.ID || p["excludeTurns"] != true {
			a.t.Fatal("unexpected thread override", p)
		}
		if a.full {
			r := out.(*selectedThread)
			r.Thread = a.thread
			r.Sandbox.Type = "dangerFullAccess"
			r.ApprovalPolicy = "never"
			r.ApprovalsReviewer = "user"
			return nil
		}
	case "turn/start":
		if a.full {
			if len(p) != 2 || p["threadId"] != a.thread.ID {
				a.t.Fatal("unexpected turn override", p)
			}
			input := p["input"].([]params)
			if len(input) != 1 || input[0]["type"] != "text" {
				a.t.Fatal(input)
			}
			a.starts = append(a.starts, input[0]["text"].(string))
			out.(*struct{ Turn sessionTurn }).Turn.ID = "run-full"
			return nil
		}
	}
	return a.fakeApp.call(ctx, method, p, out)
}

func permissionsFixture(t *testing.T) (*permissionsApp, *sessions, job) {
	t.Helper()
	th := thread{ID: "11111111-1111-1111-1111-111111111111", Cwd: "/project", Status: sessionStatus{Type: "idle"}}
	a := &permissionsApp{fakeApp: &fakeApp{t: t, thread: th}, full: true}
	j := localChat()
	s := &sessions{api: a}
	s.selectThread(th, j, false)
	return a, s, j
}

func TestNewSessionDefaultAuto(t *testing.T) {
	a, s, j := permissionsFixture(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CRAB_PROJECTS_DIR", "")
	a.thread.Cwd = filepath.Join(home, "Projects", "test")
	if err := os.MkdirAll(a.thread.Cwd, 0700); err != nil {
		t.Fatal(err)
	}
	a.full = false
	a.wantReviewer = "auto_review"
	j.prompt = "/new test"
	if got, ok := s.handle(t.Context(), j, nil); !ok || !strings.Contains(got, "Auto-review") || !s.autoReview {
		t.Fatal(got)
	}
	j.prompt = "run tests"
	if got, _ := s.handle(t.Context(), j, nil); !strings.Contains(got, "Working") {
		t.Fatal(got)
	}
	j.prompt = manualReviewText
	s.handle(t.Context(), j, nil)
	a.wantReviewer = "user"
	j.prompt = "check changes"
	if got, _ := s.handle(t.Context(), j, nil); !strings.Contains(got, "manual review") {
		t.Fatal(got)
	}
}

func TestFullAccessOnce(t *testing.T) {
	a, s, j := permissionsFixture(t)
	j.prompt = "some ordinary text"
	if got, _ := s.handle(t.Context(), j, nil); !strings.Contains(got, "No prompt") {
		t.Fatal(got)
	}
	j.prompt = "Allow everything for check a build in the background"
	if _, ok := (&mailbox{}).jobCommand(j, ""); ok || automaticRequest(j, false) {
		t.Fatal("not a local control")
	}
	got, _ := s.handle(t.Context(), j, nil)
	if s.full == nil || !strings.Contains(got, s.full.code) || len(a.starts) != 0 {
		t.Fatal(got)
	}
	j.prompt = fullConfirm + s.full.code
	if got, _ := s.handle(t.Context(), j, nil); !strings.Contains(got, "Working") || s.watching != "run-full" {
		t.Fatal(got)
	}
	s.handle(t.Context(), j, nil)
	if len(a.starts) != 1 || a.starts[0] != "check a build in the background" || s.full != nil {
		t.Fatal(a.starts)
	}
}

func TestFullAccessGuards(t *testing.T) {
	for _, scenario := range []string{"changed", "stale", "wrong", "quote", "voice", "busy", "session", "account", "group", "detached", "ordinary", "denied", "offline"} {
		t.Run(scenario, func(t *testing.T) {
			a, s, j := permissionsFixture(t)
			j.prompt = fullAsk + "check a build"
			if scenario == "denied" {
				a.full = false
			}
			if scenario == "offline" {
				a.thread.Status.Type = "notLoaded"
			}
			s.handle(t.Context(), j, nil)
			if scenario == "denied" || scenario == "offline" {
				if s.full != nil || len(a.starts) > 0 {
					t.Fatal("unexpected challenge")
				}
				return
			}
			if s.full == nil {
				t.Fatal("missing challenge")
			}
			j.prompt = fullConfirm + s.full.code
			switch scenario {
			case "changed":
				a.full = false
			case "stale":
				s.full.expires = time.Now().Add(-time.Second)
			case "wrong":
				j.prompt += "x"
			case "quote":
				j.quote = "msg"
			case "voice":
				j.voice = &waE2E.AudioMessage{}
			case "busy":
				a.thread.Status.Type = "active"
			case "session":
				s.selectThread(a.thread, j, false)
			case "account":
				j.account = types.NewJID("555", types.DefaultUserServer)
			case "group":
				j.to = types.NewJID("555", types.GroupServer)
			case "detached":
				s.detach()
			case "ordinary":
				req := j
				req.prompt = "/help"
				s.handle(t.Context(), req, nil)
			}
			s.handle(t.Context(), j, nil)
			if len(a.starts) != 0 || s.full != nil {
				t.Fatal("confirmation remained valid")
			}
		})
	}
}
