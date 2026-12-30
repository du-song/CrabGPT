package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
)

func historyModel(t *testing.T) string {
	t.Helper()
	cli := filepath.Join(t.TempDir(), "codex")
	script := `#!/bin/sh
case " $* " in
 *" --output-schema "*)
 /bin/cat > "$0.plan"
 action='{"action":"chat"}'
 if /bin/grep -q '"Current":"Which one?"' "$0.plan"; then action='{"action":"clarify","argument":"Red or green?"}'; fi
 if /bin/grep -q '"Current":"What was our old price?"' "$0.plan"; then action='{"action":"recall","argument":"Orchid"}'; fi
 printf '{"type":"item.completed","item":{"type":"agent_message","text":"%s"}}\n' "$(printf %s "$action" | /usr/bin/sed 's/"/\\"/g')";;
 *"Summarize this conversation"*)
 /bin/cat > "$0.summary"
 echo '{"type":"item.completed","item":{"type":"agent_message","text":"Prior purchasing decisions."}}';;
 *)
 /bin/cat > "$0.answer"
 echo '{"type":"item.completed","item":{"type":"agent_message","text":"Acknowledged reply"}}';;
esac
echo '{"type":"turn.completed"}'
`
	if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CRAB_CODEX", cli)
	return cli
}

func TestTranscriptConversation(t *testing.T) {
	t.Setenv("CRAB_TRANSCRIPTS", "1")
	cli := historyModel(t)
	f := newRoomFixture(t)
	f.send(f.owner, "/crab on")
	first := f.message(f.guest, "Which one?")
	first.Info.PushName = "Sylvie"
	f.handle(first)
	j := f.get(t)
	d := f.mail.openDesk(j)
	t.Setenv("CRAB_RUN_WORKSPACE", filepath.Base(d.workspace()))
	p := automaticPool{m: f.mail, run: f.runAutomatic, done: make(chan *automaticJob, 4)}
	enqueue := func(j job) {
		j.topic = -j.room - 1
		if err := p.enqueue(t.Context(), j, d, false); err != nil {
			t.Fatal(err)
		}
	}
	send := func(msg string) { f.send(f.guest, msg); enqueue(f.get(t)) }
	enqueue(j)
	second := f.message(f.guest, "Red please")
	second.Info.PushName = "Syd"
	f.handle(second)
	enqueue(f.get(t))
	if p.active != 1 || len(p.queue) != 1 {
		t.Fatal("follow-up ran early")
	}
	if got := takeAutomatic(t, &p).reply.text; got != "Red or green?" {
		t.Fatal(got)
	}
	takeAutomatic(t, &p)
	check := func(required ...string) {
		t.Helper()
		for _, name := range []string{".plan", ".answer"} {
			raw, err := os.ReadFile(cli + name)
			if err != nil {
				t.Fatal(err)
			}
			for _, phrase := range required {
				if !bytes.Contains(raw, []byte(phrase)) {
					t.Fatalf("%s missing %s in %s", name, phrase, raw)
				}
			}
			if bytes.Contains(raw, []byte("raw document sentinel")) && name == ".plan" {
				t.Fatal("planner got raw file")
			}
		}
	}
	check("Red or green?", j.speaker(), "Sylvie", "\"DisplayName\":\"Syd\"")
	if f.mail.count("inbox", "display_name!=''") != 0 {
		t.Fatal("completed messages kept redundant names")
	}
	send("/run return 915+2")
	if got := takeAutomatic(t, &p).reply.text; got != "917" {
		t.Fatal(got)
	}
	saveFixture(t, d, "note.txt", []byte("raw document sentinel"))
	send("/read #1")
	takeAutomatic(t, &p)
	send("Explain that result")
	takeAutomatic(t, &p)
	send("How does that compare?")
	takeAutomatic(t, &p)
	check("917", "Explain that result", "/read #1", "Red or green?")
	d = f.mail.openDesk(j)
	send("Where were we?")
	takeAutomatic(t, &p)
	check("917", "How does that compare?", "Red or green?")
	send("/recall green")
	if s := takeAutomatic(t, &p).reply.text; !strings.Contains(s, "Red or green?") {
		t.Fatal(s)
	}
	if n := f.mail.count("transcript", "1=1"); n != 8 {
		t.Fatal(n)
	}
	if f.mail.count("inbox", "body IS NOT NULL") != 0 {
		t.Fatal("queue retained bodies")
	}
	j.prompt = "/reset"
	if !strings.Contains(f.resetGroup(j, d), "Only") || f.mail.count("transcript", "1=1") != 8 {
		t.Fatal("guest reset")
	}
	j.sender = f.lid
	if !strings.Contains(f.resetGroup(j, d), "cleared") || f.mail.count("transcript", "1=1") != 0 {
		t.Fatal("owner reset")
	}
}

func insertTurns(t *testing.T, a *archive, n int, padding string) {
	t.Helper()
	tx, err := a.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for i := 1; i <= n; i++ {
		v := turn{fmt.Sprintf("Item %d", i), padding}
		if i == 1 {
			v = turn{"Orchid supplier 报价", "Quoted 482.75 EUR"}
		}
		_, err := tx.Exec("INSERT INTO transcript VALUES(?,?,unixepoch(),'text',?,?,?)", a.scope, i, v.Question, v.Answer, turnCost(v))
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}
func TestTranscriptBeyondTwentyAndRestart(t *testing.T) {
	t.Setenv("CRAB_TRANSCRIPTS", "1")
	dir := t.TempDir()
	m := testMail(t, dir)
	j := localChat()
	d := m.openDesk(j)
	insertTurns(t, d.archive, 80, "brief")
	m.cleanup(time.Now().Add(35 * 24 * time.Hour))
	m.db.Close()
	m = testMail(t, dir)
	d = m.openDesk(j)
	d.last = time.Now().Add(-48 * time.Hour)
	d.expire()
	if err := d.prepareHistory(t.Context(), "Where was it?"); err != nil {
		t.Fatal(err)
	}
	if len(d.history) != 80 || d.history[0].Answer != "Quoted 482.75 EUR" {
		t.Fatal("lost first message")
	}
	var buf bytes.Buffer
	if err := showTranscript(filepath.Join(dir, "mailbox.db"), []string{d.archive.scope}, &buf); err != nil || bytes.Count(buf.Bytes(), []byte("\n")) != 80 || !strings.Contains(buf.String(), "482.75") {
		t.Fatal("export", err)
	}
	for _, q := range []string{"报价", "Orchid", "482.75"} {
		v, err := d.archive.find(t.Context(), q, 0, false)
		if err != nil || len(v) != 1 {
			t.Fatal(q, v, err)
		}
	}
	for _, change := range []func(*job){func(j *job) { j.room = 1 }, func(j *job) { j.account.User = "567" }, func(j *job) { j.to = j.account }} {
		other := j
		change(&other)
		isolated := m.openDesk(other)
		if err := isolated.prepareHistory(t.Context(), "Orchid"); err != nil || len(isolated.history) != 0 {
			t.Fatal("scope leak", err)
		}
		if hits, err := isolated.archive.find(t.Context(), "Orchid", 0, true); err != nil || len(hits) > 0 {
			t.Fatal("search leak", err)
		}
	}
}

func TestTranscriptCompactionAndRecall(t *testing.T) {
	t.Setenv("CRAB_TRANSCRIPTS", "1")
	cli := historyModel(t)
	m := testMail(t, t.TempDir())
	j := localChat()
	d := m.openDesk(j)
	insertTurns(t, d.archive, 310, strings.Repeat(" winter", 41))
	d.pending = &changes{problem: func(e error) { t.Error(e) }}
	j.prompt = "What was our old price?"
	if err := d.prepareHistory(t.Context(), j.prompt); err != nil {
		t.Fatal(err)
	}
	if d.history[0].Answer != "Prior purchasing decisions." || d.beforeRecent <= 1 {
		t.Fatal("no summary")
	}
	if n := m.count("transcript", "1=1"); n != 310 {
		t.Fatal(n)
	}
	if s, err := os.ReadFile(cli + ".summary"); err != nil || !bytes.Contains(s, []byte("Orchid")) {
		t.Fatal(err)
	}
	if in, err := plan(t.Context(), d, j); err != nil || in.Action != "chat" {
		t.Fatal(in, err)
	}
	if !strings.Contains(d.history[0].Answer, "482.75") {
		t.Fatal("planner lookup failed")
	}
	total := 0
	for _, v := range d.history {
		total += turnCost(v)
	}
	if total > recentBudget+summaryBudget+2*recallBudget {
		t.Fatal(total)
	}
	d = m.openDesk(j)
	if err := d.prepareHistory(t.Context(), "Orchid"); err != nil || !strings.Contains(d.history[1].Answer, "482.75") {
		t.Fatal("automatic lookup", err)
	}
	if s := d.memory("/reset", ""); !strings.Contains(s, "cleared") {
		t.Fatal(s)
	}
	if m.count("transcript", "1=1") != 0 || m.count("digests", "1=1") != 0 || len(d.history) != 0 {
		t.Fatal("history survived reset")
	}
}

func TestTranscriptVoiceAndReset(t *testing.T) {
	t.Setenv("CRAB_TRANSCRIPTS", "1")
	m := testMail(t, t.TempDir())
	d := m.openDesk(localChat())
	p := automaticPool{m: m, done: make(chan *automaticJob, 4)}
	p.run = func(ctx context.Context, j job, v *desk, _ bool) (result, error) {
		j.voice = &waE2E.AudioMessage{}
		j.prompt = "Recorded spoken question"
		v.capture(j, nil)
		return say("Voice reply"), nil
	}
	queueTestJob(t, &p, d, "a", "first")
	takeAutomatic(t, &p)
	if m.count("transcript", "kind='voice' AND question='Recorded spoken question' AND answer='Voice reply'") != 1 {
		t.Fatal("voice missing")
	}
	queueTestJob(t, &p, d, "b", "second")
	d.memory("/memory", "off")
	takeAutomatic(t, &p)
	if m.openDesk(localChat()).recording() || m.count("transcript", "1=1") != 0 {
		t.Fatal("late reply restored history")
	}
	d.memory("/memory", "on")
	if !m.openDesk(localChat()).recording() {
		t.Fatal("history did not resume")
	}
}

func TestTranscriptLive(t *testing.T) {
	if os.Getenv("LIVE_TEST") != "1" {
		t.Skip()
	}
	t.Setenv("CRAB_TRANSCRIPTS", "1")
	m := testMail(t, t.TempDir())
	j := localChat()
	d := m.openDesk(j)
	insertTurns(t, d.archive, 310, strings.Repeat(" winter", 41))
	d.pending = &changes{problem: func(e error) { t.Error(e) }}
	j.prompt = "What was the Orchid supplier's price from the first message? Give only the number."
	if err := d.prepareHistory(t.Context(), j.prompt); err != nil {
		t.Fatal(err)
	}
	if m.count("digests", "1=1") != 1 {
		t.Fatal("no summary")
	}
	raw, _ := json.Marshal(d.history)
	if !bytes.Contains(raw, []byte("482.75")) {
		t.Fatal("missing price")
	}
	in, err := plan(t.Context(), d, j)
	if err != nil || in.Action != "chat" {
		t.Fatal("expected local history question", in.Action, err)
	}
	answer, err := ask(t.Context(), d.history, j.prompt)
	if err != nil || !strings.Contains(answer, "482.75") {
		t.Fatal(answer, err)
	}
}
