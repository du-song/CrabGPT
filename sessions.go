package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

const sessionHelp = featureHelp + `
Codex on the bridge host
/sessions [search] — recent sessions
/use 2 — select a result
/new fm1 — start in the fm1 project
Use Codex auto-review · Use manual review
Allow everything for … — one task in an existing Full Access session
/status — check progress
/history — recent messages
/stop — interrupt the active task
/chat — back to ordinary chat

Bridge commands and documents run separately. Ordinary text and voice notes go to the selected session. New sessions use Auto-review. Existing selections default to manual review. Auto-review can still require attention on the bridge host. /chat stops updates without cancelling work.`

type sessionStatus struct {
	Type        string
	ActiveFlags []string
}
type thread struct {
	ID, Name, Cwd string
	Status        sessionStatus
	Ephemeral     bool
	UpdatedAt     int64
}
type sessionItem struct {
	Type, Text, Phase string
	Content           []struct{ Type, Text string }
}
type sessionTurn struct {
	ID, Status string
	Items      []sessionItem
}
type selectedThread struct {
	Thread  thread
	Sandbox struct {
		Type          string
		NetworkAccess bool
	}
	ApprovalPolicy    string
	ApprovalsReviewer string
}

type sessions struct {
	api appAPI
	// A numbered list is frozen until the next /sessions, even if recency changes.
	list       []thread
	listFor    job
	current    thread
	recipient  job
	watching   string
	waiting    string
	subscribed bool // Only thread/start and thread/resume acquire a subscription.
	observe    bool // Check once for an existing turn on explicit selection or handoff.
	fresh      *selectedThread
	reviewPath string
	autoReview bool // A new session starts with Auto-review.
	full       *fullRequest
}

func short(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
func (t thread) label() string {
	name := strings.Join(strings.Fields(t.Name), " ")
	if name == "" {
		name = "Untitled"
	}
	return short(filepath.Base(t.Cwd)+" · "+name, 100)
}
func (t thread) state() string {
	if slices.Contains(t.Status.ActiveFlags, "waitingOnApproval") {
		return "Waiting for your approval on the bridge host"
	}
	if slices.Contains(t.Status.ActiveFlags, "waitingOnUserInput") {
		return "Waiting for input on the bridge host"
	}
	switch t.Status.Type {
	case "active":
		return "Working"
	case "idle":
		return "Idle"
	case "notLoaded":
		return "Saved · live status unavailable"
	default:
		return "Status unavailable"
	}
}
func (s *sessions) read(ctx context.Context, id string) (thread, error) {
	var result struct{ Thread thread }
	err := s.api.call(ctx, "thread/read", params{"threadId": id, "includeTurns": false}, &result)
	if err != nil {
		return thread{}, err
	}
	if result.Thread.ID != id {
		return thread{}, errors.New("wrong session")
	}
	return result.Thread, nil
}
func (s *sessions) recent(ctx context.Context, n int) ([]sessionTurn, error) {
	var r struct{ Data []sessionTurn }
	err := s.api.call(ctx, "thread/turns/list", params{"threadId": s.current.ID, "limit": n, "sortDirection": "desc", "itemsView": "summary", "deferImages": true}, &r)
	return r.Data, err
}
func (s *sessions) search(ctx context.Context, j job, query string) (string, error) {
	s.listFor = job{account: j.account, to: j.to}
	s.list = nil
	p := params{"currentAccountOnly": true, "limit": 12, "sortKey": "updated_at", "useStateDbOnly": true, "sourceKinds": []string{"vscode", "cli", "appServer"}}
	if query != "" {
		p["searchTerm"] = query
	}
	var result struct{ Data []thread }
	if err := s.api.call(ctx, "thread/list", p, &result); err != nil {
		return "", err
	}
	lines := []string{"Recent Codex sessions"}
	for _, t := range result.Data {
		if !threadID.MatchString(t.ID) || t.Ephemeral {
			continue
		}
		s.list = append(s.list, t)
		mark := ""
		if t.ID == s.current.ID {
			mark = " ✓"
		}
		if t.Status.Type == "active" {
			mark += " · " + t.state()
		}
		lines = append(lines, fmt.Sprintf("%d. %s%s", len(s.list), t.label(), mark))
	}
	if len(s.list) == 0 {
		return "No matching sessions. Try /sessions or /new fm1.", nil
	}
	return strings.Join(lines, "\n") + "\n\nSend /use 1 to select the first result.", nil
}
func projectDir(root, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || strings.HasPrefix(name, ".") || filepath.Base(name) != name || !filepath.IsLocal(name) {
		return "", errors.New("invalid project")
	}
	if !filepath.IsAbs(root) {
		return "", errors.New("invalid projects directory")
	}
	path := filepath.Join(root, name)
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return "", errors.New("project not found")
	}
	return path, nil
}

// Unsubscribe only this bridge connection. The daemon owns any writer lock
// and decides when to unload the thread. Never interrupt a turn to release it.
func (s *sessions) unsubscribe(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.api.call(ctx, "thread/unsubscribe", params{"threadId": id}, nil); err != nil {
		// Older servers can reject unsubscribe. Disconnect this client's
		// dedicated socket so a failed release cannot pin an idle thread.
		if client, ok := s.api.(interface{ close() }); ok {
			client.close()
		}
	}
}

func (s *sessions) release() {
	if s.subscribed {
		s.unsubscribe(s.current.ID)
		s.subscribed = false
	}
}

// A newly created thread may have no saved history until its first turn.
func (s *sessions) releaseIdle() {
	if s.watching == "" && s.waiting == "" && s.fresh == nil {
		s.release()
	}
}

func (s *sessions) resume(ctx context.Context, r *selectedThread) error {
	err := s.api.call(ctx, "thread/resume", params{"threadId": s.current.ID, "excludeTurns": true}, r)
	if err == nil {
		s.subscribed = true
	}
	return err
}

func (s *sessions) selectThread(t thread, j job, fresh bool) string {
	s.release()
	s.current = t
	s.subscribed = fresh
	s.observe = !fresh && t.Status.Type == "active"
	s.autoReview = fresh
	s.full = nil
	s.fresh = nil
	s.recipient = job{account: j.account, to: j.to}
	s.watching = ""
	s.waiting = ""
	if s.reviewPath != "" {
		_ = os.WriteFile(s.reviewPath, []byte(t.ID+"\n"+j.account.String()+"\n"+j.to.String()+"\n"), 0600)
	}
	msg := "Connected to " + t.label() + "."
	if fresh {
		msg = "New Codex session in " + filepath.Base(t.Cwd) + " · Auto-review. Say “use manual review” to switch."
	}
	if t.Status.Type == "notLoaded" {
		msg += " Finish any active desktop task before continuing here."
	}
	return msg + "\nYour messages now go to Codex. Say “back to ordinary chat” to leave."
}
func (s *sessions) detach() {
	s.release()
	s.observe = false
	s.current = thread{}
	s.autoReview = false
	s.full = nil
	s.watching = ""
	s.waiting = ""
	s.recipient = job{}
	s.fresh = nil
	if s.reviewPath != "" {
		_ = os.WriteFile(s.reviewPath, nil, 0600)
	}
}
func (s *sessions) newSession(ctx context.Context, j job, name string) (string, error) {
	dir, err := projectDir(projectsRoot(), name)
	if err != nil {
		return "Choose an existing folder directly under the projects directory, for example /new fm1.", nil
	}
	var r selectedThread
	if err = s.api.call(ctx, "thread/start", params{"cwd": dir, "approvalPolicy": "on-request", "approvalsReviewer": "auto_review", "sandbox": "workspace-write", "ephemeral": false}, &r); err != nil {
		var rejection rpcError
		if errors.As(err, &rejection) {
			return "Codex rejected the new session request with Auto-review. No session was selected.", nil
		}
		return "", err
	}
	if !threadID.MatchString(r.Thread.ID) || r.Thread.Cwd != dir || r.Thread.Ephemeral {
		if r.Thread.ID != "" && r.Thread.ID != s.current.ID {
			s.unsubscribe(r.Thread.ID)
		}
		return "", errors.New("unconfirmed project")
	}
	if r.Sandbox.Type != "workspaceWrite" || r.ApprovalPolicy != "on-request" || r.ApprovalsReviewer != "auto_review" {
		s.unsubscribe(r.Thread.ID)
		return "Codex didn’t confirm workspace write access with Auto-review. I didn’t select the new session.", nil
	}
	msg := s.selectThread(r.Thread, j, true)
	s.fresh = &r
	return msg, nil
}
func (t sessionTurn) final() string {
	for _, i := range slices.Backward(t.Items) {
		if i.Type == "agentMessage" && (i.Phase == "final_answer" || i.Phase == "") && i.Text != "" {
			return strings.TrimSpace(i.Text)
		}
	}
	return ""
}
func historyText(turns []sessionTurn) string {
	var lines []string
	for _, t := range slices.Backward(turns) {
		if len(t.Items) == 0 {
			continue
		}
		var user string
		for _, i := range t.Items {
			if i.Type != "userMessage" {
				continue
			}
			for _, c := range i.Content {
				if c.Type == "text" && !strings.HasPrefix(c.Text, "<environment_context>") && !strings.HasPrefix(c.Text, "# AGENTS.md instructions") {
					user = c.Text
				}
			}
		}
		if user != "" {
			lines = append(lines, "You · "+short(user, 300))
		}
		if text := t.final(); text != "" {
			lines = append(lines, "Codex · "+short(text, 760))
		}
	}
	if len(lines) == 0 {
		return "No recent conversation text available."
	}
	return strings.Join(lines, "\n\n")
}
func (s *sessions) describe(ctx context.Context, stop bool) (string, error) {
	t, err := s.read(ctx, s.current.ID)
	if err != nil {
		return "", err
	}
	s.current = t
	turns, err := s.recent(ctx, 1)
	if err != nil && s.fresh == nil {
		return "", err
	}
	if stop {
		if t.Status.Type != "active" || len(turns) == 0 || turns[0].Status != "inProgress" || turns[0].ID == "" {
			return "No active turn is visible to the bridge’s background server. Check the desktop app if it’s still working.", nil
		}
		err = s.api.call(ctx, "turn/interrupt", params{"threadId": t.ID, "turnId": turns[0].ID}, nil)
		return "Stop requested for " + t.label() + ".", err
	}
	line := t.label() + "\n" + t.state() + "\nNext task · " + s.reviewLabel()
	if len(turns) > 0 {
		last := turns[0]
		if last.Status == "inProgress" {
			for _, i := range slices.Backward(last.Items) {
				if i.Type == "agentMessage" && i.Phase == "commentary" {
					line += "\n" + short(i.Text, 500)
					break
				}
			}
		} else if t.Status.Type != "notLoaded" {
			line += " · last turn " + last.Status
		}
	}
	return line, nil
}

const (
	autoReviewText   = "use Codex auto-review"
	manualReviewText = "use manual review"
)

func (j job) reviewControl() bool {
	return j.literal(autoReviewText) || j.literal(manualReviewText) || (j.plain() && j.fullControl())
}

func (s *sessions) reviewer() string {
	if s.autoReview {
		return "auto_review"
	}
	return "user"
}

func (s *sessions) reviewLabel() string {
	if s.autoReview {
		return "Codex Auto-review"
	}
	return "manual review"
}

// This is a preference for starting future tasks. No message is ever used
// as a decision on a pending server request.
func (s *sessions) chooseReview(j job) string {
	if !j.literal(autoReviewText) && !j.literal(manualReviewText) {
		return "Type the review setting as a separate text message without quoting another message."
	}
	if s.current.ID == "" || j.account != s.recipient.account || j.to != s.recipient.to {
		return "Select a coding session first with /sessions and /use, or /new fm1."
	}
	s.autoReview = j.literal(autoReviewText)
	msg := "For new tasks in " + s.current.label() + " I’ll request " + s.reviewLabel() + ". Existing tasks and pending approvals are unchanged."
	if s.autoReview {
		msg += " Codex can approve or deny eligible actions. Say “use manual review” to switch back."
	}
	return msg
}

func (s *sessions) submit(ctx context.Context, j job, photo []byte) (string, error) {
	id := s.current.ID
	var r selectedThread
	var err error
	if s.fresh != nil {
		r = *s.fresh
	} else {
		// Rejoining a running thread must leave its reviewer alone. Only
		// turn/start below requests the selected reviewer for new work.
		err = s.resume(ctx, &r)
		defer s.releaseIdle()
	}
	if err != nil {
		return "", err
	}
	if r.Thread.ID != id || r.Thread.Cwd != s.current.Cwd {
		return "", errors.New("session changed")
	}
	if r.Sandbox.Type == "dangerFullAccess" && r.ApprovalPolicy == "never" {
		return "This is a Full Access session. No prompt sent. Type “allow everything for” followed by one task, or start a new Auto-review session.", nil
	}
	if (r.Sandbox.Type != "readOnly" && r.Sandbox.Type != "workspaceWrite") ||
		r.ApprovalPolicy != "on-request" || (r.ApprovalsReviewer != "user" && r.ApprovalsReviewer != "auto_review") {
		return "This session’s permissions need review on the bridge host. No prompt was sent.", nil
	}
	if len(r.Thread.Status.ActiveFlags) > 0 {
		return r.Thread.state() + ". Use Review.command on the bridge host.", nil
	}
	input := []params{{"type": "text", "text": j.prompt, "text_elements": []any{}}}
	if len(photo) > 0 {
		_, kind, err := inspectPhoto(photo)
		if err != nil {
			return "", err
		}
		input = append(input, params{"type": "image", "url": "data:image/" + kind + ";base64," + base64.StdEncoding.EncodeToString(photo)})
	}
	p := params{"threadId": id, "input": input}
	if r.Thread.Status.Type == "active" {
		if r.ApprovalsReviewer != s.reviewer() {
			return "The active task has a different reviewer. No update sent. Wait for it to finish or check /status.", nil
		}
		turns, err := s.recent(ctx, 1)
		if err != nil {
			return "", err
		}
		if len(turns) == 0 || turns[0].Status != "inProgress" || turns[0].ID == "" {
			return "This session is busy. Check /status before retrying.", nil
		}
		p["expectedTurnId"] = turns[0].ID
		if err = s.api.call(ctx, "turn/steer", p, nil); err != nil {
			return "", err
		}
		s.watching = turns[0].ID
		return "Update sent to the active task.", nil
	}
	if r.Thread.Status.Type != "idle" {
		return "Session not ready. Check /status.", nil
	}
	p["approvalPolicy"] = "on-request"
	p["approvalsReviewer"] = s.reviewer()
	return s.startTask(ctx, j, p, s.reviewLabel())
}

func (s *sessions) startTask(ctx context.Context, j job, p params, label string) (string, error) {
	var run struct{ Turn sessionTurn }
	if err := s.api.call(ctx, "turn/start", p, &run); err != nil {
		var rejection rpcError
		if p["approvalsReviewer"] == "auto_review" && errors.As(err, &rejection) {
			return "Codex rejected the task with Auto-review requested. Check /status. You can say “use manual review” before trying again.", nil
		}
		return "", err
	}
	if run.Turn.ID == "" {
		return "", errors.New("missing turn")
	}
	s.fresh = nil
	s.recipient.id = j.id
	s.watching = run.Turn.ID
	s.waiting = ""
	return "Working in " + s.current.label() + " · " + label + ". I’ll send the result here.", nil
}

func (s *sessions) handle(ctx context.Context, j job, photo []byte) (string, bool) {
	if j.to.Server != types.GroupServer || j.to.IsEmpty() || j.account.IsEmpty() {
		return "", false
	}
	if s.current.ID != "" && (j.to != s.recipient.to || j.account != s.recipient.account) {
		s.detach()
		s.list = nil
	}
	if j.fullControl() {
		return s.handleFull(ctx, j), true
	}
	// Any other session input cancels an unused confirmation.
	s.full = nil
	if strings.EqualFold(j.prompt, autoReviewText) || strings.EqualFold(j.prompt, manualReviewText) {
		return s.chooseReview(j), true
	}
	// Web commands never become instructions for a connected coding session.
	if parseWeb(j.prompt).mode != "" {
		return "", false
	}
	cmd, arg, _ := strings.Cut(strings.TrimSpace(j.prompt), " ")
	cmd = strings.ToLower(cmd)
	arg = strings.TrimSpace(arg)
	if j.voice != nil || j.photo != nil {
		cmd = ""
	}
	var reply string
	var err error
	switch cmd {
	case "/help":
		return sessionHelp, true
	case "/chat":
		s.detach()
		return "Back to ordinary chat. Any running task continues on the bridge host.", true
	case "/sessions":
		reply, err = s.search(ctx, j, arg)
	case "/use":
		n, e := strconv.Atoi(arg)
		if e != nil || n < 1 || n > len(s.list) || s.listFor.to != j.to || s.listFor.account != j.account {
			return "Send /sessions, then /use followed by a number from the list.", true
		}
		var t thread
		t, err = s.read(ctx, s.list[n-1].ID)
		if err == nil {
			reply = s.selectThread(t, j, false)
		}
	case "/new":
		reply, err = s.newSession(ctx, j, arg)
	case "/status", "/history", "/stop":
		if s.current.ID == "" {
			return "Ordinary chat. Use /sessions or /new fm1 to connect to Codex.", true
		}
		if cmd == "/history" {
			var turns []sessionTurn
			turns, err = s.recent(ctx, 3)
			reply = historyText(turns)
		} else {
			reply, err = s.describe(ctx, cmd == "/stop")
		}
	default:
		if s.current.ID == "" {
			return "", false
		}
		if strings.HasPrefix(cmd, "/") || j.reset {
			return "Use /help for session commands or /chat to leave Codex.", true
		}
		reply, err = s.submit(ctx, j, photo)
	}
	if err != nil {
		return "I couldn’t confirm that Codex request. Check /status and /history before retrying.", true
	}
	return reply, true
}

// Track only the selected session and turn ID. Do not forward command output,
// reasoning items, or activity from other sessions on the bridge host.
func (s *sessions) poll(ctx context.Context) (string, error) {
	if s.current.ID == "" || s.fresh != nil || (s.watching == "" && !s.observe) {
		return "", nil
	}
	t, err := s.read(ctx, s.current.ID)
	if err != nil {
		return "", err
	}
	s.current = t
	if t.Status.Type != "active" && s.watching == "" {
		s.observe = false
		return "", nil
	}
	turns, err := s.recent(ctx, 3)
	if err != nil {
		return "", err
	}
	if s.watching == "" && len(turns) > 0 && turns[0].Status == "inProgress" {
		s.watching = turns[0].ID
	}
	if len(t.Status.ActiveFlags) > 0 {
		state := t.state()
		if s.waiting == state {
			return "", nil
		}
		s.waiting = state
		return t.label() + "\n" + state + ". Open Review.command in the bridge folder on the bridge host.", nil
	}
	s.waiting = ""
	for _, turn := range turns {
		if turn.ID != s.watching || turn.Status == "inProgress" {
			continue
		}
		var msg string
		switch turn.Status {
		case "completed":
			msg = short(turn.final(), 3600)
			if msg == "" {
				msg = "Finished. Open the session on the bridge host for details."
			}
		case "interrupted":
			msg = "Stopped · " + t.label()
		case "failed":
			msg = "Task failed · " + t.label() + ". Check the session on the bridge host."
		default:
			continue
		}
		s.watching = ""
		s.observe = false
		return msg, nil
	}
	return "", nil
}

func (m *mailbox) sendSessionText(j job, text string) bool {
	if j.to.Server != types.GroupServer || j.room != 0 {
		return false
	}
	j.seq, j.topic = 0, -1
	r := say(text)
	if strings.Contains(text, "Review.command") {
		r.reaction = "⚠️"
	}
	err := m.deliver(j, r, 0)
	m.problem(err)
	return err == nil
}
func (d delivery) textMessage() (*waE2E.Message, error) {
	if d.kind == "transcript" {
		var msg waE2E.ExtendedTextMessage
		if err := proto.Unmarshal(d.data, &msg); err != nil {
			return nil, err
		}
		msg.Text = proto.String(replyPrefix + msg.GetText())
		return &waE2E.Message{ExtendedTextMessage: &msg}, nil
	}
	text := replyPrefix + short(string(d.data), 3800)
	if quoted := d.j.replyContext(); quoted != nil {
		return &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: &text, ContextInfo: quoted}}, nil
	}
	return &waE2E.Message{Conversation: &text}, nil
}

func (b *bridge) sendText(ctx context.Context, d delivery) bool {
	j := d.j
	if !b.allowed(ctx, j) {
		return false
	}
	msg, err := d.textMessage()
	if err != nil {
		b.mail.problem(err)
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	_, err = b.client.SendMessage(ctx, j.to, msg, whatsmeow.SendRequestExtra{ID: j.outID})
	return err == nil
}

func (b *bridge) notifySession(ctx context.Context, s *sessions) {
	if s.current.ID == "" {
		return
	}
	s.notify(ctx, b.mail.sendSessionText)
}

// Hand the result to the durable outbox before releasing the subscription.
// If enqueue fails, keep watching the same turn for a retry.
func (s *sessions) notify(ctx context.Context, enqueue func(job, string) bool) {
	watching, waiting, observe := s.watching, s.waiting, s.observe
	text, err := s.poll(ctx)
	if err != nil || text == "" {
		return
	}
	if !enqueue(s.recipient, text) {
		s.watching, s.waiting, s.observe = watching, waiting, observe
		return
	}
	s.releaseIdle()
}
