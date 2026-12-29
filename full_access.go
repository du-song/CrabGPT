package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"
	"time"
)

const (
	fullAsk     = "allow everything for "
	fullConfirm = "confirm full access "
)

// One pending task, in memory only. Never change the server's sandbox or
// approval policy to satisfy a request for Full Access.
type fullRequest struct {
	threadID, cwd, text, code string
	expires                   time.Time
}

func (j job) fullControl() bool {
	key := strings.ToLower(j.prompt)
	return key == "allow everything" || strings.HasPrefix(key, fullAsk) ||
		key == "confirm full access" || strings.HasPrefix(key, fullConfirm)
}

// Check the actual session settings both before displaying the warning and
// immediately before submission. Do not start, resume from disk or reconfigure
// a privileged session when the selected thread is not already live.
func (s *sessions) fullReady(ctx context.Context) bool {
	if s.fresh != nil || s.watching != "" || s.current.ID == "" {
		return false
	}
	t, err := s.read(ctx, s.current.ID)
	if err != nil || t.Status.Type != "idle" || len(t.Status.ActiveFlags) > 0 || t.Cwd != s.current.Cwd || t.Ephemeral {
		return false
	}
	var r selectedThread
	if s.resume(ctx, &r) != nil {
		return false
	}
	return r.Thread.ID == t.ID && r.Thread.Cwd == t.Cwd && !r.Thread.Ephemeral && r.Thread.Status.Type == "idle" &&
		len(r.Thread.Status.ActiveFlags) == 0 && r.Sandbox.Type == "dangerFullAccess" && r.ApprovalPolicy == "never"
}

func (s *sessions) handleFull(ctx context.Context, j job) string {
	defer s.releaseIdle()
	pending := s.full
	s.full = nil
	if !j.plain() || j.quote != "" || j.quoted != "" || !j.fullControl() || len(j.prompt) > 16000 {
		return "Use a fresh, separate text message for Full Access."
	}
	if s.current.ID == "" || j.to != s.recipient.to || j.account != s.recipient.account {
		return "Select an existing session that already has Full Access on the bridge host."
	}
	key := strings.ToLower(j.prompt)
	const unavailable = "I couldn’t verify an idle session with Full Access already enabled on the bridge host. No task sent."
	if strings.HasPrefix(key, fullAsk) {
		task := strings.TrimSpace(j.prompt[len(fullAsk):])
		if task == "" {
			return "Include one task after “allow everything for”."
		}
		if !s.fullReady(ctx) {
			return unavailable
		}
		req := &fullRequest{threadID: s.current.ID, cwd: s.current.Cwd, text: task, code: rand.Text()[:8], expires: time.Now().Add(2 * time.Minute)}
		s.full = req
		return fmt.Sprintf("⚠️ Full Access · %s\nTask · %s\nThis can change files outside the project and use the network without asking. To run this task once, type “confirm full access %s” within two minutes. Any other group message cancels.", s.current.label(), short(strings.Join(strings.Fields(task), " "), 240), req.code)
	}
	if key == "allow everything" {
		return "In an existing Full Access session, type “allow everything for” followed by one task. I’ll ask you to confirm it."
	}
	if pending == nil || !time.Now().Before(pending.expires) || pending.threadID != s.current.ID || pending.cwd != s.current.Cwd ||
		!strings.EqualFold(j.prompt, fullConfirm+pending.code) {
		return "No matching Full Access confirmation. No task sent."
	}
	if !s.fullReady(ctx) || !time.Now().Before(pending.expires) {
		return unavailable
	}
	// Send just the confirmed task. Never set privilege overrides or steer an
	// existing turn. A failed or ambiguous start consumes the confirmation.
	p := params{"threadId": pending.threadID, "input": []params{{"type": "text", "text": pending.text, "text_elements": []any{}}}}
	reply, err := s.startTask(ctx, j, p, "Full Access for one task")
	if err != nil {
		return "I couldn’t confirm the start. Check /status and /history before retrying."
	}
	return reply
}
