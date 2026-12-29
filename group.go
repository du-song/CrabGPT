package main

import (
	"context"
	"log"
	"os"
	"strings"
	"time"

	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/types"
)

func own(j, phone, lid types.JID) bool {
	return j.User != "" && (j.ToNonAD() == phone.ToNonAD() || j.ToNonAD() == lid.ToNonAD())
}

func privateGroup(g *types.GroupInfo, target, phone, lid types.JID) bool {
	if g == nil || g.JID != target || target.Server != types.GroupServer || target.User == "" ||
		g.IsParent || !g.LinkedParentJID.IsEmpty() || g.Suspended || g.ParticipantCount > 1 || len(g.Participants) != 1 {
		return false
	}
	return own(g.Participants[0].JID, phone, lid)
}

func (b *bridge) alone(ctx context.Context, id types.JID) bool {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	g, err := b.client.GetGroupInfo(ctx, id)
	return err == nil && privateGroup(g, id, b.client.Store.GetJID(), b.client.Store.GetLID())
}

func (b *bridge) allowed(ctx context.Context, j job) bool {
	if j.account != b.client.Store.GetJID().ToNonAD() || !b.client.IsLoggedIn() {
		return false
	}
	if !b.mail.current(j) {
		return false
	}
	if j.room != 0 {
		return j.to.Server == types.GroupServer && j.to.User != ""
	}
	if j.to == j.account {
		return true
	}
	b.mu.Lock()
	target := b.group
	b.mu.Unlock()
	return j.to == target && target.Server == types.GroupServer && b.alone(ctx, target) && b.mail.current(j)
}

// Bind by name only on explicit setup. Future connections use the saved ID,
// even if another group with the same name appears.
func (b *bridge) setupGroup() {
	b.setupMu.Lock()
	defer b.setupMu.Unlock()
	ctx, cancel := context.WithTimeout(b.ctx, 50*time.Second)
	defer cancel()
	saved, err := os.ReadFile(".state/group-id")
	var id types.JID
	enroll := os.IsNotExist(err)
	if enroll {
		requested, err := os.ReadFile(".state/group-request")
		if err != nil || strings.TrimSpace(string(requested)) == "" {
			return
		}
		groups, err := b.client.GetJoinedGroups(ctx)
		if err != nil {
			log.Print("Group lookup failed")
			return
		}
		for _, g := range groups {
			if !strings.EqualFold(strings.TrimSpace(g.Name), strings.TrimSpace(string(requested))) {
				continue
			}
			if !id.IsEmpty() {
				log.Print("More than one matching group")
				return
			}
			id = g.JID
		}
		if id.IsEmpty() {
			log.Print("No matching group")
			return
		}
	} else {
		if err != nil {
			return
		}
		id, err = types.ParseJID(strings.TrimSpace(string(saved)))
		if err != nil || id.Server != types.GroupServer {
			return
		}
	}
	if !b.alone(ctx, id) {
		log.Print("Group paused. Could not confirm sole membership")
		return
	}
	if enroll {
		if os.WriteFile(".state/group-id", []byte(id.String()), 0600) != nil {
			log.Print("Could not save group")
			return
		}
		os.Remove(".state/group-request")
	}
	b.mu.Lock()
	b.group = id
	b.mu.Unlock()
	log.Print("Private group verified and enabled")
	settings, err := b.client.Store.ChatSettings.GetChatSettings(ctx, id)
	if err == nil && settings.Pinned {
		log.Print("Group pin verified")
		return
	}
	if !enroll {
		return
	}
	if err = b.client.SendAppState(ctx, appstate.BuildPin(id, true)); err != nil {
		log.Printf("Group pin failed (%T)", err)
		return
	}
	for range 20 {
		time.Sleep(300 * time.Millisecond)
		settings, err = b.client.Store.ChatSettings.GetChatSettings(ctx, id)
		if err == nil && settings.Pinned {
			log.Print("Group pin verified")
			return
		}
	}
	log.Print("Pin sent, sync not yet confirmed")
}
