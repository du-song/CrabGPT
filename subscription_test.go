package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

type subscriptionApp struct {
	*fakeApp
	unsubscribed []string
	fail, closed bool
}

func (a *subscriptionApp) close() { a.closed = true }
func (a *subscriptionApp) call(ctx context.Context, method string, p params, out any) error {
	if method == "thread/unsubscribe" {
		a.unsubscribed = append(a.unsubscribed, p["threadId"].(string))
		if a.fail {
			return errors.New("unsupported")
		}
	}
	return a.fakeApp.call(ctx, method, p, out)
}

func started(t *testing.T) (*subscriptionApp, *sessions, job) {
	t.Helper()
	a := &subscriptionApp{fakeApp: &fakeApp{t: t, thread: thread{ID: "11111111-1111-1111-1111-111111111111", Cwd: "/project", Status: sessionStatus{Type: "idle"}}}}
	s := &sessions{api: a}
	j := localChat()
	s.selectThread(a.thread, j, false)
	j.prompt = "test"
	if _, err := s.submit(t.Context(), j, nil); err != nil || !s.subscribed || s.watching != "run" {
		t.Fatal("start", err)
	}
	return a, s, j
}

func TestReleaseAfterDelivery(t *testing.T) {
	for _, status := range []string{"completed", "failed", "interrupted"} {
		t.Run(status, func(t *testing.T) {
			ctx := t.Context()
			a, s, j := started(t)
			id := s.current.ID
			a.thread.Status = sessionStatus{Type: "active", ActiveFlags: []string{"waitingOnApproval"}}
			a.turns = []sessionTurn{{ID: "run", Status: "inProgress"}}
			var replies []string
			enqueue := func(_ job, text string) bool {
				if len(a.unsubscribed) != 0 {
					t.Fatal("released before enqueue")
				}
				replies = append(replies, text)
				return true
			}
			s.notify(ctx, enqueue)
			if len(replies) != 1 || !strings.Contains(replies[0], "Review.command") || !s.subscribed {
				t.Fatal("lost approval")
			}
			a.thread.Status = sessionStatus{Type: "idle"}
			a.turns[0].Status = status
			s.notify(ctx, func(job, string) bool { return false })
			if !s.subscribed || s.watching != "run" || len(a.unsubscribed) != 0 {
				t.Fatal("lost result on enqueue failure")
			}
			s.notify(ctx, enqueue)
			if len(replies) != 2 || !slices.Equal(a.unsubscribed, []string{id}) || s.subscribed || s.watching != "" || s.current.ID != id {
				t.Fatal(replies, a.unsubscribed)
			}
			before := len(a.calls)
			a.thread.Status.Type = "active"
			a.turns = []sessionTurn{{ID: "desktop", Status: "inProgress"}}
			s.notify(ctx, enqueue)
			if len(a.calls) != before || s.watching != "" {
				t.Fatal("observed unrelated desktop turn")
			}
			a.thread.Status.Type = "idle"
			if _, err := s.submit(ctx, j, nil); err != nil || !s.subscribed || !slices.Equal(a.calls[before:], []string{"thread/resume", "turn/start"}) {
				t.Fatal("follow-up", err, a.calls)
			}
		})
	}
}

func TestReleaseOnLeaveAndSwitch(t *testing.T) {
	for _, action := range []string{"leave", "switch", "unsupported"} {
		t.Run(action, func(t *testing.T) {
			a, s, j := started(t)
			id := s.current.ID
			a.fail = action == "unsupported"
			if action == "switch" {
				a.thread.ID = "22222222-2222-2222-2222-222222222222"
				s.list = []thread{a.thread}
				j.prompt = "/use 1"
			} else {
				j.prompt = "/chat"
			}
			s.handle(t.Context(), j, nil)
			s.detach()
			if s.subscribed || !slices.Equal(a.unsubscribed, []string{id}) || a.closed != a.fail || slices.Contains(a.calls, "turn/interrupt") {
				t.Fatal(a.calls, a.unsubscribed, a.closed)
			}
		})
	}
}

func TestReleaseRejectedAndPrivilegedChecks(t *testing.T) {
	a, s, j := permissionsFixture(t)
	j.prompt = "ordinary task"
	s.handle(t.Context(), j, nil)
	j.prompt = "allow everything for test"
	s.handle(t.Context(), j, nil)
	if s.full == nil || s.subscribed || !slices.Equal(a.calls, []string{"thread/unsubscribe", "thread/read", "thread/unsubscribe"}) {
		t.Fatal(a.calls)
	}
	j.prompt = fullConfirm + s.full.code
	s.handle(t.Context(), j, nil)
	if !s.subscribed || s.watching != "run-full" {
		t.Fatal("lost privileged task")
	}
}
