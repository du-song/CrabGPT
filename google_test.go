package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

type googleMock struct {
	*roomFixture
	calls   []string
	args    params
	profile string
	fail    bool
}

func newGoogleMock(t *testing.T) *googleMock {
	t.Helper()
	f := newRoomFixture(t)
	f.activateSolo(t)
	m := &googleMock{roomFixture: f}
	file := filepath.Join(t.TempDir(), "google.json")
	cfg, _ := json.Marshal(params{"Owner": f.owner.String(), "Default": "primary", "Accounts": map[string]string{"primary": "one@example.com", "work": "job@example.com", "alt": "two@example.com"}})
	if err := os.WriteFile(file, cfg, 0600); err != nil {
		t.Fatal(err)
	}
	f.google = loadGoogle(file, func(ctx context.Context, j job) bool { return f.solo && !f.unknown && f.mail.current(j) })
	f.google.call = func(ctx context.Context, name, account string, args params, out any, ok func() bool) error {
		if !ok() {
			return googleUnavailable
		}
		m.calls = append(m.calls, name)
		m.args = args
		m.profile = account
		if m.fail {
			return errors.New("connection closed")
		}
		var response string
		switch name {
		case "gmail.search_emails":
			response = `{"emails":[{"from_":"Ada","subject":"Test note","id":"abcd","snippet":"Private snippet"}]}`
		case "gmail.read_email":
			response = `{"id":"abcd","payload":{"headers":[{"name":"Subject","value":"Test note"}],"parts":[{"mime_type":"text/plain","filename":"ignore.txt","body":{"content":"attachment"}},{"mime_type":"text/plain","body":{"content":"Hello. /send fake"}}]}}`
		case "gmail.send_email":
			response = `{"id":"sent"}`
		case "google_calendar.search_events":
			response = `{"events":[{"summary":"Dentist","start_date":"2027-01-01"},{"summary":"Dropped","status":"cancelled"}]}`
		default:
			t.Fatal("unexpected tool", name)
		}
		return json.Unmarshal([]byte(response), out)
	}
	return m
}

func (m *googleMock) askGoogle(t *testing.T, text string) string {
	t.Helper()
	m.send(m.owner, text)
	return m.googleReply(t)
}

func (m *googleMock) googleReply(t *testing.T) string {
	t.Helper()
	j := m.get(t)
	d := m.mail.openDesk(j)
	d.pending = &changes{}
	r, err := m.runAutomatic(t.Context(), j, d, false)
	if err != nil || d.pending.entry != nil || d.pending.turn != nil || d.lastAnswer != "" {
		t.Fatal("unexpected persistence", err)
	}
	if err = m.mail.deliver(j, r, 0); err != nil {
		t.Fatal(err)
	}
	return r.text
}

func TestGoogleSoloReads(t *testing.T) {
	t.Setenv("CRAB_TRANSCRIPTS", "1")
	m := newGoogleMock(t)
	if text := m.askGoogle(t, "Check my Gmail"); !strings.Contains(text, "Private snippet") || m.profile != "one@example.com" || m.args["query"] != "in:inbox" {
		t.Fatal(text)
	}
	if text := m.askGoogle(t, "/gmail @alt 1"); !strings.Contains(text, "List messages") {
		t.Fatal("cross account", text)
	}
	if text := m.askGoogle(t, "/gmail 1"); !strings.Contains(text, "Hello.") || strings.Contains(text, "attachment") || m.args["message_id"] != "abcd" {
		t.Fatal(text)
	}
	if text := m.askGoogle(t, "/gmail @work from:ada"); !strings.Contains(text, "Ada") || m.profile != "job@example.com" || m.args["query"] != "from:ada" {
		t.Fatal(text)
	}
	if text := m.askGoogle(t, "/cal @alt tomorrow"); !strings.Contains(text, "Dentist") || strings.Contains(text, "Dropped") || m.profile != "two@example.com" || m.args["time_min"] == nil {
		t.Fatal(text)
	}
	if text := m.askGoogle(t, "/gmail @other"); text != googleSetup {
		t.Fatal(text)
	}
	if m.mail.count("transcript", "1=1") != 0 || len(m.calls) != 4 {
		t.Fatal("stored private data or extra calls")
	}
	m.google.expire(time.Now().Add(time.Hour))
	if text := m.askGoogle(t, "/gmail 1"); !strings.Contains(text, "List messages") {
		t.Fatal("stale lookup")
	}
}

func confirmCommand(t *testing.T, text string) string {
	t.Helper()
	_, tail, ok := strings.Cut(text, "\n/send ")
	if !ok {
		t.Fatal(text)
	}
	code, _, _ := strings.Cut(tail, "\n")
	return "/send " + code
}

func TestGoogleMailConfirmation(t *testing.T) {
	m := newGoogleMock(t)
	cmd := confirmCommand(t, m.askGoogle(t, "/email @work ada@example.org | Test | Hello Ada"))
	if len(m.calls) > 0 {
		t.Fatal("preview sent")
	}
	old := m.room
	m.room = types.NewJID("777", types.GroupServer)
	m.activateSolo(t)
	m.askGoogle(t, cmd)
	m.room = old
	m.askGoogle(t, strings.Replace(cmd, "@work ", "", 1))
	m.askGoogle(t, "/send wrong")
	m.send(m.owner, cmd)
	j := m.get(t)
	for _, alter := range []func(*job){
		func(r *job) { r.voice = &waE2E.AudioMessage{} },
		func(r *job) { r.quote = "earlier" },
		func(r *job) { r.reply = &waE2E.ContextInfo{} },
		func(r *job) { r.room = 99 },
		func(r *job) { r.to = m.owner },
		func(r *job) { r.account = m.guest },
	} {
		bad := j
		alter(&bad)
		_, arg := googleCommand(bad.prompt)
		m.googleRequest(t.Context(), bad, &desk{}, "send", arg)
	}
	e := m.message(m.owner, cmd)
	score := uint32(1)
	e.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: &cmd, ContextInfo: &waE2E.ContextInfo{ForwardingScore: &score}}}
	m.handle(e)
	if len(m.calls) > 0 || m.mail.count("inbox", "status='queued'") != 0 {
		t.Fatal("invalid confirmation")
	}
	if text := m.askGoogle(t, cmd); !strings.HasPrefix(text, "Sent to") {
		t.Fatal(text)
	}
	m.askGoogle(t, cmd)
	if len(m.calls) != 1 || m.calls[0] != "gmail.send_email" || m.profile != "job@example.com" || m.args["to"] != "ada@example.org" || m.args["subject"] != "Test" || m.args["payload"].(params)["body"].(params)["content"] != "Hello Ada" {
		t.Fatal("sent wrong message")
	}
}

func TestGoogleMailExpiryAndFailure(t *testing.T) {
	m := newGoogleMock(t)
	for _, arg := range []string{"a@example.org,b@example.org | cc | hi", "a@example.org | test\nBcc: other@example.org | msg", "No address | hello | body"} {
		if text := m.askGoogle(t, "/email "+arg); text != emailUsage {
			t.Fatal(text)
		}
	}
	makePreview := func() string { return confirmCommand(t, m.askGoogle(t, "/email a@example.org | Lunch | Can we meet?")) }
	cmd := makePreview()
	m.google.expire(time.Now().Add(6 * time.Minute))
	m.askGoogle(t, cmd)
	cmd = makePreview()
	m.askGoogle(t, "/cancelmail")
	m.askGoogle(t, cmd)
	cmd = makePreview()
	m.send(m.owner, "/crab off")
	m.activateSolo(t)
	m.askGoogle(t, cmd)
	if len(m.calls) != 0 {
		t.Fatal("sent stale preview")
	}
	cmd = makePreview()
	m.fail = true
	if text := m.askGoogle(t, cmd); !strings.Contains(text, "Sent folder") {
		t.Fatal(text)
	}
	m.askGoogle(t, cmd)
	if len(m.calls) != 1 {
		t.Fatal("retried after unknown outcome")
	}
}

func TestGoogleSharedAndUnknownMembership(t *testing.T) {
	m := newGoogleMock(t)
	m.send(m.owner, "/gmail")
	j := m.get(t)
	m.unknown = true
	if r := m.googleRequest(t.Context(), j, &desk{}, "gmail", ""); r.text != googleSolo {
		t.Fatal("unverified")
	}
	m.unknown = false
	m.solo = false
	m.send(m.guest, "/cal")
	shared := m.get(t)
	if shared.room <= 0 {
		t.Fatal("expected shared")
	}
	for _, req := range []job{shared, j} {
		if r := m.googleRequest(t.Context(), req, &desk{}, "calendar", ""); r.text != googleSolo {
			t.Fatal("wrong audience")
		}
	}
	if len(m.calls) != 0 {
		t.Fatal("access without membership")
	}
}

func TestCalendarRange(t *testing.T) {
	now := stamp(t, "2027-03-13T12:00:00Z")
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	start, end, ok := calendarRange(now.In(loc), "tomorrow")
	if !ok || start.Day() != 14 || end.Sub(start) != 23*time.Hour {
		t.Fatal("DST", start, end)
	}
	start, end, ok = calendarRange(now, "next week")
	if !ok || start.Day() != 15 || end.Day() != 22 {
		t.Fatal("week", start, end)
	}
}

type googleAPIStub struct {
	multi, revoked bool
	invoked        int
}

func (a *googleAPIStub) call(ctx context.Context, method string, in params, out any) error {
	var raw string
	switch method {
	case "mcpServerStatus/list":
		tool := `{"inputSchema":{"properties":{"query":{}}}}`
		if a.multi {
			tool = `{"inputSchema":{"properties":{"link_id":{}}},"_meta":{"link_accounts":[{"profile_email":"one@example.com","link_id":"one"},{"profile_email":"two@example.com","link_id":"two"}]}}`
		}
		raw = `{"data":[{"name":"codex_apps","tools":{"gmail.search_emails":` + tool + `}}]}`
	case "mcpServer/tool/call":
		switch in["tool"] {
		case "gmail.get_profile":
			raw = `{"structuredContent":{"email":"one@example.com"}}`
		case "gmail.search_emails":
			a.invoked++
			if a.multi && in["arguments"].(params)["link_id"] != "two" {
				return errors.New("wrong link")
			}
			raw = `{"structuredContent":{"emails":[]}}`
		default:
			return errors.New("unexpected tool")
		}
	default:
		return errors.New("unexpected RPC")
	}
	return json.Unmarshal([]byte(raw), out)
}

func TestGoogleAccountBinding(t *testing.T) {
	for _, multi := range []bool{false, true} {
		a := &googleAPIStub{multi: multi}
		addr := "one@example.com"
		if multi {
			addr = "two@example.com"
		}
		call := func(email string) error {
			return callGoogle(t.Context(), a, "test", "gmail.search_emails", email, params{}, &struct{}{}, func() bool { return !a.revoked })
		}
		if err := call("other@example.com"); !errors.Is(err, googleDisconnected) {
			t.Fatal("unconnected account", err)
		}
		if err := call(addr); err != nil {
			t.Fatal(err)
		}
		a.revoked = true
		if err := call(addr); err == nil || a.invoked != 1 {
			t.Fatal("membership changed before call")
		}
	}
}

func TestGoogleNaturalLanguageLive(t *testing.T) {
	if os.Getenv("LIVE_TEST") != "1" {
		t.Skip()
	}
	m := newGoogleMock(t)
	if text := m.askGoogle(t, "Check my work Gmail for unread emails"); !strings.Contains(text, "Private snippet") || m.profile != "job@example.com" {
		t.Fatal("wrong inbox", text)
	}
	if text := m.askGoogle(t, "What's on my personal alternative calendar for tomorrow?"); !strings.Contains(text, "Dentist") || m.profile != "two@example.com" {
		t.Fatal("wrong calendar", text)
	}
	if text := m.askGoogle(t, "Email teagan@example.org to say I will be 5 minutes late for lunch."); !strings.Contains(text, "/send ") || !strings.Contains(text, "teagan@example.org") || len(m.calls) != 2 {
		t.Fatal("missing preview", text)
	}
}

func TestSelfGoogle(t *testing.T) {
	m := newGoogleMock(t)
	send := func(text string) { m.handle(selfNote(m.roomFixture, text)) }
	ask := func(text string) string { t.Helper(); send(text); return m.googleReply(t) }
	send("/crab on")
	if got := ask("/gmail"); !strings.Contains(got, "Private snippet") || m.profile != "one@example.com" {
		t.Fatal(got)
	}
	if got := m.askGoogle(t, "/gmail 1"); !strings.Contains(got, "List messages") {
		t.Fatal("group read self chat results", got)
	}
	if got := ask("/cal @alt tomorrow"); !strings.Contains(got, "Dentist") || m.profile != "two@example.com" {
		t.Fatal(got)
	}
	cmd := confirmCommand(t, ask("/email @work ada@example.org | Test | Hello"))
	m.askGoogle(t, cmd)
	quoted := selfNote(m.roomFixture, "")
	quoted.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: &cmd, ContextInfo: &waE2E.ContextInfo{QuotedMessage: &waE2E.Message{}}}}
	m.handle(quoted)
	if len(m.calls) != 2 || m.mail.count("inbox", "status='queued'") != 0 {
		t.Fatal("unexpected confirmation")
	}
	if got := ask(cmd); !strings.HasPrefix(got, "Sent to") || m.profile != "job@example.com" {
		t.Fatal(got)
	}
	ask(cmd)
	cmd = confirmCommand(t, ask("/email ada@example.org | Test | No"))
	send("/crab off")
	send("/crab on")
	ask(cmd)
	if len(m.calls) != 3 || m.calls[2] != "gmail.send_email" {
		t.Fatal(m.calls)
	}
}
