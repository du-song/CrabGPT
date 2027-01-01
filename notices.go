package main

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

// Install after catalog backfill. Events commit with their workspace changes.
// This queue has no destination column: only the linked account can receive it.
const noticeSchema = `
CREATE TABLE IF NOT EXISTS server_notices(
 seq INTEGER PRIMARY KEY AUTOINCREMENT, account TEXT NOT NULL,
 mid TEXT NOT NULL DEFAULT (hex(randomblob(8))), ts INTEGER NOT NULL DEFAULT (unixepoch()),
 event TEXT NOT NULL, detail TEXT NOT NULL DEFAULT '', scope TEXT NOT NULL DEFAULT '',
 kind TEXT NOT NULL DEFAULT '', name TEXT NOT NULL DEFAULT '',
 due INTEGER NOT NULL DEFAULT 0, attempts INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX IF NOT EXISTS pending_startup ON server_notices(account) WHERE event='started';
CREATE TRIGGER IF NOT EXISTS notify_created AFTER INSERT ON workspaces WHEN NEW.status='Active'
BEGIN
 INSERT INTO server_notices(account,event,scope,kind,name)
 VALUES(NEW.account,'created',NEW.scope,CASE WHEN NEW.dest=NEW.account THEN 'self' WHEN NEW.room=0 THEN 'solo' ELSE 'shared' END,NEW.name);
END;
CREATE TRIGGER IF NOT EXISTS notify_archived AFTER UPDATE OF status ON workspaces
WHEN NEW.status='Archived' AND OLD.status!='Archived'
BEGIN
 INSERT INTO server_notices(account,event,scope,kind,name,detail)
 VALUES(NEW.account,'archived',NEW.scope,CASE WHEN NEW.dest=NEW.account THEN 'self' WHEN NEW.room=0 THEN 'solo' ELSE 'shared' END,NEW.name,NEW.reason);
END;
CREATE TRIGGER IF NOT EXISTS notify_purged AFTER DELETE ON workspaces WHEN OLD.status='Archived'
BEGIN
 INSERT INTO server_notices(account,event,scope) VALUES(OLD.account,'purged',OLD.scope);
END;`

type serverNotice struct {
	event, detail, scope, kind, name string
	ts                               int64
}

func (n serverNotice) text() string {
	var body string
	switch n.event {
	case "started":
		body = "CrabGPT 已启动，WhatsApp 已连接。"
	case "health":
		body = n.detail
	case "purged":
		body = "工作区已永久删除 · " + n.scope
	case "created", "archived":
		label := map[string]string{"self": "自聊", "solo": "单人群", "shared": "多人群"}[n.kind]
		if n.kind != "self" && n.name != "" {
			name := strings.Map(func(c rune) rune {
				if unicode.IsPrint(c) {
					return c
				}
				return ' '
			}, n.name)
			label += " · " + short(strings.Join(strings.Fields(name), " "), 80)
		}
		body = "新建工作区"
		if n.event == "archived" {
			body = "工作区已归档"
			reason := map[string]string{"chat deleted": "聊天已删除", "group deleted": "群组已删除", "left group": "已退群", "membership lost": "已不在群内"}[n.detail]
			if reason != "" {
				body += "（" + reason + "）"
			}
		}
		body += "\n" + label + " · " + n.scope
	}
	return replyPrefix + body + "\n" + time.Unix(n.ts, 0).Format("2006-01-02 15:04 MST")
}

func (m *mailbox) queueServerNotice(account types.JID, event, detail string) error {
	if account.Server != types.DefaultUserServer || account.User == "" {
		return errors.New("missing linked account")
	}
	_, err := m.db.Exec("INSERT OR REPLACE INTO server_notices(account,event,detail) VALUES(?,?,?)", account.String(), event, detail)
	if err == nil {
		signalQueue(m.wake)
	}
	return err
}

// The sender calls this only while connected, once per cycle. Retrying with
// the same WhatsApp message ID avoids duplicates after a lost acknowledgement.
func (m *mailbox) flushServerNotice(ctx context.Context, owner types.JID, send func(context.Context, types.JID, string, string) bool) error {
	if owner.Server != types.DefaultUserServer || owner.User == "" || ctx.Err() != nil {
		return ctx.Err()
	}
	var n serverNotice
	var id string
	var seq int64
	var attempts int
	err := m.db.QueryRow(`SELECT seq,mid,event,detail,scope,kind,name,ts,attempts FROM server_notices
 WHERE account=? AND due<=unixepoch() ORDER BY seq LIMIT 1`, owner.String()).Scan(&seq, &id, &n.event, &n.detail, &n.scope, &n.kind, &n.name, &n.ts, &attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if send(ctx, owner, whatsmeow.WebMessageIDPrefix+id, n.text()) {
		_, err = m.db.Exec("DELETE FROM server_notices WHERE seq=?", seq)
		m.lastOK.Store(time.Now().Unix())
	} else {
		_, err = m.db.Exec("UPDATE server_notices SET attempts=attempts+1,due=unixepoch()+? WHERE seq=?", min(300, 5<<min(6, attempts)), seq)
	}
	return err
}

func (b *bridge) sendServerNotice(ctx context.Context, owner types.JID, id, text string) bool {
	if ctx.Err() != nil || !b.client.IsLoggedIn() || !b.client.IsConnected() || owner.Server != types.DefaultUserServer || owner.User == "" || owner != b.owner().account {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	_, err := b.client.SendMessage(ctx, owner, &waE2E.Message{Conversation: &text}, whatsmeow.SendRequestExtra{ID: id})
	return err == nil
}
