package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"go.mau.fi/whatsmeow/types"
)

var backgroundStart = regexp.MustCompile(`(?is)^(?:(?:please )?(?:run (?:this )?in (?:the )?background|in (?:the )?background|background job)|/background)[:, ]+(.+)$`)
var backgroundEnd = regexp.MustCompile(`(?is)^(.+?) in (?:the )?background[.!]?$`)
var jobControl = regexp.MustCompile(`(?i)^(cancel job|stop job|job status|/canceljob) #?([1-9][0-9]*)[.!]?$`)

func (m *mailbox) jobCommand(j job, model string) (string, bool) {
	if !j.plain() || j.fullControl() {
		return "", false
	}
	key := strings.ToLower(strings.TrimRight(j.prompt, ".!?"))
	switch key {
	case "my jobs", "show jobs", "show my jobs", "list jobs", "job status", "show background jobs", "/jobs":
		return m.jobList(j, 0), true
	}
	if match := jobControl.FindStringSubmatch(j.prompt); match != nil {
		n, _ := strconv.ParseInt(match[2], 10, 64)
		if strings.EqualFold(match[1], "job status") {
			return m.jobList(j, n), true
		}
		return m.cancelJob(j, n), true
	}
	if j.topic < 0 && j.room == 0 {
		return "", false
	}
	match := backgroundStart.FindStringSubmatch(j.prompt)
	if match == nil {
		match = backgroundEnd.FindStringSubmatch(j.prompt)
	}
	if match != nil {
		return m.submit(j, model, strings.TrimSpace(match[1])), true
	}
	return "", false
}
func (m *mailbox) submit(j job, model, prompt string) string {
	if j.room > 0 {
		j.topic = -j.room - 1
	}
	if !j.chatTarget() || strings.TrimSpace(prompt) == "" || len(prompt) > 16000 {
		return "Give me a standalone background request under 16 KB."
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.current(j) {
		return "Chat unavailable."
	}
	r, err := m.db.Exec("INSERT INTO work(account,dest,topic,model,mid,prompt,stage,ts,generation) VALUES(?,?,?,?,?,?,'queued',?,?)", j.account.String(), j.to.String(), j.topic, model, j.id, prompt, time.Now().Unix(), j.generation)
	if err != nil {
		m.problem(err)
		return "I couldn't queue that job. Check bridge health."
	}
	id, _ := r.LastInsertId()
	m.reaction(j, "⏳")
	return fmt.Sprintf("Queued job #%d. I’ll send the result here. Say “show jobs” or “cancel job %d”.", id, id)
}
func (m *mailbox) jobList(j job, id int64) string {
	return m.jobsFor(j, id, false)
}
func (m *mailbox) jobsFor(j job, id int64, activeOnly bool) string {
	rows, err := m.db.Query("SELECT id,stage,ts,finished FROM work WHERE account=? AND dest=? AND generation=? AND ((?=0 AND topic>=-1) OR topic=?) AND (?=0 OR id=?) AND (?=0 OR finished=0) ORDER BY finished=0 DESC,id DESC LIMIT 20", j.account.String(), j.to.String(), j.generation, j.room, -j.room-1, id, id, activeOnly)
	if err != nil {
		return "Couldn’t check jobs."
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var n, start, end int64
		var stage string
		if rows.Scan(&n, &stage, &start, &end) != nil {
			break
		}
		if end == 0 {
			end = time.Now().Unix()
		}
		lines = append(lines, fmt.Sprintf("#%d · %s · %s", n, stage, time.Duration(max(0, end-start))*time.Second))
	}
	if rows.Err() != nil {
		return "Couldn’t check jobs."
	}
	if len(lines) == 0 {
		if activeOnly {
			return "No active jobs."
		}
		return "No matching jobs in this chat."
	}
	return strings.Join(lines, "\n")
}
func (m *mailbox) cancelJob(j job, id int64) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	tx, err := m.db.Begin()
	if err != nil {
		return "Couldn’t cancel the job."
	}
	defer tx.Rollback()
	var auto bool
	err = tx.QueryRow("SELECT mid,prompt='' FROM work WHERE id=? AND account=? AND dest=? AND generation=? AND ((?=0 AND topic>=-1) OR topic=?) AND finished=0", id, j.account.String(), j.to.String(), j.generation, j.room, -j.room-1).Scan(&j.id, &auto)
	if errors.Is(err, sql.ErrNoRows) {
		return "That job is already finished or unavailable in this chat."
	}
	if err == nil {
		_, err = tx.Exec("UPDATE work SET stage='cancelled',prompt='',finished=? WHERE id=?", time.Now().Unix(), id)
	}
	if err == nil && auto {
		_, err = tx.Exec("UPDATE inbox SET body=NULL,display_name='',status='done' WHERE account=? AND dest=? AND mid=? AND status='running'", j.account.String(), j.to.String(), j.id)
	}
	if err != nil || tx.Commit() != nil {
		return "Couldn’t cancel the job."
	}
	if cancel := m.running[id]; cancel != nil {
		cancel()
	}
	if cancel := m.automatic[id]; cancel != nil {
		cancel()
	}
	if j.room > 0 {
		var sender string
		if m.db.QueryRow("SELECT sender FROM inbox WHERE account=? AND dest=? AND room=? AND mid=?", j.account.String(), j.to.String(), j.room, j.id).Scan(&sender) == nil {
			j.sender, _ = types.ParseJID(sender)
		}
	}
	m.reaction(j, "🛑")
	return fmt.Sprintf("Cancelled job #%d.", id)
}

type workItem struct {
	id            int64
	j             job
	model, prompt string
}

func (m *mailbox) startWork(ctx context.Context, owner job, run func(context.Context, workItem) result) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for len(m.running) < 3 && !m.draining.Load() && ctx.Err() == nil {
		w := workItem{j: job{account: owner.account, to: owner.to, room: owner.room, generation: owner.generation}}
		var sender string
		err := m.db.QueryRow(`SELECT w.id,w.topic,w.model,w.mid,w.prompt,COALESCE(i.sender,'')
        FROM work w LEFT JOIN inbox i ON i.account=w.account AND i.dest=w.dest AND i.mid=w.mid
        WHERE w.account=? AND w.dest=? AND w.generation=? AND ((?=0 AND w.topic>=-1) OR w.topic=?)
        AND w.stage='queued' AND w.retry<=? ORDER BY w.id LIMIT 1`, owner.account.String(), owner.to.String(), owner.generation, owner.room, -owner.room-1, time.Now().Unix()).Scan(&w.id, &w.j.topic, &w.model, &w.j.id, &w.prompt, &sender)
		if err == nil && owner.room > 0 {
			w.j.sender, err = types.ParseJID(sender)
		}
		if errors.Is(err, sql.ErrNoRows) {
			return
		}
		if err != nil {
			m.problem(err)
			return
		}
		if _, err = m.db.Exec("UPDATE work SET stage='starting' WHERE id=?", w.id); err != nil {
			m.problem(err)
			return
		}
		child, cancel := context.WithTimeout(ctx, 12*time.Minute)
		m.running[w.id] = cancel
		go func(w workItem) {
			defer func() { cancel(); m.mu.Lock(); delete(m.running, w.id); m.mu.Unlock() }()
			m.reaction(w.j, "⚙️")
			res := run(child, w)
			if ctx.Err() != nil {
				return
			}
			if child.Err() == context.DeadlineExceeded {
				res = say("Timed out. Try a narrower request.")
			}
			if child.Err() == context.Canceled {
				return
			}
			if res.retry {
				m.mu.Lock()
				row, e := m.db.Exec("UPDATE work SET stage='queued',retry=? WHERE id=? AND finished=0", time.Now().Unix()+30, w.id)
				if e == nil {
					if n, _ := row.RowsAffected(); n == 1 {
						m.reaction(w.j, "🔄")
					}
				} else {
					m.problem(e)
				}
				m.mu.Unlock()
				return
			}
			res.reaction = completion(res)
			res.text = fmt.Sprintf("Job #%d\n%s", w.id, res.text)
			err := m.deliver(w.j, res, w.id)
			if err != nil && !errors.Is(err, context.Canceled) {
				m.problem(err)
				_, _ = m.db.Exec("UPDATE work SET stage='queued' WHERE id=? AND finished=0", w.id)
			}
		}(w)
	}
}
func (m *mailbox) stage(id int64, stage string) {
	_, err := m.db.Exec("UPDATE work SET stage=? WHERE id=? AND finished=0", stage, id)
	m.problem(err)
}
func (b *bridge) workLoop(ctx context.Context) {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if !b.client.IsConnected() || !b.client.IsLoggedIn() {
			continue
		}
		for _, owner := range b.activeChats(true) {
			b.mail.startWork(ctx, owner, b.runWork)
		}
	}
}

// Use a separate, ephemeral, tool-limited request. A queued prompt cannot
// select sessions, run code, change settings, schedule tasks or update software.
func (b *bridge) runWork(ctx context.Context, w workItem) result {
	m := b.mail
	if !b.allowed(ctx, w.j) {
		return result{retry: true}
	}
	w.j.displayName = b.profileName(ctx, w.j, "")
	ctx = m.withReplySkill(ctx, w.j)
	d := loadDesk(m.folder, w.j)
	d.prefs = preferences{Model: w.model}
	d.history = nil
	d.lastAnswer = ""
	prompt := w.prompt
	m.stage(w.id, "planning")
	in := intent{Action: "chat"}
	command, arg := splitFirst(prompt)
	if strings.HasPrefix(command, "/") {
		in.Action = strings.TrimPrefix(strings.ToLower(command), "/")
		if in.Action != "search" && in.Action != "browse" {
			prompt = arg
		}
	} else {
		req := w.j
		req.prompt = prompt
		route, err := plan(ctx, d, req)
		if err == nil {
			in = route
		}
	}
	if ctx.Err() != nil {
		return result{}
	}
	var r result
	var err error
	if len(in.Files) > 0 {
		if in.Action != "read" && formats["/"+in.Action] == "" {
			return say("Name saved files in a reading or document request. Web jobs do not use private files.")
		}
		selected, msg := d.resolve("/read", in.Files, nil)
		if msg != "" {
			return say(msg)
		}
		photo, msg := d.activate(ctx, selected)
		if msg != "" {
			return say(msg)
		}
		if photo != nil {
			return say("For a photo, reply to it in ordinary chat.")
		}
	}
	switch in.Action {
	case "research":
		m.reaction(w.j, "🔎")
		m.stage(w.id, "researching")
		r = researchReport(ctx, b.allowed, w.j, w.model, prompt)
		if r.text == "" && len(r.file.data) == 0 {
			return result{retry: true}
		}
	case "chat", "read", "image", "search", "browse":
		m.stage(w.id, "answering")
		if in.Action == "read" && d.document == "" {
			return say("Name the saved file or include its number in the background request.")
		}
		if in.Action == "search" && parseWeb(prompt).mode == "" {
			prompt = "/search " + prompt
		}
		if in.Action == "image" {
			prompt = "/image " + prompt
		}
		var resp response
		resp, err = query(ctx, nil, prompt, nil, requestOptions{speaker: w.j.speakerInfo(), model: w.model, document: d.document, generate: in.Action == "image"})
		r = result{text: resp.text, picture: resp.picture}
	default:
		if kind := formats["/"+in.Action]; kind != "" {
			m.reaction(w.j, "📄")
			m.stage(w.id, "creating "+kind)
			r, err = d.generateFile(ctx, kind, prompt, nil)
			if in.Argument != "" && len(r.file.data) > 0 {
				name := safeFilename(in.Argument)
				if fileKind(name) != kind {
					name += "." + kind
				}
				r.file.name = safeFilename(name)
			}
		} else {
			return say("Background jobs support questions, file reading, web research, images and document generation. Use ordinary chat for other actions.")
		}
	}
	if err != nil || ctx.Err() != nil {
		return say("The model request didn’t finish. Check bridge health and try again.")
	}
	if len(r.file.data) > 0 || len(r.picture) > 0 {
		m.stage(w.id, "saving")
		r = d.retain(r)
	}
	return r
}

func (m *mailbox) researchCommand(j job, model, arg string) result {
	if arg != "" && !strings.EqualFold(arg, "cancel") && !strings.EqualFold(arg, "status") {
		return result{text: m.submit(j, model, "/research "+arg), reaction: "-"}
	}
	var id int64
	err := m.db.QueryRow("SELECT id FROM work WHERE account=? AND dest=? AND generation=? AND topic=? AND finished=0 AND prompt LIKE '/research %' ORDER BY id DESC LIMIT 1", j.account.String(), j.to.String(), j.generation, j.topic).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return say("No active research in this chat. Say “show jobs” to see other work.")
	}
	if err != nil {
		m.problem(err)
		return say("I couldn’t check research status.")
	}
	if strings.EqualFold(arg, "cancel") {
		return say(m.cancelJob(j, id))
	}
	return say(m.jobList(j, id))
}
