package main

import (
	"context"
	"errors"
	"go.mau.fi/whatsmeow/types/events"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSelfDeleteRecreate(t *testing.T) {
	t.Setenv("CRAB_TRANSCRIPTS", "1")
	f := newRoomFixture(t)
	f.activateSolo(t)
	m := f.mail
	send := func(s string) { f.handle(selfNote(f, s)) }
	send("/crab on")
	send("old")
	old := f.get(t)
	d := m.openDesk(old)
	d.prefs.Notes = []string{"old"}
	if err := d.save(); err != nil {
		t.Fatal(err)
	}
	saveFixture(t, d, "private.txt", []byte("old"))
	insertTurns(t, d.archive, 2, "old")
	s, err := newScheduler(filepath.Join(m.folder, "schedules.json"), f.bridge)
	if err != nil {
		t.Fatal(err)
	}
	f.tasks = s
	add := func(j job) {
		t.Helper()
		if got := s.manage(j, "", intent{Action: "schedule", Task: &scheduleSpec{Kind: "reminder", Repeat: "once", At: "+20m", Body: "private"}}); !strings.HasPrefix(got, "Scheduled") {
			t.Fatal(got)
		}
	}
	add(old)
	send("/crab off")
	send("/crab on")
	send("before deletion")
	before := f.get(t)
	if !before.sameWorkspace(old) {
		t.Fatal("off reset the workspace")
	}
	m.submit(before, "", "old job")
	send("queued")
	now := time.Now()
	f.handle(&events.ClearChat{JID: f.owner, Timestamp: now})
	f.handle(&events.DeleteChat{JID: f.guest, Timestamp: now})
	f.handle(&events.DeleteChat{JID: f.owner, FromFullSync: true})
	f.handle(&events.DeleteChat{JID: f.lid, Timestamp: now.Add(-time.Hour), FromFullSync: true})
	if !m.current(old) {
		t.Fatal("unrelated or stale event archived self")
	}
	deletion := &events.DeleteChat{JID: f.lid, Timestamp: now}
	f.handle(deletion)
	send("ignored until explicitly enabled")
	if m.current(old) || !m.current(localChat()) || m.count("inbox", "status!='done'") != 0 || m.count("outgoing", "1=1") != 0 || m.count("work", "finished=0") != 0 || !s.book.Tasks[0].Paused {
		t.Fatal("incorrect cleanup")
	}
	send("/crab on")
	f.handle(deletion)
	send("new")
	j := f.get(t)
	fresh := m.openDesk(j)
	if !j.selfChat() || !m.current(j) || m.current(old) || j.generation != 1 || fresh.path == d.path || len(fresh.prefs.Notes) != 0 || m.count("transcript", "scope=?", j.scope()) != 0 {
		t.Fatal("reused old state")
	}
	if files, err := fresh.catalog(); err != nil || len(files) != 0 {
		t.Fatal("reused files", err)
	}
	if files, err := d.catalog(); err != nil || len(files) != 1 || m.count("transcript", "scope=?", old.scope()) != 2 {
		t.Fatal("lost archive", err)
	}
	if !errors.Is(m.deliver(old, say("late"), 0), context.Canceled) || strings.Contains(m.jobList(j, 0), "#1") || s.book.Tasks[0].belongs(j) {
		t.Fatal("old work escaped")
	}
	add(j)
	if target, ok := s.book.Tasks[1].recipient(); !ok || !m.current(target) || !target.sameWorkspace(j) {
		t.Fatal("reminders broken after reset")
	}
	if err = m.deliver(j, say("new reply"), 0); err != nil {
		t.Fatal(err)
	}
	if err = m.flush(t.Context(), func(_ context.Context, item delivery) bool {
		if !item.j.sameWorkspace(j) || !m.current(item.j) {
			t.Fatal("misdirected reply")
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(m.submit(j, "", "new job"), "Queued") {
		t.Fatal("new job failed")
	}
	saveFixture(t, fresh, "new.txt", []byte("current"))
	m.db.Close()
	f.mail = testMail(t, m.folder)
	send("after restart")
	after := f.get(t)
	if !after.sameWorkspace(j) || !f.mail.current(after) || !strings.Contains(f.mail.jobList(after, 0), "#2") {
		t.Fatal("new state not durable")
	}
	checkPurge(t, f.mail, old, j)
}

func checkPurge(t *testing.T, m *mailbox, old, current job) {
	t.Helper()
	var out strings.Builder
	run := func(args ...string) string {
		t.Helper()
		out.Reset()
		if err := workspaceCommand(m.folder, args, &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if list := run("workspaces", "--archived"); !strings.Contains(list, old.scope()) || !strings.Contains(list, "chat deleted") || strings.Contains(list, current.scope()) || !strings.Contains(list, "Message yourself") {
		t.Fatal(list)
	}
	if list := run("purge", "--older-than", "90d"); strings.Contains(list, old.scope()) {
		t.Fatal("ignored age")
	}
	if _, err := m.db.Exec("UPDATE workspaces SET changed=unixepoch()-100*86400"); err != nil {
		t.Fatal(err)
	}
	if list := run("purge", "--older-than", "90d"); !strings.Contains(list, old.scope()) || strings.Contains(list, current.scope()) || m.count("transcript", "scope=?", old.scope()) != 2 {
		t.Fatal(list)
	}
	lock, err := workspaceLock(m.folder)
	if err != nil {
		t.Fatal(err)
	}
	if workspaceCommand(m.folder, []string{"purge", "--older-than", "90d", "--confirm"}, &out) == nil {
		t.Fatal("concurrent purge")
	}
	lock.Close()
	if list := run("purge", "--older-than", "90d", "--confirm"); !strings.Contains(list, "Removed 1") {
		t.Fatal(list)
	}
	if m.count("transcript", "scope=?", old.scope()) != 0 || m.count("work", "generation=0") != 0 || m.count("work", "generation=1") != 1 || m.count("workspaces", "1=1") != 2 {
		t.Fatal("wrong purged rows")
	}
	if _, err = os.Stat(deskPath(m.folder, old)); !os.IsNotExist(err) {
		t.Fatal("old settings retained", err)
	}
	if _, err = os.Stat(m.openDesk(old).workspace()); !os.IsNotExist(err) {
		t.Fatal("old files retained", err)
	}
	if files, err := m.openDesk(current).catalog(); err != nil || len(files) != 1 {
		t.Fatal("deleted current files", err)
	}
	s, err := newScheduler(filepath.Join(m.folder, "schedules.json"), &bridge{})
	if err != nil || len(s.book.Tasks) != 1 || !s.book.Tasks[0].belongs(current) {
		t.Fatal("wrong schedules", err)
	}
}

func TestSelfLegacyArchive(t *testing.T) {
	t.Setenv("CRAB_TRANSCRIPTS", "1")
	f := newRoomFixture(t)
	f.activateSolo(t)
	old := job{account: f.owner, to: f.owner}
	insertTurns(t, f.mail.openDesk(old).archive, 1, "old")
	if _, err := f.mail.db.Exec("DROP TABLE workspaces"); err != nil {
		t.Fatal(err)
	}
	f.mail.db.Close()
	f.mail = testMail(t, f.mail.folder)
	if f.mail.current(old) || f.mail.count("workspaces", "status='Disabled' AND scope=?", old.scope()) != 1 {
		t.Fatal("legacy notes missing or enabled")
	}
	f.handle(&events.DeleteChat{JID: f.owner, Timestamp: time.Now()})
	f.handle(selfNote(f, "/crab on"))
	f.handle(selfNote(f, "new"))
	if j := f.get(t); j.generation != 1 || j.scope() == old.scope() {
		t.Fatal("legacy history reused")
	}
}

func TestSelfDeleteInvalidatesMail(t *testing.T) {
	m := newGoogleMock(t)
	send := func(s string) { m.handle(selfNote(m.roomFixture, s)) }
	send("/crab on")
	send("/email ada@example.org | Test | No")
	cmd := confirmCommand(t, m.googleReply(t))
	m.handle(&events.DeleteChat{JID: m.owner, Timestamp: time.Now()})
	send("/crab on")
	send(cmd)
	m.googleReply(t)
	if len(m.calls) > 0 {
		t.Fatal("old send confirmation worked")
	}
	send("/gmail")
	if got := m.googleReply(t); !strings.Contains(got, "Private snippet") {
		t.Fatal(got)
	}
}
