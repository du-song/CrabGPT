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
	expect("已启动", "已连接")
	empty()
	if m.current(self) || m.count("workspaces", "1=1") != 0 {
		t.Fatal("startup activated self")
	}
	send := func(text string) { f.handle(selfNote(f, text)) }
	send("/crab on")
	expect("新建", "自聊", self.scope())
	send("/crab on")
	send("/crab off")
	send("/crab on")
	empty()
	send("/crab off")
	f.send(f.owner, "/crab on")
	expect("新建", "多人群")
	if m.current(self) {
		t.Fatal("off ignored")
	}
	now := time.Now()
	deletion := &events.DeleteChat{JID: f.lid, Timestamp: now}
	f.handle(deletion)
	f.handle(deletion)
	expect("已归档", "聊天已删除", "自聊", self.scope())
	if m.current(self) || m.count("workspaces", "account=dest AND status!='Archived'") != 0 {
		t.Fatal("notification restored workspace")
	}
	f.handle(&events.DeleteChat{JID: f.room, Timestamp: now})
	expect("已归档", "多人群")
	empty()
	send("/crab on")
	self.generation++
	expect("新建", self.scope())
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
		if to != f.owner || !strings.Contains(body, "Family /stop") || !strings.Contains(body, "单人群") {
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
	if m.count("server_notices", "event='archived' AND detail='left group'") != 1 {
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
