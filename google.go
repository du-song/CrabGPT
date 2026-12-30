package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/mail"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"go.mau.fi/whatsmeow/types"
)

// No Google credentials live in the bridge. Only use the configured connector
// links through the signed-in app server. No model turn runs in this session.
type googleAccess struct {
	Owner, Default string
	Accounts       map[string]string
	check          func(context.Context, job) bool
	call           func(context.Context, string, string, params, any, func() bool) error
	mu             sync.Mutex
	chats          map[googleChat]googleState
}
type googleChat struct {
	dest    types.JID
	epoch   int64
	profile string
}
type googleState struct {
	draft emailPreview
	ids   []string
	until time.Time
}
type emailPreview struct {
	to, subject, body, code string
	expires                 time.Time
}

func loadGoogle(path string, check func(context.Context, job) bool) *googleAccess {
	data, err := os.ReadFile(path)
	var g googleAccess
	if err != nil || json.Unmarshal(data, &g) != nil || g.Owner == "" || g.Default == "" || g.Accounts[g.Default] == "" {
		return nil
	}
	g.call = googleTool
	g.check = check
	g.chats = make(map[googleChat]googleState)
	return &g
}

var googleUnavailable = errors.New("Google connector unavailable")
var googleDisconnected = errors.New("Google profile is not connected")

type connectorTool struct {
	Meta struct {
		Accounts []struct {
			Email string `json:"profile_email"`
			Link  string `json:"link_id"`
		} `json:"link_accounts"`
	} `json:"_meta"`
	InputSchema struct{ Properties map[string]json.RawMessage }
}

func invokeGoogle(ctx context.Context, api appAPI, tid, name string, args params, out any) error {
	var reply struct {
		StructuredContent json.RawMessage
		Content           []struct{ Type, Text string }
		IsError           bool
	}
	// Never retry a call. A lost response can still mean the message was sent.
	err := api.call(ctx, "mcpServer/tool/call", params{"threadId": tid, "server": "codex_apps", "tool": name, "arguments": args}, &reply)
	if err != nil {
		return err
	}
	if reply.IsError {
		return googleUnavailable
	}
	raw := reply.StructuredContent
	if (len(raw) == 0 || string(raw) == "null") && len(reply.Content) == 1 && reply.Content[0].Type == "text" {
		raw = json.RawMessage(reply.Content[0].Text)
	}
	if len(raw) == 0 || string(raw) == "null" {
		return googleUnavailable
	}
	return json.Unmarshal(raw, out)
}

// Connector links can change when an account is reconnected. Bind each call
// to the requested email address and fail closed if the only account differs.
func callGoogle(ctx context.Context, api appAPI, tid, name, email string, args params, out any, authorized func() bool) error {
	var inventory struct {
		Data []struct {
			Name  string
			Tools map[string]json.RawMessage
		}
	}
	if err := api.call(ctx, "mcpServerStatus/list", params{"threadId": tid, "serverName": "codex_apps", "detail": "toolsAndAuthOnly"}, &inventory); err != nil {
		return err
	}
	var tool connectorTool
	for _, server := range inventory.Data {
		if server.Name == "codex_apps" {
			if err := json.Unmarshal(server.Tools[name], &tool); err != nil {
				return googleDisconnected
			}
		}
	}
	if tool.InputSchema.Properties == nil {
		return googleDisconnected
	}
	if _, multi := tool.InputSchema.Properties["link_id"]; multi {
		var link string
		for _, account := range tool.Meta.Accounts {
			if strings.EqualFold(account.Email, email) && account.Link != "" {
				if link != "" {
					return googleDisconnected
				}
				link = account.Link
			}
		}
		if link == "" {
			return googleDisconnected
		}
		args["link_id"] = link
	} else {
		provider, _, _ := strings.Cut(name, ".")
		var profile struct{ Email string }
		if err := invokeGoogle(ctx, api, tid, provider+".get_profile", params{}, &profile); err != nil {
			return err
		}
		if profile.Email == "" || !strings.EqualFold(profile.Email, email) {
			return googleDisconnected
		}
	}
	if ctx.Err() != nil || !authorized() {
		return googleUnavailable
	}
	return invokeGoogle(ctx, api, tid, name, args, out)
}

func googleTool(ctx context.Context, name, email string, args params, out any, authorized func() bool) error {
	switch name {
	case "gmail.search_emails", "gmail.read_email", "gmail.send_email", "google_calendar.search_events":
	default:
		return googleUnavailable
	}
	if email == "" || !authorized() {
		return googleUnavailable
	}
	api := &appServer{}
	defer api.close()
	dir, err := os.MkdirTemp("", "crab-google-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	var session selectedThread
	if err = api.call(ctx, "thread/start", params{"cwd": dir, "sandbox": "read-only", "ephemeral": true}, &session); err != nil {
		return err
	}
	tid := session.Thread.ID
	if tid == "" || !session.Thread.Ephemeral {
		return googleUnavailable
	}
	defer api.call(ctx, "thread/unsubscribe", params{"threadId": tid}, nil)
	return callGoogle(ctx, api, tid, name, email, args, out, authorized)
}

func googleCommand(text string) (string, string) {
	word, arg := splitFirst(text)
	switch strings.ToLower(word) {
	case "/google":
		return "google", ""
	case "/gmail", "/mail":
		return "gmail", arg
	case "/calendar", "/cal":
		return "calendar", arg
	case "/email":
		return "email", arg
	case "/send":
		return "send", arg
	case "/cancelmail":
		return "cancelmail", arg
	}
	switch strings.ToLower(strings.TrimRight(text, ".?!")) {
	case "check my gmail", "check my email", "show my inbox", "show my gmail", "check my inbox":
		return "gmail", ""
	case "show my calendar", "what's on my calendar today", "show my calendar today", "what’s on my calendar today":
		return "calendar", "today"
	case "what's on my calendar tomorrow", "what’s on my calendar tomorrow", "show my calendar tomorrow":
		return "calendar", "tomorrow"
	}
	return "", ""
}

const googleSolo = "Gmail and Calendar require a new message in an active one-person group from the linked account."
const googleSetup = "That Google account isn’t configured for this chat."
const googleFailure = "I couldn’t access that Google account. Check the connection in Codex and try again."
const emailUsage = "Use /email recipient@example.com | Subject | Message. I’ll show a preview first."

func (b *bridge) googleRequest(ctx context.Context, j job, d *desk, action, arg string) result {
	// Exclude the request and response from history, recall and future model inputs.
	if d.pending != nil {
		d.pending.entry = nil
	}
	if j.room != 0 || j.to.Server != types.GroupServer || j.to.User == "" || j.account.IsEmpty() || j.reply != nil || j.quote != "" || j.quoted != "" || (!j.plain() && j.voice == nil) {
		return say(googleSolo)
	}
	g := b.google
	if g == nil || g.Owner != j.account.String() {
		return say(googleSetup)
	}
	state, err := readRoom(b.mail.db, j.account, j.to)
	if err != nil || state.mode != "private" || state.epoch <= 0 || j.seq <= state.epoch {
		return say(googleSolo)
	}
	authorized := func() bool {
		if ctx.Err() != nil || !g.check(ctx, j) {
			return false
		}
		now, err := readRoom(b.mail.db, j.account, j.to)
		return err == nil && now.mode == "private" && now.epoch == state.epoch
	}
	if !authorized() {
		return say(googleSolo)
	}
	profile := g.Default
	if word, rest := splitFirst(arg); strings.HasPrefix(word, "@") {
		profile = strings.ToLower(word[1:])
		arg = rest
	}
	account, ok := g.Accounts[profile]
	if !ok || account == "" {
		return say(googleSetup)
	}
	key := googleChat{j.to, state.epoch, profile}
	switch action {
	case "google":
		lines := []string{"Google accounts"}
		for _, alias := range []string{"primary", "alt", "work"} {
			if address := g.Accounts[alias]; address != "" {
				line := "@" + alias + " · " + address
				if alias == g.Default {
					line += " (default)"
				}
				lines = append(lines, line)
			}
		}
		return say(strings.Join(lines, "\n") + "\n/gmail @work · /cal tomorrow · /email @alt recipient | Subject | Message")
	case "gmail":
		return say(g.inbox(ctx, key, account, arg, authorized))
	case "calendar":
		return say(g.calendar(ctx, account, arg, authorized))
	case "email", "send", "cancelmail":
		return say(g.email(ctx, key, account, j, action, arg, authorized))
	}
	return say(googleFailure)
}

func (g *googleAccess) saveState(key googleChat, f func(*googleState)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	state := g.chats[key]
	f(&state)
	g.chats[key] = state
}
func (g *googleAccess) expire(now time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for key, s := range g.chats {
		if !now.Before(s.until) {
			s.ids = nil
		}
		if !now.Before(s.draft.expires) {
			s.draft = emailPreview{}
		}
		if s.ids == nil && s.draft.code == "" {
			delete(g.chats, key)
		} else {
			g.chats[key] = s
		}
	}
}

func (g *googleAccess) email(ctx context.Context, key googleChat, account string, j job, action, arg string, authorized func() bool) string {
	prefix := ""
	if key.profile != g.Default {
		prefix = "@" + key.profile + " "
	}
	switch action {
	case "cancelmail":
		g.saveState(key, func(s *googleState) { s.draft = emailPreview{} })
		return "Email preview cleared."
	case "email":
		fields := strings.SplitN(arg, "|", 3)
		if len(fields) != 3 {
			return emailUsage
		}
		to, subject, body := strings.TrimSpace(fields[0]), strings.TrimSpace(fields[1]), strings.TrimSpace(fields[2])
		address, err := mail.ParseAddress(to)
		if err != nil || address.Address != to || address.Name != "" || strings.ContainsAny(to, ",;<> \r\n\t") || len(to) > 254 || subject == "" || len(subject) > 240 || body == "" || len(body) > 2400 ||
			strings.IndexFunc(to+subject, unicode.IsControl) >= 0 || strings.IndexFunc(to+subject+body, func(r rune) bool {
			return unicode.Is(unicode.Cf, r) || (unicode.IsControl(r) && r != '\n' && r != '\t')
		}) >= 0 {
			return emailUsage
		}
		draft := emailPreview{to, subject, body, rand.Text()[:10], time.Now().Add(5 * time.Minute)}
		g.saveState(key, func(s *googleState) { s.draft = draft })
		return fmt.Sprintf("Email preview · not sent\nFrom: %s\nTo: %s\nSubject: %s\n\n%s\n\nTo send this exact email within five minutes, type a new message:\n/send %s%s\nOr /cancelmail %s", account, to, subject, body, prefix, draft.code, prefix)
	case "send":
		if arg == "" || !j.literal("/send "+prefix+arg) {
			return "Type the exact /send command from the preview as a new text message."
		}
		var draft emailPreview
		g.saveState(key, func(s *googleState) {
			if s.draft.code == arg && time.Now().Before(s.draft.expires) {
				draft = s.draft
				s.draft = emailPreview{}
			}
		})
		if draft.code == "" {
			return "No matching unexpired preview. Nothing was sent."
		}
		var sent struct{ ID string }
		args := params{"to": draft.to, "subject": draft.subject, "payload": params{"mime_type": "text/plain", "charset": "UTF-8", "body": params{"content": draft.body}}, "response_fields": []string{"id"}}
		valid := func() bool { return authorized() && time.Now().Before(draft.expires) }
		if g.call(ctx, "gmail.send_email", account, args, &sent, valid) != nil || sent.ID == "" {
			return "I couldn’t confirm sending. Check Gmail’s Sent folder before trying again."
		}
		return "Sent to " + draft.to + "."
	}
	return emailUsage
}

type googleMessage struct {
	ID, Subject, Snippet string
	From                 string `json:"from_"`
	Timestamp            string `json:"email_ts"`
}
type mailPart struct {
	Mime     string `json:"mime_type"`
	Filename string
	Body     struct{ Content string }
	Headers  []struct{ Name, Value string }
	Parts    []mailPart
}

var htmlTags = regexp.MustCompile("(?s)<[^>]*>")

func (p mailPart) content(mime string) string {
	if p.Filename != "" {
		return ""
	}
	if p.Mime == mime && p.Body.Content != "" {
		return p.Body.Content
	}
	for _, part := range p.Parts {
		if s := part.content(mime); s != "" {
			return s
		}
	}
	return ""
}
func googleText(s string) string {
	return strings.Join(strings.Fields(html.UnescapeString(s)), " ")
}

func (g *googleAccess) inbox(ctx context.Context, key googleChat, account string, arg string, authorized func() bool) string {
	n, err := strconv.Atoi(strings.TrimPrefix(arg, "#"))
	if err == nil {
		var id string
		g.saveState(key, func(s *googleState) {
			if time.Now().Before(s.until) && n > 0 && n <= len(s.ids) {
				id = s.ids[n-1]
			}
		})
		if id == "" {
			return "List messages with /gmail first. Choose a number within ten minutes."
		}
		var msg struct {
			ID, Snippet string
			Payload     mailPart
		}
		if g.call(ctx, "gmail.read_email", account, params{"message_id": id, "format": "full"}, &msg, authorized) != nil || msg.ID != id {
			return googleFailure
		}
		var headers []string
		for _, h := range msg.Payload.Headers {
			switch strings.ToLower(h.Name) {
			case "subject", "from", "date":
				headers = append(headers, short(googleText(h.Value), 180))
			}
		}
		body := msg.Payload.content("text/plain")
		if body == "" {
			body = googleText(htmlTags.ReplaceAllString(msg.Payload.content("text/html"), " "))
		}
		if body == "" {
			body = googleText(msg.Snippet)
		}
		return strings.Join(headers, "\n") + "\n\n" + short(strings.TrimSpace(body), 2850)
	}
	if arg == "" {
		arg = "in:inbox"
	}
	var list struct{ Emails []googleMessage }
	if g.call(ctx, "gmail.search_emails", account, params{"query": arg, "max_results": 5}, &list, authorized) != nil || list.Emails == nil {
		return googleFailure
	}
	var ids []string
	lines := []string{"Gmail · " + account}
	for _, m := range list.Emails {
		if m.ID == "" {
			continue
		}
		ids = append(ids, m.ID)
		when := m.Timestamp
		if ts, e := time.Parse(time.RFC3339, when); e == nil {
			when = ts.Local().Format("Jan 2 15:04")
		}
		lines = append(lines, fmt.Sprintf("%d. %s · %s\n%s\n%s", len(ids), short(googleText(m.From), 90), when, short(googleText(m.Subject), 120), short(googleText(m.Snippet), 200)))
	}
	g.saveState(key, func(s *googleState) { s.ids = ids; s.until = time.Now().Add(10 * time.Minute) })
	if len(ids) == 0 {
		return lines[0] + "\nNo matching messages."
	}
	prefix := ""
	if key.profile != g.Default {
		prefix = "@" + key.profile + " "
	}
	return strings.Join(lines, "\n\n") + "\n\nRead a message with /gmail " + prefix + "1."
}

func calendarRange(now time.Time, arg string) (time.Time, time.Time, bool) {
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	days := 1
	switch strings.ToLower(arg) {
	case "", "today":
	case "tomorrow":
		day = day.AddDate(0, 0, 1)
	case "week", "next 7 days":
		days = 7
	case "this week", "next week":
		day = day.AddDate(0, 0, -(int(day.Weekday())+6)%7)
		if strings.EqualFold(arg, "next week") {
			day = day.AddDate(0, 0, 7)
		}
		days = 7
	default:
		d, err := time.ParseInLocation("2006-01-02", arg, now.Location())
		if err != nil {
			return day, day, false
		}
		day = d
	}
	return day, day.AddDate(0, 0, days), true
}

func (g *googleAccess) calendar(ctx context.Context, account string, arg string, authorized func() bool) string {
	start, end, ok := calendarRange(time.Now(), arg)
	if !ok {
		return "Try /cal today, /cal tomorrow, /cal week or /cal YYYY-MM-DD."
	}
	var results struct {
		Events []struct {
			Summary, Start, End, Location, Status string
			StartDate                             string `json:"start_date"`
		}
		Next string `json:"next_page_token"`
	}
	args := params{"calendar_id": "primary", "time_min": start.Format(time.RFC3339), "time_max": end.Format(time.RFC3339), "max_results": 12}
	if zone := localZone(); zone != "Local" {
		args["timezone_str"] = zone
	}
	err := g.call(ctx, "google_calendar.search_events", account, args, &results, authorized)
	if errors.Is(err, googleDisconnected) {
		return "Calendar isn’t connected for " + account + ". Connect that account in Google Calendar in Codex, then try again."
	}
	if err != nil || results.Events == nil {
		return googleFailure
	}
	lines := []string{"Calendar · " + account + "\n" + start.Format("Jan 2") + " – " + end.AddDate(0, 0, -1).Format("Jan 2") + " · " + localZone()}
	for _, e := range results.Events {
		if e.Status == "cancelled" {
			continue
		}
		when := e.Start
		if e.StartDate != "" {
			when = e.StartDate + " · all day"
		} else if t, err := time.Parse(time.RFC3339, e.Start); err == nil {
			when = t.Local().Format("Mon Jan 2 15:04")
			if stop, err := time.Parse(time.RFC3339, e.End); err == nil {
				when += "–" + stop.Local().Format("15:04")
			}
		}
		line := when + " · " + short(googleText(e.Summary), 130)
		if e.Location != "" {
			line += "\n" + short(googleText(e.Location), 90)
		}
		lines = append(lines, line)
	}
	if len(lines) == 1 {
		lines = append(lines, "No events.")
	}
	if results.Next != "" {
		lines = append(lines, "More events available. Ask for a specific date.")
	}
	return strings.Join(lines, "\n\n")
}
