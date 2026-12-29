package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

func stamp(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}
func TestCalendarRules(t *testing.T) {
	cases := []struct{ repeat, at, zone, now, first, after, next string }{
		{"once", "+20m", "Europe/Lisbon", "2026-12-29T13:00:00Z", "2026-12-29T13:20:00Z", "", ""},
		{"daily", "08:00", "America/New_York", "2027-03-13T12:00:00Z", "2027-03-13T13:00:00Z", "2027-03-13T13:00:02Z", "2027-03-14T12:00:00Z"},
		{"weekdays", "08:00", "America/New_York", "2027-03-12T12:00:00Z", "2027-03-12T13:00:00Z", "2027-03-12T13:00:02Z", "2027-03-15T12:00:00Z"},
		{"daily", "02:30", "America/New_York", "2027-03-13T05:00:00Z", "2027-03-13T07:30:00Z", "2027-03-13T07:30:01Z", "2027-03-15T06:30:00Z"},
		{"weekly", "2027-07-06 09:00", "Europe/Lisbon", "2027-07-01T00:00:00Z", "2027-07-06T08:00:00Z", "2027-07-06T09:00:00Z", "2027-07-13T08:00:00Z"},
		{"monthly", "2027-01-31 14:00", "UTC", "2027-01-01T10:00:00Z", "2027-01-31T14:00:00Z", "2027-01-31T14:00:01Z", "2027-03-31T14:00:00Z"},
		{"every 30 minutes", "", "UTC", "2027-01-01T10:00:00Z", "2027-01-01T10:30:00Z", "2027-01-01T18:12:00Z", "2027-01-01T18:30:00Z"},
	}
	for _, c := range cases {
		spec := scheduleSpec{Kind: "reminder", Repeat: c.repeat, At: c.at, Zone: c.zone, Body: "Call"}
		task, msg := buildSchedule(spec, stamp(t, c.now))
		if msg != "" || !task.Next.Equal(stamp(t, c.first)) {
			t.Errorf("first %+v %s %v", c, msg, task.Next)
			continue
		}
		if c.after != "" {
			if got := task.following(stamp(t, c.after)); !got.Equal(stamp(t, c.next)) {
				t.Errorf("next %+v %v", c, got)
			}
		} else if !task.following(task.Next).IsZero() {
			t.Error("one-time reminder repeated")
		}
	}
	for _, c := range []scheduleSpec{
		{Kind: "briefing", Repeat: "every 1 minutes", Body: "news"},
		{Kind: "run", Repeat: "daily", At: "01:00", Body: "no code"},
		{Kind: "prompt", Repeat: "once", At: "2027-03-14 02:30", Zone: "America/New_York", Body: "skip DST gap"},
		{Kind: "reminder", Repeat: "once", At: "2025-01-01 12:00", Body: "late"},
		{Kind: "reminder", Repeat: "once", At: "12:00", Zone: "No/Place", Body: "bad zone"},
	} {
		if _, msg := buildSchedule(c, stamp(t, "2026-12-29T12:00:00Z")); msg == "" {
			t.Errorf("accepted %+v", c)
		}
	}
}
func fakeSchedule(t *testing.T, path string, now *time.Time) *scheduler {
	t.Helper()
	s, err := newScheduler(path, &bridge{})
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return *now }
	s.allowed = func(_ context.Context, j job) bool { return j.to == localChat().to && j.account == localChat().account }
	return s
}
func drain(t *testing.T, s *scheduler) {
	t.Helper()
	s.tick(t.Context())
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		n := len(s.active)
		s.mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("scheduler hung")
}
func TestReminderDeliveryAndRestart(t *testing.T) {
	now := stamp(t, "2026-12-29T14:00:00Z")
	dir := t.TempDir()
	path := filepath.Join(dir, "tasks.json")
	s := fakeSchedule(t, path, &now)
	b := bridge{tasks: s}
	d := loadDesk(dir, localChat())
	send := func(text string) string {
		j := localChat()
		j.prompt = text
		r, err := b.process(t.Context(), j, d, &sessions{})
		if err != nil {
			t.Fatal(err)
		}
		return r.text
	}
	for _, p := range []struct{ q, want string }{
		{"Remind me in 20 minutes to stretch", "Scheduled for this chat"},
		{"Remind me in 20 minutes to stretch", "Already scheduled"},
		{"Show my tasks", "#1 reminder"}, {"Pause task 1", "Paused"}, {"Resume task 1", "Resumed"},
		{"Remind me every weekday at 8 AM to read", "weekdays"}, {"Cancel task 2", "Cancelled"},
	} {
		if got := send(p.q); !strings.Contains(got, p.want) {
			t.Fatal(p.q, got)
		}
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("file mode")
	}
	stranger := localChat()
	stranger.to = types.NewJID("901", types.GroupServer)
	if got := s.manage(stranger, "", intent{Action: "cancel_task", Argument: "1"}); !strings.Contains(got, "No scheduled") {
		t.Fatal("isolation", got)
	}
	if len(s.book.Tasks) != 1 {
		t.Fatal("task lost")
	}
	var firstID string
	s.send = func(ctx context.Context, j job, id, text string) bool { firstID = id; return false }
	drain(t, s)
	if firstID != "" {
		t.Fatal("early delivery")
	}
	now = now.Add(21 * time.Minute)
	drain(t, s)
	if firstID == "" || s.book.Tasks[0].Pending == "" {
		t.Fatal("no durable pending message")
	}
	s = fakeSchedule(t, path, &now)
	var sent []string
	s.send = func(ctx context.Context, j job, id, text string) bool {
		if id != firstID || j.to != localChat().to || j.account != localChat().account {
			t.Error("mismatched retry")
		}
		sent = append(sent, text)
		return true
	}
	drain(t, s)
	if len(sent) != 0 {
		t.Fatal("missing backoff")
	}
	now = now.Add(time.Minute)
	drain(t, s)
	drain(t, s)
	if len(sent) != 1 || !strings.Contains(sent[0], "stretch") {
		t.Fatal(sent)
	}
	if len(fakeSchedule(t, path, &now).book.Tasks) != 0 {
		t.Fatal("rescheduled completed reminder")
	}
}
func TestWatchTransitionsAndPrivateDelivery(t *testing.T) {
	now := stamp(t, "2026-12-29T14:00:00Z")
	s := fakeSchedule(t, filepath.Join(t.TempDir(), "tasks.json"), &now)
	j := localChat()
	in := intent{Action: "schedule", Task: &scheduleSpec{Kind: "watch", Repeat: "every 15 minutes", Body: "Public transit closure", Zone: "UTC", Until: "2026-12-29 17:00"}}
	if msg := s.manage(j, "abc", in); !strings.Contains(msg, "#1 watch") {
		t.Fatal(msg)
	}
	result := "Closed"
	calls := 0
	notifications := 0
	s.generate = func(_ context.Context, task scheduledTask) (string, error) { calls++; return result, nil }
	s.send = func(_ context.Context, _ job, id, text string) bool { notifications++; return true }
	now = now.Add(40 * time.Minute)
	s.allowed = func(context.Context, job) bool { return false }
	drain(t, s)
	if calls != 0 || notifications != 0 {
		t.Fatal("unverified group used")
	}
	s.allowed = func(context.Context, job) bool { return true }
	now = now.Add(time.Minute)
	drain(t, s)
	if !s.book.Tasks[0].Next.Equal(stamp(t, "2026-12-29T14:45:00Z")) {
		t.Fatal("catch up", s.book)
	}
	now = now.Add(4 * time.Minute)
	drain(t, s)
	if calls != 2 || notifications != 1 {
		t.Fatal("repeating matching warning", calls, notifications)
	}
	result = noAlert
	now = now.Add(15 * time.Minute)
	drain(t, s)
	result = "Closed again"
	now = now.Add(15 * time.Minute)
	drain(t, s)
	if notifications != 2 {
		t.Fatal("did not re-arm")
	}
	now = now.Add(3 * time.Hour)
	drain(t, s)
	if notifications != 2 || len(s.book.Tasks) != 0 {
		t.Fatal("expired task executed")
	}
}
func TestCancelDuringTask(t *testing.T) {
	now := stamp(t, "2026-12-29T14:00:00Z")
	s := fakeSchedule(t, filepath.Join(t.TempDir(), "tasks.json"), &now)
	s.manage(localChat(), "", intent{Action: "schedule", Task: &scheduleSpec{Kind: "prompt", Repeat: "once", At: "+1m", Body: "Write a short poem"}})
	started, done := make(chan struct{}), make(chan struct{})
	s.generate = func(ctx context.Context, _ scheduledTask) (string, error) {
		close(started)
		<-ctx.Done()
		close(done)
		return "", errors.New("cancelled")
	}
	s.send = func(context.Context, job, string, string) bool { t.Error("sent after cancel"); return false }
	now = now.Add(time.Minute)
	s.tick(t.Context())
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("no background execution")
	}
	s.manage(localChat(), "", intent{Action: "cancel_task", Argument: "1"})
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("not interrupted")
	}
	if len(s.book.Tasks) > 0 {
		t.Fatal("still running")
	}
}
func TestScheduleIntentRestrictions(t *testing.T) {
	now := time.Now()
	for _, text := range []string{"Remind me in 5 minutes to walk", "Remind me tomorrow at 12 pm to call", "Pause task 4", "resume task #9", "stop reminder 7"} {
		in, ok := scheduleIntent(text, now)
		if !ok {
			t.Fatal(text)
		}
		for _, j := range []job{{photo: &waE2E.ImageMessage{}}, {document: &waE2E.DocumentMessage{}}} {
			if cmd, _ := in.command(j); cmd != "" {
				t.Fatal("media ran scheduling action", cmd)
			}
		}
	}
	for _, text := range []string{"Explain how to schedule reminders", "Don't cancel task 3", "Quote: remind me in 5 minutes to walk"} {
		if _, ok := scheduleIntent(text, now); ok {
			t.Fatal(text)
		}
	}
}

func TestScheduledWebAndPrompts(t *testing.T) {
	dir := t.TempDir()
	cli := filepath.Join(dir, "codex")
	t.Setenv("CRAB_CODEX", filepath.Join(dir, "codex"))
	t.Setenv("HOME", dir)
	script := `#!/bin/sh
payload=$(/bin/cat)
printf '%s\n' "$@" > "$HOME/flags"
case " $* " in
 *" --output-schema "*)
 echo '{"type":"item.completed","item":{"type":"agent_message","text":"{\\"action\\":\\"schedule\\",\\"argument\\":\\"\\",\\"files\\":[],\\"task\\":{\\"kind\\":\\"watch\\",\\"repeat\\":\\"every 30 minutes\\",\\"at\\":\\"\\",\\"zone\\":\\"Europe/Lisbon\\",\\"body\\":\\"Airport disruption\\",\\"until\\":\\"\\"}}"}}';;
 *)
 case "$payload" in
  *PRIVATE_SENTINEL*) exit 9;;
  *NoSearch*) ;;
  *) echo '{"type":"item.completed","item":{"type":"web_search"}}';;
 esac
 case "$payload" in
  *Quiet*) text='NO_ALERT';;
  *Inconclusive*) text='Unknown https://example.org/status';;
  *Unsourced*) text='ALERT Disruption reported';;
  *Poem*) text='A short poem';;
  *) text='ALERT Disruption reported https://example.org/status';;
 esac
 echo '{"type":"item.completed","item":{"type":"agent_message","text":"'"$text"'"}}';;
esac
echo '{"type":"turn.completed"}'
`
	if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	j := localChat()
	j.prompt = "Check every half hour and notify me if the airport closes, Lisbon time."
	b := bridge{}
	now := stamp(t, "2026-12-29T12:00:00Z")
	b.tasks = fakeSchedule(t, filepath.Join(dir, "tasks.json"), &now)
	d := loadDesk(dir, j)
	d.document = "PRIVATE_SENTINEL"
	d.prefs.Notes = []string{"PRIVATE_SENTINEL"}
	answer, err := b.process(t.Context(), j, d, &sessions{})
	if err != nil || !strings.Contains(answer.text, "Europe/Lisbon") || len(b.tasks.book.Tasks) != 1 {
		t.Fatal(answer.text, err)
	}
	task := b.tasks.book.Tasks[0]
	for _, c := range []struct {
		kind, body, want string
		fail             bool
	}{
		{"watch", "Airport", "Disruption reported", false}, {"watch", "Quiet", noAlert, false},
		{"watch", "Inconclusive", "", true}, {"watch", "Unsourced", "", true}, {"briefing", "NoSearch", "", true},
		{"prompt", "Poem", "short poem", false},
	} {
		task.Spec.Body = c.body
		task.Spec.Kind = c.kind
		msg, err := scheduledAnswer(t.Context(), task)
		if c.fail != (err != nil) || !strings.Contains(msg, c.want) {
			t.Fatal(c, msg, err)
		}
		flags, _ := os.ReadFile(filepath.Join(dir, "flags"))
		mode := "live"
		if c.kind == "prompt" {
			mode = "disabled"
		}
		for _, flag := range []string{"--web-search\n" + mode, "--disable\nshell_tool", "--disable\nimage_generation"} {
			if !strings.Contains(string(flags), flag) {
				t.Fatal("missing restriction", flag)
			}
		}
	}
}
func TestInvalidScheduleFileFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.json")
	if err := os.WriteFile(path, []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := newScheduler(path, &bridge{})
	if s != nil || err == nil {
		t.Fatal("overwrote damaged data")
	}
}
