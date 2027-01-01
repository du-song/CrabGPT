package main

import (
	"context"
	"errors"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

func own(j, phone, lid types.JID) bool {
	return j.User != "" && (j.ToNonAD() == phone.ToNonAD() || j.ToNonAD() == lid.ToNonAD())
}

// Self messages are normalized to the linked phone JID at ingress. Never
// treat a different one-to-one conversation as a private assistant chat.
func (j job) selfChat() bool {
	return j.account.User != "" && j.account.Server == types.DefaultUserServer && j.to == j.account
}

func (j job) sameWorkspace(other job) bool {
	return j.to == other.to && j.account == other.account && j.room == other.room && j.generation == other.generation
}

func (j job) chatTarget() bool {
	return j.to.Server == types.GroupServer && j.to.User != "" || j.room == 0 && j.selfChat()
}

func privateGroup(g *types.GroupInfo, target, phone, lid types.JID) bool {
	if g == nil || g.JID != target || target.Server != types.GroupServer || target.User == "" ||
		g.IsParent || !g.LinkedParentJID.IsEmpty() || g.Suspended || g.ParticipantCount > 1 || len(g.Participants) != 1 {
		return false
	}
	return own(g.Participants[0].JID, phone, lid)
}

// Only a fresh, complete membership response can enable solo tools.
// Only definitive membership errors can retire a chat. Transient failures leave it untouched.
func (b *bridge) groupMode(ctx context.Context, j *job, epoch int64) string {
	id := j.to
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	g, err := b.groupInfo(ctx, id)
	if errors.Is(err, whatsmeow.ErrNotInGroup) || errors.Is(err, whatsmeow.ErrGroupNotFound) {
		if epoch > 0 && j.account == b.client.Store.GetJID().ToNonAD() {
			b.retireChat(id, time.Now(), epoch, "membership lost")
		}
		return ""
	}
	if err != nil || g == nil || g.JID != id || g.Suspended || g.IsParent || !g.LinkedParentJID.IsEmpty() {
		return ""
	}
	j.chatName = g.Name
	if privateGroup(g, id, b.client.Store.GetJID(), b.client.Store.GetLID()) {
		return "private"
	}
	if len(g.Participants) > 1 || g.ParticipantCount > 1 {
		return "on"
	}
	return ""
}

func (b *bridge) activeGroup(j job, stamp int64, cmd string) (roomState, bool) {
	if cmd == "off" {
		b.mail.problem(b.mail.changeRoom(j, cmd, stamp, 0))
		return roomState{}, false
	}
	state, err := readRoom(b.mail.db, j.account, j.to)
	if err != nil {
		b.mail.problem(err)
		return roomState{}, false
	}
	if stamp < state.since || (cmd == "" && (state.epoch == 0 || state.mode == "off")) {
		return roomState{}, false
	}
	mode := b.groupMode(b.ctx, &j, state.epoch)
	if mode == "" || j.account != b.client.Store.GetJID().ToNonAD() {
		return roomState{}, false
	}
	if j.chatName != "" && state.epoch > 0 {
		_, e := b.mail.db.Exec("UPDATE workspaces SET name=? WHERE account=? AND dest=? AND generation=? AND name!=?", j.chatName, j.account.String(), j.to.String(), state.generation, j.chatName)
		b.mail.problem(e)
	}
	if cmd == "on" {
		b.mail.problem(b.mail.changeRoom(j, mode, stamp, 0))
		return roomState{}, false
	}
	if state.mode != mode {
		// Reserve the incoming message ID for its actual question.
		j.id = "membership:" + j.id
		if err = b.mail.changeRoom(j, mode, stamp, state.epoch); err == nil {
			state, err = readRoom(b.mail.db, j.account, j.to)
		}
		if err != nil {
			b.mail.problem(err)
			return roomState{}, false
		}
	}
	return state, state.mode == mode && stamp >= state.since
}

func (b *bridge) allowed(ctx context.Context, j job) bool {
	if j.account != b.client.Store.GetJID().ToNonAD() || !b.client.IsLoggedIn() {
		return false
	}
	if !b.mail.current(j) {
		return false
	}
	if j.selfChat() {
		// current checked the activation or its one off acknowledgement.
		return true
	}
	if j.room != 0 {
		return j.chatTarget()
	}
	state, err := readRoom(b.mail.db, j.account, j.to)
	return err == nil && state.epoch > 0 && j.to.Server == types.GroupServer &&
		b.groupMode(ctx, &j, state.epoch) == "private" && b.mail.current(j)
}
