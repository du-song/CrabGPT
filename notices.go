package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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
DROP TRIGGER IF EXISTS notify_archived;
CREATE TRIGGER IF NOT EXISTS notify_purged AFTER DELETE ON workspaces WHEN OLD.status='Archived'
BEGIN
 INSERT INTO server_notices(account,event,scope) VALUES(OLD.account,'purged',OLD.scope);
END;`

type serverNotice struct {
	event, detail, scope, kind, name string
}

func cleanGroupName(s string) string {
	s = strings.Map(func(c rune) rune {
		if unicode.IsPrint(c) {
			return c
		}
		return ' '
	}, s)
	return short(strings.Join(strings.Fields(s), " "), 80)
}

func archiveTitle(reason, name string, self bool) string {
	if self {
		return "Message yourself was deleted."
	}
	group := "the group"
	if name = cleanGroupName(name); name != "" {
		group = "“" + name + "”"
	}
	switch reason {
	case "left group":
		return "You left " + group + "."
	case "membership lost":
		return "You’re no longer a member of " + group + "."
	case "group deleted":
		if name != "" {
			return group + " was deleted."
		}
		return "The group was deleted."
	default:
		return "Chat deleted for " + group + "."
	}
}

// Snapshot the affected workspaces before the update. One departure can
// archive both private and shared histories, including past activations.
func queueArchiveNotice(tx *sql.Tx, j job, reason string) error {
	rows, err := tx.Query(`SELECT scope,name,room,(SELECT count(*) FROM transcript t WHERE t.scope=w.scope)
 FROM workspaces w WHERE account=? AND dest=? AND generation=? AND status!='Archived'
 ORDER BY status='Active' DESC,changed DESC`, j.account.String(), j.to.String(), j.generation)
	if err != nil {
		return err
	}
	defer rows.Close()
	var name, scope string
	var solo, shared, turns int
	for rows.Next() {
		var title string
		var room int64
		var count int
		if err = rows.Scan(&scope, &title, &room, &count); err != nil {
			return err
		}
		if name == "" {
			name = title
		}
		if room > 0 {
			shared++
		} else {
			solo++
		}
		turns += count
	}
	if err = rows.Err(); err != nil {
		return err
	}
	total := solo + shared
	if total == 0 {
		return nil
	}
	workspaces := "1 workspace"
	if total == 1 {
		if !j.selfChat() {
			if solo == 1 {
				workspaces = "1 solo workspace"
			} else {
				workspaces = "1 shared workspace"
			}
		}
	} else if solo == 0 {
		workspaces = fmt.Sprintf("%d shared workspaces", shared)
	} else {
		workspaces = fmt.Sprintf("%d workspaces (%d solo, %d shared)", total, solo, shared)
	}
	unit := "turns"
	if turns == 1 {
		unit = "turn"
	}
	body := fmt.Sprintf("%s\nArchived %s · %d saved %s.", archiveTitle(reason, name, j.selfChat()), workspaces, turns, unit)
	if total == 1 {
		body += "\n" + scope
	}
	_, err = tx.Exec("INSERT INTO server_notices(account,event,detail) VALUES(?,'archived',?)", j.account.String(), body)
	return err
}

func (n serverNotice) text() string {
	var body string
	switch n.event {
	case "started":
		body = "CrabGPT started. WhatsApp is connected."
	case "health":
		body = n.detail
	case "purged":
		body = "Workspace permanently deleted · " + n.scope
	case "archived":
		body = n.detail
		if n.scope != "" {
			// An older version may still have a per-workspace notice waiting for delivery.
			body = archiveTitle(n.detail, n.name, n.kind == "self") + "\nWorkspace archived · " + n.scope
		}
	case "created":
		label := map[string]string{"self": "Message yourself", "solo": "Solo group", "shared": "Shared group"}[n.kind]
		if name := cleanGroupName(n.name); n.kind != "self" && name != "" {
			label += " · " + name
		}
		body = "Workspace created\n" + label + " · " + n.scope
	}
	return replyPrefix + body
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
	err := m.db.QueryRow(`SELECT seq,mid,event,detail,scope,kind,name,attempts FROM server_notices
 WHERE account=? AND due<=unixepoch() ORDER BY seq LIMIT 1`, owner.String()).Scan(&seq, &id, &n.event, &n.detail, &n.scope, &n.kind, &n.name, &attempts)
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
