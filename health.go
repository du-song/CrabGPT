package main

import (
	"context"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"go.mau.fi/whatsmeow/types"
)

func (b *bridge) owner() job {
	return job{account: b.client.Store.GetJID().ToNonAD()}
}

func (b *bridge) activeGroups(includeShared bool) []job {
	owner := b.owner()
	rows, err := b.mail.db.Query("SELECT dest,CASE WHEN mode='on' THEN epoch ELSE 0 END FROM rooms WHERE account=? AND (mode='private' OR (? AND mode='on')) AND epoch>0", owner.account.String(), includeShared)
	if err != nil {
		b.mail.problem(err)
		return nil
	}
	defer rows.Close()
	var groups []job
	for rows.Next() {
		var dest string
		var room int64
		if err = rows.Scan(&dest, &room); err != nil {
			b.mail.problem(err)
			return nil
		}
		if id, err := types.ParseJID(dest); err == nil && id.Server == types.GroupServer && id.User != "" {
			groups = append(groups, job{account: owner.account, to: id, room: room})
		}
	}
	if err = rows.Err(); err != nil {
		b.mail.problem(err)
		return nil
	}
	return groups
}
func loginHealth(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	cli, err := tool("codex")
	if err != nil {
		return "CLI unavailable"
	}
	err = exec.CommandContext(ctx, cli, "login", "status").Run()
	if err != nil {
		return "couldn’t confirm sign-in"
	}
	return "signed in"
}
func (b *bridge) health(ctx context.Context, j job) string {
	m := b.mail
	b.mu.Lock()
	status := b.state.Status
	b.mu.Unlock()
	tasks := "unavailable"
	if b.tasks != nil {
		b.tasks.mu.Lock()
		tasks = fmt.Sprint(len(b.tasks.book.Tasks))
		b.tasks.mu.Unlock()
	}
	lines := []string{
		fmt.Sprintf("Bridge %s · up %s", status, time.Since(m.started).Round(time.Second)),
		fmt.Sprintf("Host · %s/%s · %s", runtime.GOOS, runtime.GOARCH, localZone()),
		"Model access · " + loginHealth(ctx),
		fmt.Sprintf("Jobs · %d active or queued · %s scheduled", m.count("work", "finished=0 AND NOT (account=? AND dest=? AND mid=?)", j.account.String(), j.to.String(), j.id), tasks),
		fmt.Sprintf("Delivery · %d waiting to process · %d waiting to send · %d retrying", m.count("inbox", "status='queued'"), m.count("outgoing", "1=1"), m.count("outgoing", "attempts>0")),
	}
	if last := m.lastOK.Load(); last > 0 {
		lines = append(lines, "Last delivered · "+time.Since(time.Unix(last, 0)).Round(time.Second).String()+" ago")
	}
	if last := m.lastError.Load(); last > 0 {
		lines = append(lines, "Last queue error · "+time.Since(time.Unix(last, 0)).Round(time.Second).String()+" ago")
	}
	return strings.Join(append(lines, releaseStatus(".")), "\n")
}

func (b *bridge) monitor(ctx context.Context) {
	m := b.mail
	beat := time.NewTicker(30 * time.Second)
	defer beat.Stop()
	var down, check, cleanup time.Time
	var previous string
	var last int64
	_ = m.db.QueryRow("SELECT value FROM service WHERE key='heartbeat'").Scan(&last)
	if last > 0 && time.Since(time.Unix(last, 0)) > 2*time.Minute {
		down = time.Unix(last, 0)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-beat.C:
		}
		now := time.Now()
		if now.Sub(cleanup) > 10*time.Minute {
			cleanup = now
			m.cleanup(now)
		}
		if !b.client.IsConnected() || !b.client.IsLoggedIn() {
			if down.IsZero() {
				down = now
			}
			continue
		}
		_, err := m.db.Exec("INSERT OR REPLACE INTO service VALUES('heartbeat',?)", now.Unix())
		m.problem(err)
		// Never guess which project should receive host-wide alerts.
		groups := b.activeGroups(false)
		if len(groups) != 1 {
			down = time.Time{}
			continue
		}
		owner := groups[0]
		if !down.IsZero() {
			if now.Sub(down) > 2*time.Minute {
				owner.topic = -1
				m.problem(m.deliver(owner, say("Bridge back online after "+now.Sub(down).Round(time.Minute).String()+". I’m checking pending deliveries."), 0))
			}
			down = time.Time{}
		}
		if now.Sub(check) < 10*time.Minute {
			continue
		}
		check = now
		var issues []string
		if auth := loginHealth(ctx); auth != "signed in" {
			issues = append(issues, auth)
		}
		if b.tasks == nil {
			issues = append(issues, "scheduling unavailable")
		}
		if m.count("outgoing", "attempts>=4") > 0 {
			issues = append(issues, "deliveries delayed")
		}
		if t := m.lastError.Load(); t != 0 && now.Unix()-t < 600 {
			issues = append(issues, "local queue errors")
		}
		issue := strings.Join(issues, ", ")
		if issue != previous {
			owner.topic = -1
			notice := "Bridge checks recovered."
			if issue != "" {
				notice = "⚠️ Bridge health · " + issue + ". Say “bridge health” for details."
			}
			m.problem(m.deliver(owner, say(notice), 0))
			previous = issue
		}
	}
}

func activityRequest(j job) bool {
	if !j.plain() || j.quote != "" || j.room != 0 {
		return false
	}
	key := strings.ToLower(strings.TrimRight(strings.TrimSpace(j.prompt), ".!?"))
	switch strings.ReplaceAll(key, "’", "'") {
	case "what's running", "what is running", "what's running now", "crab status", "show activity":
		return true
	}
	return false
}

// This view stays local, even when all model slots are busy.
func (b *bridge) activity(j job, ui *sessions) string {
	lines := []string{"CrabGPT · activity"}
	if ui.current.ID != "" && ui.recipient.account == j.account && ui.recipient.to == j.to {
		state := ui.current.state()
		if ui.watching != "" && len(ui.current.Status.ActiveFlags) == 0 {
			state = "Watching for a result"
		}
		lines = append(lines, "Codex · "+ui.current.label()+" · "+state)
	} else {
		lines = append(lines, "Ordinary chat")
	}
	lines = append(lines, b.mail.jobsFor(j, 0, true))
	if s := b.tasks; s != nil {
		s.mu.Lock()
		n, paused := 0, 0
		var next scheduledTask
		for _, t := range s.book.Tasks {
			if !t.belongs(j) {
				continue
			}
			if t.Paused {
				paused++
				continue
			}
			n++
			if !t.Next.IsZero() && (next.Next.IsZero() || t.Next.Before(next.Next)) {
				next = t
			}
		}
		s.mu.Unlock()
		line := fmt.Sprintf("Scheduled · %d active · %d paused", n, paused)
		if !next.Next.IsZero() {
			line += fmt.Sprintf("\nNext · task #%d · %s", next.ID, next.Next.Local().Format("Mon Jan 2, 3:04 PM MST"))
		}
		lines = append(lines, line)
	}
	if until, err := flightUntil(b.mail.db, j.account); err == nil && until > time.Now().Unix() {
		lines = append(lines, "✈️ Text preferred until "+flightClock(until))
	}
	return strings.Join(lines, "\n")
}
