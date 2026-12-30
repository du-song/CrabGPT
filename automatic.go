package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"go.mau.fi/whatsmeow/types"
)

// Only deterministic, local actions and ordered coding-session commands
// belong on the inbox loop. Even deciding what a request means may need a model.
func automaticRequest(j job, coding bool) bool {
	if j.reset || j.reviewControl() {
		return false
	}
	if j.to.Server != types.GroupServer {
		return true
	}
	cmd, _ := bridgeCommand(j)
	if cmd == "" && coding {
		return parseWeb(j.prompt).mode != "" && j.voice == nil
	}
	if !j.plain() {
		return true
	}
	if cmd == "" {
		word, _ := splitFirst(j.prompt)
		switch strings.ToLower(word) {
		case "/chat", "/use", "/new", "/sessions", "/help", "/status", "/history", "/stop":
			return false
		}
		if _, ok := scheduleIntent(j.prompt, time.Now()); ok {
			return false
		}
		if in, ok := directIntent(j.prompt); ok {
			cmd, _ = in.command(j)
		}
	}
	switch cmd {
	case "/tasks", "/remember", "/memory", "/forget", "/reset", "/close", "/help", "/research":
		return false
	}
	return true
}

func healthRequest(j job) bool {
	return j.literal("bridge health") || j.literal("check bridge health") || j.literal("/health")
}

// A worker owns its snapshot. Mutations based on model output return to the
// inbox owner so cancellation and subsequent resets take precedence.
type changes struct {
	entry    *exchange
	problem  func(error)
	apply    func(*desk) result
	turn     *turn
	model    bool
	progress func(string)
}

func (d *desk) change(f func(*desk) result) result {
	if d.pending == nil {
		return f(d)
	}
	d.pending.apply = f
	return result{}
}

type automaticJob struct {
	beforeAnswer, beforeDoc string
	beforeID                int
	id                      int64
	j                       job
	live                    *desk
	view                    desk
	coding                  bool
	ctx                     context.Context
	cancel                  context.CancelFunc
	start                   time.Time
	reply                   result
}
type automaticPool struct {
	m      *mailbox
	active int
	queue  []*automaticJob
	done   chan *automaticJob
	run    func(context.Context, job, *desk, bool) (result, error)
}

func (b *bridge) runAutomatic(ctx context.Context, j job, d *desk, coding bool) (result, error) {
	if j.room > 0 {
		return b.runGroup(ctx, j, d)
	}
	if healthRequest(j) {
		return say(b.health(ctx, j)), nil
	}
	api := &appServer{}
	defer api.close()
	ui := &sessions{api: api}
	if coding {
		// Explicit bridge tools stay isolated from the real coding session.
		ui.current.ID = "standalone"
		ui.recipient = j
	}
	return b.process(ctx, j, d, ui)
}

// Empty prompts are a marker for ordinary requests. The inbox already
// holds the original message. Never replay these as standalone jobs.
func (p *automaticPool) enqueue(ctx context.Context, j job, d *desk, coding bool) error {
	p.queue = slices.DeleteFunc(p.queue, func(a *automaticJob) bool {
		if a.ctx.Err() == nil {
			return false
		}
		p.release(a)
		return true
	})
	if len(p.queue) >= 32 {
		return errors.New("automatic queue full")
	}
	now := time.Now()
	row, err := p.m.db.Exec("INSERT INTO work(account,dest,topic,model,mid,prompt,stage,ts) VALUES(?,?,?,?,?,'','waiting',?)", j.account.String(), j.to.String(), j.topic, d.prefs.Model, j.id, now.Unix())
	if err != nil {
		return err
	}
	id, err := row.LastInsertId()
	if err != nil {
		return err
	}
	d.last = now
	child, cancel := context.WithCancel(ctx)
	a := &automaticJob{id: id, j: j, live: d, view: *d, coding: coding, ctx: child, cancel: cancel, start: now}
	a.beforeAnswer, a.beforeDoc, a.beforeID = d.lastAnswer, d.document, d.activeID
	a.view.history = slices.Clone(d.history)
	a.view.models = slices.Clone(d.models)
	a.view.prefs.Notes = slices.Clone(d.prefs.Notes)
	a.view.prefs.History = nil
	a.view.pending = &changes{problem: p.m.problem, progress: func(cmd string) {
		if child.Err() != nil {
			return
		}
		stage := "answering"
		switch cmd {
		case "/search", "/browse":
			stage = "searching"
		case "/image", "/edit":
			stage = "imaging"
		case "/read", "/download", "/files", "/file_search":
			stage = "reading files"
		case "/run":
			stage = "running code"
		case "/model", "/models":
			stage = "checking models"
		default:
			if formats[cmd] != "" {
				stage = "creating file"
				p.m.reaction(j, "📄")
			}
		}
		p.m.stage(id, stage)
	}}
	p.m.mu.Lock()
	if j.room > 0 && !p.m.current(j) {
		cancel()
		p.m.mu.Unlock()
		_, _ = p.m.db.Exec("UPDATE work SET stage='cancelled',finished=? WHERE id=?", now.Unix(), id)
		return context.Canceled
	}
	p.m.automatic[id] = cancel
	p.m.mu.Unlock()
	p.queue = append(p.queue, a)
	p.m.reaction(j, "⏳")
	p.launch()
	return nil
}

func (p *automaticPool) release(a *automaticJob) {
	a.cancel()
	p.m.mu.Lock()
	delete(p.m.automatic, a.id)
	p.m.mu.Unlock()
}

// Three general slots plus one reserved for short text questions. Local
// controls don't need a slot. No goroutine is started for waiting requests.
func (p *automaticPool) launch() {
	for p.active < 4 && len(p.queue) > 0 {
		seen := make(map[*desk]bool)
		i := slices.IndexFunc(p.queue, func(a *automaticJob) bool {
			if a.ctx.Err() != nil {
				return true
			}
			if a.live.archive != nil {
				if a.live.busy || seen[a.live] {
					return false
				}
				seen[a.live] = true
			}
			j := a.j
			return p.active < 3 || (j.plain() && len(j.prompt) <= 300 && !strings.HasPrefix(j.prompt, "/") && parseWeb(j.prompt).mode == "")
		})
		if i < 0 {
			return
		}
		a := p.queue[i]
		p.queue = slices.Delete(p.queue, i, i+1)
		if a.ctx.Err() != nil {
			p.release(a)
			continue
		}
		if d := a.live; d.archive != nil {
			d.busy = true
			if d.epoch != a.view.epoch {
				// A queued pre-reset message must not re-enter the new history.
				p.active++
				a.reply = say("Skipped an older request because the chat context changed.")
				p.done <- a
				continue
			}
			// Refresh after the preceding reply has committed, including its file selection.
			pending := a.view.pending
			a.view = *d
			a.beforeAnswer, a.beforeDoc, a.beforeID = d.lastAnswer, d.document, d.activeID
			a.view.history = slices.Clone(d.history)
			a.view.models = slices.Clone(d.models)
			a.view.prefs.Notes = slices.Clone(d.prefs.Notes)
			a.view.prefs.History = nil
			a.view.pending = pending
		}
		p.active++
		p.m.stage(a.id, "working")
		p.m.reaction(a.j, "⚙️")
		go func() {
			ctx, cancel := context.WithTimeout(a.ctx, 12*time.Minute)
			defer cancel()
			r, err := p.run(ctx, a.j, &a.view, a.coding)
			if err != nil {
				r = errorReply(a.j)
				r.reaction = "⚠️"
			}
			if ctx.Err() == context.DeadlineExceeded {
				a.view.pending.apply = nil
				r = say("Timed out. Try a narrower request.")
			}
			if ctx.Err() == nil {
				r = a.view.retain(r)
				if e := a.view.pending.entry; e != nil && a.view.pending.apply == nil {
					if e.output == 0 && (len(r.file.data) > 0 || len(r.picture) > 0) && (!r.resend || a.view.activeID != a.beforeID) {
						e.output = a.view.activeID
					}
					e.complete(r)
					r.entry = e
				}
			}
			a.reply = r
			// The channel holds all four completions, even on shutdown.
			p.done <- a
		}()
	}
}

func (p *automaticPool) finish(a *automaticJob) {
	p.active--
	a.live.busy = false
	defer p.launch()
	defer p.release(a)
	if a.ctx.Err() != nil {
		p.m.reaction(a.j, "🛑")
		return
	}
	d, v, r := a.live, &a.view, a.reply
	delta := v.pending
	if d.archive != nil && d.epoch != v.epoch {
		r = say("Skipped an older request because the chat context changed.")
	}
	if delta.apply != nil {
		if d.epoch != v.epoch || (delta.model && a.j.seq < d.selection) {
			r = say("Skipped an older request because the chat settings changed.")
		} else {
			r = delta.apply(d)
			if delta.model {
				d.selection = a.j.seq
			}
		}
	} else if d.epoch == v.epoch && completion(r) == "✅" {
		if t := delta.turn; t != nil && d.rememberOrdered(a.j.seq, t.Question, t.Answer) != nil {
			r.text += "\nCouldn’t save the new history."
		}
		// Merge only changed fields. A concurrent answer or status check
		// must never restore a stale attachment or hide a newer download.
		file := len(r.file.data) > 0 || len(r.picture) > 0
		changed := a.beforeID != v.activeID || a.beforeDoc != v.document
		if a.j.seq >= d.latest && (changed || delta.turn != nil || v.lastAnswer != a.beforeAnswer) {
			d.latest, d.lastAnswer = a.j.seq, v.lastAnswer
		}
		if a.j.seq >= d.attachmentSeq && changed {
			d.attachmentSeq, d.activeID, d.document = a.j.seq, v.activeID, v.document
		}
		if a.j.seq >= d.downloadSeq && file {
			d.downloadSeq, d.download = a.j.seq, v.download
		}
	}
	if a.j.room == 0 && time.Since(a.start) > 15*time.Second && r.text != "" && r.reaction != "-" {
		r.reaction = completion(r)
		label := fmt.Sprintf("Job #%d", a.id)
		if a.j.topic > 0 {
			label += fmt.Sprintf(" · thread #%d", a.j.topic)
		}
		r.text = label + "\n" + r.text
	}
	if err := p.m.deliver(a.j, r, a.id); err != nil && !errors.Is(err, context.Canceled) {
		p.m.problem(err)
		_, _ = p.m.db.Exec("UPDATE work SET stage='interrupted',finished=? WHERE id=?", time.Now().Unix(), a.id)
		_, _ = p.m.db.Exec("UPDATE inbox SET status='interrupted' WHERE seq=?", a.j.seq)
	}
}
