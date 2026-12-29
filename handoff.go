package main

import (
	"context"
	"log"
	"os"
	"strings"
	"time"
)

// A deliberate upgrade may request one handoff of the already selected thread.
// Ordinary starts, crashes, and login continue to default to ordinary chat.
func takeHandoff(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	if os.Remove(path) != nil {
		return ""
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 64 || time.Since(info.ModTime()) > time.Minute {
		return ""
	}
	data := make([]byte, info.Size())
	if _, err = f.Read(data); err != nil {
		return ""
	}
	id := strings.TrimSpace(string(data))
	if !threadID.MatchString(id) {
		return ""
	}
	return id
}

func (b *bridge) restoreAfterUpdate(ctx context.Context, s *sessions, id string) {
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
		b.mu.Lock()
		group := b.group
		b.mu.Unlock()
		if group.IsEmpty() || !b.client.IsLoggedIn() {
			continue
		}
		j := job{account: b.client.Store.GetJID().ToNonAD(), to: group}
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
