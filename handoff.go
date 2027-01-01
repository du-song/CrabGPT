package main

import (
	"context"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"go.mau.fi/whatsmeow/types"
)

// A deliberate upgrade may request one handoff of the already selected thread.
// Ordinary starts, crashes, and login continue to default to ordinary chat.
type handoff struct {
	id             string
	account, group types.JID
	generation     int64
}

func takeHandoff(path string) handoff {
	f, err := os.Open(path)
	if err != nil {
		return handoff{}
	}
	defer f.Close()
	if os.Remove(path) != nil {
		return handoff{}
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 512 || time.Since(info.ModTime()) > time.Minute {
		return handoff{}
	}
	data := make([]byte, info.Size())
	if _, err = f.Read(data); err != nil {
		return handoff{}
	}
	fields := strings.Fields(string(data))
	if (len(fields) != 3 && len(fields) != 4) || !threadID.MatchString(fields[0]) {
		return handoff{}
	}
	account, a := types.ParseJID(fields[1])
	group, g := types.ParseJID(fields[2])
	if a != nil || g != nil || account.IsEmpty() || !(job{account: account, to: group}).chatTarget() {
		return handoff{}
	}
	var generation int64
	if len(fields) == 4 {
		generation, err = strconv.ParseInt(fields[3], 10, 64)
		if err != nil || generation < 0 {
			return handoff{}
		}
	}
	return handoff{fields[0], account, group, generation}
}

func (b *bridge) restoreAfterUpdate(ctx context.Context, s *sessions, saved handoff) {
	id := saved.id
	if id == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		select {
		case <-ctx.Done():
			log.Print("Update handoff expired. Ordinary chat active.")
			return
		case <-time.After(300 * time.Millisecond):
		}
		if !b.client.IsLoggedIn() {
			continue
		}
		j := job{account: saved.account, to: saved.group, generation: saved.generation}
		if !b.allowed(ctx, j) {
			return
		}
		var result struct{ Data []thread }
		if err := s.api.call(ctx, "thread/list", params{"includedThreadIds": []string{id}, "currentAccountOnly": true, "useStateDbOnly": true, "limit": 1}, &result); err != nil || len(result.Data) != 1 || result.Data[0].ID != id {
			log.Print("Could not confirm previous session. Ordinary chat active.")
			return
		}
		s.selectThread(result.Data[0], j, false)
		s.observe = true // A database-only listing may omit the live status.
		b.notifySession(ctx, s)
		log.Print("Restored selected session after update")
		return
	}
}
