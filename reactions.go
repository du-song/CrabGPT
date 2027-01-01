package main

import (
	"context"
	"database/sql"
	"errors"
	"go.mau.fi/whatsmeow/types"
	"strings"
	"time"
)

// Keep just the most recent state per input. Finishing a fast request can
// supersede its progress reaction before a network round trip is necessary.
func (m *mailbox) reaction(j job, emoji string) {
	if j.id == "" || !j.chatTarget() || emoji == "" || emoji == "-" {
		return
	}
	_, err := m.db.Exec(`INSERT OR REPLACE INTO reactions(account,dest,target,emoji,ts,room,sender)
		SELECT ?1,?2,?3,?4,?5,?6,?7 WHERE NOT EXISTS
		(SELECT 1 FROM rooms WHERE account=?1 AND dest=?2 AND (generation!=?8 OR (mode='off' AND epoch=0)))`,
		j.account.String(), j.to.String(), j.id, emoji, time.Now().Unix(), j.room, j.sender.String(), j.generation)
	m.problem(err)
}
func completion(r result) string {
	if r.reaction != "" {
		return r.reaction
	}
	for _, p := range []string{"I couldn’t", "I couldn't", "Couldn’t", "Task failed", "JavaScript stopped", "Code stopped", "The model request didn’t", "Timed out", "This session’s permissions", "I can’t", "The file could not"} {
		if strings.HasPrefix(r.text, p) {
			return "⚠️"
		}
	}
	if strings.HasPrefix(r.text, "Stopped ·") {
		return "🛑"
	}
	return "✅"
}
func (m *mailbox) reactOnce(ctx context.Context, send func(context.Context, job, string) bool) error {
	var group, account, emoji string
	var seq int64
	var j job
	now := time.Now().Unix()
	var sender string
	err := m.db.QueryRow(`SELECT r.seq,r.account,r.dest,r.target,r.emoji,r.room,r.sender,coalesce(g.generation,0) FROM reactions r
	LEFT JOIN rooms g ON g.account=r.account AND g.dest=r.dest
	WHERE r.due<=? AND ((r.room=0 AND COALESCE(g.mode,'private')='private') OR (r.room=g.epoch AND g.mode='on'))
	ORDER BY r.seq LIMIT 1`, now).Scan(&seq, &account, &group, &j.id, &emoji, &j.room, &sender, &j.generation)
	if err == nil && j.room > 0 {
		j.sender, err = types.ParseJID(sender)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if j.account, err = types.ParseJID(account); err != nil {
		return err
	}
	if j.to, err = types.ParseJID(group); err != nil {
		return err
	}
	if send(ctx, j, emoji) {
		_, err = m.db.Exec("DELETE FROM reactions WHERE seq=?", seq)
	} else {
		_, err = m.db.Exec("UPDATE reactions SET due=?,attempts=attempts+1 WHERE seq=?", now+30, seq)
	}
	return err
}
func (b *bridge) reactionLoop(ctx context.Context) {
	timer := time.NewTicker(650 * time.Millisecond)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if !b.client.IsConnected() || !b.client.IsLoggedIn() {
			continue
		}
		b.mail.problem(b.mail.reactOnce(ctx, func(ctx context.Context, j job, emoji string) bool {
			if !j.chatTarget() || !b.allowed(ctx, j) {
				return false
			}
			ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
			defer cancel()
			msg := b.client.BuildReaction(j.to, j.sender, j.id, emoji)
			_, err := b.client.SendMessage(ctx, j.to, msg)
			return err == nil
		}))
	}
}
