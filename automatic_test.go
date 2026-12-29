package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
)

func TestAutomaticRouting(t *testing.T) {
	j := localChat()
	for _, s := range []string{"please analyze this", "show my files", "/edit crop", "/search trains", "/models", "/sheet fares", "run this code: 42", "bridge health", "How are you?"} {
		j.prompt = s
		if !automaticRequest(j, false) {
			t.Errorf("blocked inbox: %q", s)
		}
	}
	for _, s := range []string{"/sessions abc", "/use 2", "/chat", "/new fm1", "/help", "show my tasks", "research status", "deep research on ferries", "/reset", "turn memory off", "remember that I drink tea"} {
		j.prompt = s
		if automaticRequest(j, false) {
			t.Errorf("missed control: %q", s)
		}
	}
	j.prompt = "write tests"
	if automaticRequest(j, true) {
		t.Fatal("stole coding prompt")
	}
	j.photo = &waE2E.ImageMessage{}
	if !automaticRequest(j, false) || automaticRequest(j, true) {
		t.Fatal("photo routing")
	}
	j.photo = nil
	j.prompt = "/browse example.org"
	if !automaticRequest(j, true) {
		t.Fatal("blocked on explicit tool")
	}
}

func queueTestJob(t *testing.T, p *automaticPool, d *desk, id, prompt string) job {
	t.Helper()
	j := localChat()
	j.id = id
	if err := p.m.push(j, &waE2E.Message{Conversation: &prompt}); err != nil {
		t.Fatal(err)
	}
	j, _, err := p.m.next(j)
	if err != nil || !p.m.startInput(j) {
		t.Fatalf("start %v", err)
	}
	if err = p.enqueue(t.Context(), j, d, false); err != nil {
		t.Fatal(err)
	}
	return j
}
func takeAutomatic(t *testing.T, p *automaticPool) *automaticJob {
	t.Helper()
	select {
	case a := <-p.done:
		p.finish(a)
		return a
	case <-time.After(4 * time.Second):
		t.Fatal("worker did not complete")
		return nil
	}
}

func TestAutomaticPriorityAndCancellation(t *testing.T) {
	m := testMail(t, t.TempDir())
	j := localChat()
	d := loadDesk(m.folder, j)
	p := automaticPool{m: m, done: make(chan *automaticJob, 4)}
	p.run = func(ctx context.Context, j job, d *desk, _ bool) (result, error) {
		if j.prompt == "hello" {
			return say("quick reply"), nil
		}
		<-ctx.Done()
		return say("should be discarded"), nil
	}
	for n := 1; n <= 4; n++ {
		queueTestJob(t, &p, d, fmt.Sprint(n), "/search topic")
	}
	if len(p.queue) != 1 || p.active != 3 {
		t.Fatal("unbounded concurrency")
	}
	j.prompt = "show jobs"
	if r, ok := m.jobCommand(j, ""); !ok || !strings.Contains(r, "#4 · waiting") {
		t.Fatal(r)
	}
	queueTestJob(t, &p, d, "5", "hello")
	if a := takeAutomatic(t, &p); a.j.id != "5" || a.reply.text != "quick reply" {
		t.Fatal("lost priority")
	}
	for i := 4; i >= 1; i-- {
		j.prompt = fmt.Sprintf("cancel job %d", i)
		if s, ok := m.jobCommand(j, ""); !ok || !strings.HasPrefix(s, "Cancelled") {
			t.Fatal(s)
		}
	}
	for p.active > 0 {
		takeAutomatic(t, &p)
	}
	if len(p.queue) != 0 || m.count("inbox", "body IS NOT NULL") != 0 || m.count("work", "finished=0") != 0 || m.count("outgoing", "1=1") != 1 {
		t.Fatal("abandoned work or late reply")
	}
	j.id = "1"
	checkReaction(t, m, j, "🛑")
}

func TestAutomaticConcurrentContext(t *testing.T) {
	m := testMail(t, t.TempDir())
	d := loadDesk(m.folder, localChat())
	d.memory("/memory", "on")
	p := automaticPool{m: m, done: make(chan *automaticJob, 4)}
	release := make(chan struct{})
	p.run = func(ctx context.Context, j job, d *desk, _ bool) (result, error) {
		if j.id == "first" {
			select {
			case <-ctx.Done():
				return result{}, ctx.Err()
			case <-release:
			}
		}
		d.lastAnswer = j.id
		return say(j.id), d.remember(j.prompt, j.id)
	}
	queueTestJob(t, &p, d, "first", "slow")
	queueTestJob(t, &p, d, "next", "quick")
	takeAutomatic(t, &p)
	d.memory("/remember", "tea")
	close(release)
	takeAutomatic(t, &p)
	got := loadDesk(m.folder, localChat())
	if len(got.history) != 2 || got.history[0].Question != "slow" || got.history[1].Question != "quick" || d.lastAnswer != "next" || len(got.prefs.Notes) != 1 {
		t.Fatal(got.history, d.lastAnswer, got.prefs.Notes)
	}
	queueTestJob(t, &p, d, "third", "reset me")
	d.memory("/reset", "")
	takeAutomatic(t, &p)
	if d.lastAnswer != "" || len(loadDesk(m.folder, localChat()).history) != 0 {
		t.Fatal("restored cleared memory")
	}
}

func TestAutomaticRealPlannerPath(t *testing.T) {
	dir := t.TempDir()
	cli := filepath.Join(dir, "codex")
	fake := `#!/bin/sh
payload=$(/bin/cat)
case " $* " in
 *" --output-schema "*)
  case "$payload" in
  *slow*) exec /bin/sleep 30;;
  *) echo '{"type":"item.completed","item":{"type":"agent_message","text":"{\\"Action\\":\\"chat\\"}"}}';;
  esac;;
 *) echo '{"type":"item.completed","item":{"type":"agent_message","text":"Quick answer"}}';;
esac
echo '{"type":"turn.completed"}'
`
	if err := os.WriteFile(cli, []byte(fake), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CRAB_CODEX", filepath.Join(dir, "codex"))
	m := testMail(t, dir)
	b := bridge{mail: m}
	d := loadDesk(dir, localChat())
	p := automaticPool{m: m, done: make(chan *automaticJob, 4), run: b.runAutomatic}
	j := queueTestJob(t, &p, d, "slow", "slow question")
	queueTestJob(t, &p, d, "quick", "quick question")
	if got := takeAutomatic(t, &p); got.j.id != "quick" || got.reply.text != "Quick answer" {
		t.Fatal(got.reply.text)
	}
	m.cancelJob(j, 1)
	takeAutomatic(t, &p)
	if len(d.history) != 1 || d.history[0].Answer != "Quick answer" {
		t.Fatal(d.history)
	}
}

func TestAutomaticInterruptedOnRestart(t *testing.T) {
	dir := t.TempDir()
	m := testMail(t, dir)
	j := localChat()
	j.id = "inflight"
	text := "run this code"
	if err := m.push(j, &waE2E.Message{Conversation: &text}); err != nil {
		t.Fatal(err)
	}
	j, _, err := m.next(j)
	if err != nil || !m.startInput(j) {
		t.Fatal(err)
	}
	_, err = m.db.Exec("INSERT INTO work(account,dest,mid,prompt,stage) VALUES(?,?,?,'','working')", j.account.String(), j.to.String(), j.id)
	if err != nil {
		t.Fatal(err)
	}
	m.db.Close()
	m = testMail(t, dir)
	if _, status, err := m.next(j); err != nil || status != "interrupted" || m.count("work", "stage='interrupted' AND finished>0") != 1 {
		t.Fatal("unsafe replay", status, err)
	}
}

func TestAutomaticFileAndSettings(t *testing.T) {
	m := testMail(t, t.TempDir())
	b := bridge{mail: m}
	d := loadDesk(m.folder, localChat())
	d.models = []string{"first", "second"}
	p := automaticPool{m: m, done: make(chan *automaticJob, 4), run: b.runAutomatic}
	saveFixture(t, d, "note.txt", []byte("example"))
	queueTestJob(t, &p, d, "file", "/download 1")
	queueTestJob(t, &p, d, "model", "use model 2")
	d.memory("/remember", "keep this")
	takeAutomatic(t, &p)
	takeAutomatic(t, &p)
	live := loadDesk(m.folder, localChat())
	if string(d.download.data) != "example" || live.prefs.Model != "second" || len(live.prefs.Notes) != 1 || m.count("outgoing", "kind='file'") != 1 {
		t.Fatal("file or settings lost", live.prefs)
	}
}
