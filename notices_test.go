package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

func TestServerNoticeLifecycle(t *testing.T) {
	f := newRoomFixture(t)
	m := f.mail
	expect := func(parts ...string) {
		t.Helper()
		called := false
		err := m.flushServerNotice(t.Context(), f.owner, func(_ context.Context, to types.JID, id, body string) bool {
			called = true
			if to != f.owner || id == "" || !isBridgeReply(body) {
				t.Fatal("wrong delivery", to, body)
			}
			for _, s := range parts {
				if !strings.Contains(body, s) {
					t.Fatal(body, "missing", s)
				}
			}
			f.handle(selfNote(f, body))
			return true
		})
		if !called || err != nil || m.count("inbox", "status='queued'") != 0 {
			t.Fatal("notice missing or echoed", err)
		}
	}
	empty := func() {
		t.Helper()
		if n := m.count("server_notices", "1=1"); n != 0 {
			t.Fatal("extra notifications", n)
		}
	}
	self := job{account: f.owner, to: f.owner}
	for range 2 {
		if err := m.queueServerNotice(f.owner, "started", ""); err != nil {
			t.Fatal(err)
		}
	}
	expect("CrabGPT started", "WhatsApp is connected")
	empty()
	if m.current(self) || m.count("workspaces", "1=1") != 0 {
		t.Fatal("startup activated self")
	}
	send := func(text string) { f.handle(selfNote(f, text)) }
	send("/crab on")
	expect("Workspace created", "Message yourself", self.scope())
	send("/crab on")
	send("/crab off")
	send("/crab on")
	empty()
	send("/crab off")
	f.send(f.owner, "/crab on")
	expect("Workspace created", "Shared group")
	if m.current(self) {
		t.Fatal("off ignored")
	}
	now := time.Now()
	deletion := &events.DeleteChat{JID: f.lid, Timestamp: now}
	f.handle(deletion)
	f.handle(deletion)
	expect("Archived 1 workspace", "Message yourself was deleted", self.scope())
	if m.current(self) || m.count("workspaces", "account=dest AND status!='Archived'") != 0 {
		t.Fatal("notification restored workspace")
	}
	f.handle(&events.DeleteChat{JID: f.room, Timestamp: now})
	expect("Archived 1 shared workspace")
	empty()
	send("/crab on")
	self.generation++
	expect("Workspace created", self.scope())
	empty()
}

func TestServerNoticeRetryAndIsolation(t *testing.T) {
	f := newRoomFixture(t)
	m := f.mail
	if err := m.queueServerNotice(f.owner, "health", "Check"); err != nil {
		t.Fatal(err)
	}
	var first string
	send := func(_ context.Context, to types.JID, id, body string) bool {
		if to != f.owner || !strings.Contains(body, "Check") {
			t.Fatal("account mismatch")
		}
		if first == "" {
			first = id
			return false
		}
		if first != id {
			t.Fatal("changed message ID")
		}
		return true
	}
	other := types.NewJID("12345", types.DefaultUserServer)
	for _, user := range []types.JID{other, f.room, f.owner} {
		if err := m.flushServerNotice(t.Context(), user, send); err != nil {
			t.Fatal(err)
		}
	}
	if first == "" || m.count("server_notices", "attempts=1 AND due>unixepoch()") != 1 {
		t.Fatal("no retry")
	}
	if _, err := m.db.Exec("UPDATE server_notices SET due=0"); err != nil {
		t.Fatal(err)
	}
	m.db.Close()
	m = testMail(t, m.folder)
	if err := m.flushServerNotice(t.Context(), f.owner, send); err != nil || m.count("server_notices", "1=1") != 0 {
		t.Fatal("retry failed", err)
	}
}

func TestServerNoticeTransactions(t *testing.T) {
	f := newRoomFixture(t)
	m := f.mail
	j := localChat()
	j.chatName = "Family\n/stop"
	tx, err := m.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err = markWorkspace(tx, j, roomState{mode: "private", epoch: 1}, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	if err = tx.Rollback(); err != nil || m.count("server_notices", "1=1") != 0 {
		t.Fatal("rolled back event", err)
	}
	j.id = "group"
	if err = m.changeRoom(j, "private", time.Now().Unix(), 0); err != nil {
		t.Fatal(err)
	}
	if err = m.flushServerNotice(t.Context(), f.owner, func(_ context.Context, to types.JID, id, body string) bool {
		if to != f.owner || !strings.Contains(body, "Family /stop") || !strings.Contains(body, "Solo group") {
			t.Fatal(body)
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if m.count("server_notices", "1=1") != 0 {
		t.Fatal("unexpected event")
	}
	f.handle(&events.GroupInfo{JID: f.room, Timestamp: time.Now(), Leave: []types.JID{f.lid}})
	if m.count("server_notices", "event='archived' AND detail LIKE 'You left %'") != 1 {
		t.Fatal("missing archive")
	}
	if _, err = m.db.Exec("UPDATE workspaces SET changed=unixepoch()-100*86400"); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	args := []string{"purge", "--older-than", "90d"}
	if err = workspaceCommand(m.folder, args, &out); err != nil || m.count("server_notices", "event='purged'") != 0 {
		t.Fatal("preview generated event", err)
	}
	if err = workspaceCommand(m.folder, append(args, "--confirm"), &out); err != nil || m.count("server_notices", "event='purged' AND scope=?", j.scope()) != 1 {
		t.Fatal("missing purge", err)
	}
}
func TestServerNoticeOnePerDeparture(t *testing.T) {
	t.Setenv("CRAB_TRANSCRIPTS", "1")
	f := newRoomFixture(t)
	m := f.mail
	// Simulate the old trigger surviving an upgrade.
	if _, err := m.db.Exec(`CREATE TRIGGER notify_archived AFTER UPDATE OF status ON workspaces
 WHEN NEW.status='Archived' BEGIN INSERT INTO server_notices(account,event) VALUES(NEW.account,'archived'); END;`); err != nil {
		t.Fatal(err)
	}
	m.db.Close()
	f.mail = testMail(t, m.folder)
	m = f.mail
	j := localChat()
	j.chatName = "My Project"
	now := time.Now()
	for i, mode := range []string{"on", "private"} {
		j.id = mode
		if err := m.changeRoom(j, mode, now.Unix(), 0); err != nil {
			t.Fatal(err)
		}
		w := j
		if mode == "on" {
			w.room = f.checkMode(t, "on").epoch
		}
		insertTurns(t, m.openDesk(w).archive, []int{6, 9}[i], "text")
	}
	if _, err := m.db.Exec("DELETE FROM server_notices WHERE event='created'"); err != nil {
		t.Fatal(err)
	}
	f.handle(&events.GroupInfo{JID: f.room, Timestamp: now, Leave: []types.JID{f.lid}})
	f.handle(&events.DeleteChat{JID: f.room, Timestamp: now})
	if m.count("workspaces", "status='Archived'") != 2 || m.count("server_notices", "1=1") != 1 {
		t.Fatal("expected two archives and one notification")
	}
	err := m.flushServerNotice(t.Context(), f.owner, func(_ context.Context, to types.JID, id, body string) bool {
		want := replyPrefix + "You left “My Project”.\nArchived 2 workspaces (1 solo, 1 shared) · 15 saved turns."
		if to != f.owner || body != want {
			t.Fatalf("unexpected summary %q", body)
		}
		return true
	})
	if err != nil || m.count("server_notices", "1=1") != 0 {
		t.Fatal(err)
	}
}

func TestServerNoticeEnglish(t *testing.T) {
	for _, tc := range []struct {
		n    serverNotice
		want string
	}{
		{serverNotice{event: "started"}, "CrabGPT started. WhatsApp is connected."},
		{serverNotice{event: "created", kind: "shared", name: "计划", scope: "chat-test"}, "Workspace created\nShared group · 计划 · chat-test"},
		{serverNotice{event: "archived", detail: "left group", kind: "solo", scope: "chat-test"}, "You left the group.\nWorkspace archived · chat-test"},
		{serverNotice{event: "purged", scope: "chat-test"}, "Workspace permanently deleted · chat-test"},
		{serverNotice{event: "health", detail: "Bridge checks recovered."}, "Bridge checks recovered."},
	} {
		if got := tc.n.text(); got != replyPrefix+tc.want {
			t.Fatal(got)
		}
	}
}
