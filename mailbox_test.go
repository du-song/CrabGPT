package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

func testMail(t *testing.T, dir string) *mailbox {
	t.Helper()
	m, err := openMailbox(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.db.Close() })
	return m
}
func checkReaction(t *testing.T, m *mailbox, j job, want string) {
	t.Helper()
	var got string
	err := m.db.QueryRow("SELECT emoji FROM reactions WHERE account=? AND dest=? AND target=?", j.account.String(), j.to.String(), j.id).Scan(&got)
	if err != nil || got != want {
		t.Fatalf("reaction %s got %q %v", want, got, err)
	}
}
func TestDurableInboxAndDelivery(t *testing.T) {
	dir := t.TempDir()
	m := testMail(t, dir)
	j := localChat()
	j.id = "origin"
	text := "hello"
	msg := &waE2E.Message{Conversation: &text}
	for range 2 {
		if err := m.push(j, msg); err != nil {
			t.Fatal(err)
		}
	}
	if n := m.count("inbox", "1=1"); n != 1 {
		t.Fatal("duplicate", n)
	}
	checkReaction(t, m, j, "👀")
	if info, err := os.Stat(filepath.Join(dir, "mailbox.db")); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("permissions")
	}
	m.db.Close()
	m = testMail(t, dir)
	input, status, err := m.next(j)
	if err != nil || input.id != j.id || input.prompt != "hello" || status != "queued" || !m.startInput(input) || m.startInput(input) {
		t.Fatal(input, status, err)
	}
	m.reaction(j, "⚙️")
	checkReaction(t, m, j, "⚙️")
	if err = m.deliver(input, result{text: "hello world", file: attachment{"hello.txt", []byte("document")}}, 0); err != nil {
		t.Fatal(err)
	}
	if m.count("inbox", "body IS NOT NULL") != 0 {
		t.Fatal("kept completed messages")
	}
	var retryID string
	err = m.flush(t.Context(), func(ctx context.Context, item delivery) bool {
		if item.j.id != j.id || item.j.to != j.to || item.j.account != j.account {
			t.Fatal(item)
		}
		if item.kind == "file" {
			retryID = item.j.outID
			return false
		}
		return true
	})
	if err != nil || retryID == "" || m.count("outgoing", "1=1") != 1 {
		t.Fatal("lost delivery", err)
	}
	checkReaction(t, m, j, "🔄")
	m.db.Close()
	m = testMail(t, dir)
	m.db.Exec("UPDATE outgoing SET due=0")
	err = m.flush(t.Context(), func(ctx context.Context, item delivery) bool {
		if item.j.outID != retryID || string(item.data) != "document" || item.name != "hello.txt" {
			t.Fatal("bad retry", item)
		}
		return true
	})
	if err != nil || m.count("outgoing", "1=1") != 0 {
		t.Fatal(err)
	}
	checkReaction(t, m, j, "✅")
	// A slow reaction acknowledgement cannot delete a more recent state.
	err = m.reactOnce(t.Context(), func(ctx context.Context, j job, emoji string) bool {
		if emoji != "✅" {
			t.Fatal(emoji)
		}
		m.reaction(j, "⚠️")
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	checkReaction(t, m, j, "⚠️")
}
func TestInterruptedInputIsNotReexecuted(t *testing.T) {
	dir := t.TempDir()
	m := testMail(t, dir)
	j := localChat()
	for n := range 16 {
		j.id = fmt.Sprint(n)
		if err := m.push(j, &waE2E.Message{Conversation: &j.id}); err != nil {
			t.Fatal(err)
		}
	}
	if m.count("inbox", "status='queued'") != 16 {
		t.Fatal("lost messages")
	}
	first, _, err := m.next(j)
	if err != nil || !m.startInput(first) {
		t.Fatal(err)
	}
	m.db.Close()
	m = testMail(t, dir)
	item, status, err := m.next(j)
	if err != nil || status != "interrupted" || item.id != "0" || item.prompt != "" {
		t.Fatal("replayed side effect", item, err)
	}
	if _, _, err = m.next(job{}); err == nil {
		t.Fatal("cross-chat read")
	}
}
func TestSoloReplyStaysInConversation(t *testing.T) {
	t.Setenv("CRAB_TRANSCRIPTS", "1")
	dir := t.TempDir()
	m := testMail(t, dir)
	root := localChat()
	root.id = "input"
	root.seq = 1
	d := m.openDesk(root)
	entry := &exchange{scope: d.archive.scope, kind: "text", turn: turn{Question: "Where are we?"}}
	r := say("Lisbon")
	entry.complete(r)
	r.entry = entry
	if err := m.deliver(root, r, 0); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := m.db.QueryRow("SELECT mid FROM outgoing").Scan(&id); err != nil {
		t.Fatal(err)
	}
	// A selection saved by an earlier version must not split the chat again.
	if _, err := m.db.Exec("CREATE TABLE selection(account TEXT,dest TEXT,topic INTEGER);"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.db.Exec("INSERT INTO selection VALUES(?,?,5)", root.account.String(), root.to.String()); err != nil {
		t.Fatal(err)
	}
	m.db.Close()
	m = testMail(t, dir)
	question, fake := "What country?", "Do not use this copied text"
	ext := &waE2E.ExtendedTextMessage{Text: &question, ContextInfo: &waE2E.ContextInfo{StanzaID: &id, QuotedMessage: &waE2E.Message{Conversation: &fake}}}
	reply, ok := replayMessage(root, &waE2E.Message{ExtendedTextMessage: ext})
	if !ok || reply.reply.GetStanzaID() != id {
		t.Fatal("lost reply ID")
	}
	reply.seq = 2
	after := m.openDesk(reply)
	if err := after.prepareHistory(t.Context(), question); err != nil {
		t.Fatal(err)
	}
	if _, err := after.resolveReply(t.Context(), &reply); err != nil {
		t.Fatal(err)
	}
	if len(after.history) != 2 || after.history[1].Answer != "Lisbon" || !strings.Contains(after.history[1].Question, "Reply target") {
		t.Fatal(after.history)
	}
	if d.path != after.path || d.archive.scope != after.archive.scope || d.workspace() != after.workspace() {
		t.Fatal("reply changed chats")
	}
	other := reply
	other.to = types.NewJID("246", types.GroupServer)
	separate := m.openDesk(other)
	if _, err := separate.resolveReply(t.Context(), &other); err != nil || len(separate.history) != 0 {
		t.Fatal("cross-chat reply", err)
	}
	if strings.Contains(m.submit(root, "", "Compare train routes"), "thread") || strings.Contains(m.jobList(root, 0), "thread") {
		t.Fatal("thread labels in jobs")
	}
}
func waitForJobs(t *testing.T, m *mailbox) {
	t.Helper()
	stop := time.Now().Add(time.Second * 4)
	for time.Now().Before(stop) {
		m.mu.Lock()
		n := len(m.running)
		m.mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("worker did not finish")
}
func TestConcurrentBackgroundAndCancellation(t *testing.T) {
	dir := t.TempDir()
	m := testMail(t, dir)
	owner := localChat()
	for i := 1; i <= 4; i++ {
		j := owner
		j.id = fmt.Sprint(i)
		j.prompt = "in the background, find trains"
		if msg, ok := m.jobCommand(j, "model"); !ok || !strings.Contains(msg, "Queued job") {
			t.Fatal(msg)
		}
		checkReaction(t, m, j, "⏳")
	}
	start := make(chan int64, 4)
	release := make(chan struct{})
	run := func(ctx context.Context, w workItem) result {
		start <- w.id
		select {
		case <-ctx.Done():
			return result{}
		case <-release:
			return say("ready")
		}
	}
	m.startWork(t.Context(), owner, run)
	for range 3 {
		select {
		case <-start:
		case <-time.After(2 * time.Second):
			t.Fatal("blocked on job")
		}
	}
	if m.count("work", "stage='queued'") != 1 {
		t.Fatal("unexpected concurrency")
	}
	if !strings.Contains(m.cancelJob(owner, 2), "Cancelled") {
		t.Fatal("cancel")
	}
	j := owner
	j.id = "2"
	checkReaction(t, m, j, "🛑")
	close(release)
	waitForJobs(t, m)
	if m.count("outgoing", "1=1") != 2 {
		t.Fatal("missing job completion or sent cancelled work")
	}
	m.db.Close()
	m = testMail(t, dir)
	m.startWork(t.Context(), owner, run)
	waitForJobs(t, m)
	if m.count("work", "prompt!=''") != 0 || m.count("outgoing", "1=1") != 3 {
		t.Fatal("restart failed")
	}
}
func TestConcurrentFileNumbers(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	for n := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			j := localChat()
			if _, e := loadDesk(dir, j).storeFile(attachment{"test.txt", []byte(fmt.Sprint(n))}, "out"); e != nil {
				t.Error(e)
			}
		}()
	}
	wg.Wait()
	all, e := loadDesk(dir, localChat()).catalog()
	if e != nil || len(all) != 4 {
		t.Fatal(len(all), e)
	}
}

func TestTemporaryGroupFailureRequeuesWork(t *testing.T) {
	m := testMail(t, t.TempDir())
	j := localChat()
	j.id = "waiting"
	m.submit(j, "", "Example")
	m.startWork(t.Context(), j, func(context.Context, workItem) result { return result{retry: true} })
	waitForJobs(t, m)
	if m.count("work", "stage='queued' AND retry>0 AND prompt!=''") != 1 || m.count("outgoing", "1=1") != 0 {
		t.Fatal("work lost")
	}
	checkReaction(t, m, j, "🔄")
	m.db.Exec("UPDATE work SET retry=0")
	m.startWork(t.Context(), j, func(context.Context, workItem) result { return say("ok") })
	waitForJobs(t, m)
	if m.count("work", "finished>0") != 1 || m.count("outgoing", "1=1") != 1 {
		t.Fatal("work lost")
	}
}

func TestMonitorBaselinePersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "schedule.json")
	now := stamp(t, "2026-12-29T14:00:00Z")
	s := fakeSchedule(t, path, &now)
	in := intent{Action: "schedule", Task: &scheduleSpec{Kind: "monitor", Repeat: "every 15 minutes", Body: "Check published estimated arrival time", Zone: "UTC"}}
	if msg := s.manage(localChat(), "", in); !strings.Contains(msg, "#1 monitor") {
		t.Fatal(msg)
	}
	var sent []string
	sample := "12:30 EST\nhttps://example.org/a"
	check := func() {
		s.generate = func(context.Context, scheduledTask) (string, error) { return sample, nil }
		s.send = func(_ context.Context, _ job, id, text string) bool { sent = append(sent, text); return true }
		now = now.Add(15 * time.Minute)
		drain(t, s)
	}
	check()
	s = fakeSchedule(t, path, &now)
	sample = "12:30 EST\nhttps://example.org/b"
	check()
	if len(sent) != 0 {
		t.Fatal("alerted on baseline or URL only", sent)
	}
	sample = "12:54 EST\nhttps://example.org/b"
	check()
	check()
	if len(sent) != 1 || !strings.Contains(sent[0], "12:30 EST → 12:54 EST") {
		t.Fatal(sent)
	}
}
