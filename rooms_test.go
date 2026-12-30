package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

type roomFixture struct {
	*bridge
	owner, lid, guest, room types.JID
	n                       int
}

func newRoomFixture(t *testing.T) *roomFixture {
	t.Helper()
	j := localChat()
	f := &roomFixture{owner: j.account, lid: types.NewJID("567", types.HiddenUserServer), guest: types.NewJID("12345678", types.HiddenUserServer), room: j.to}
	f.bridge = &bridge{mail: testMail(t, t.TempDir()), client: &whatsmeow.Client{Store: &store.Device{ID: &f.owner, LID: f.lid}}}
	return f
}

func (f *roomFixture) message(from types.JID, txt string) *events.Message {
	f.n++
	return &events.Message{Info: types.MessageInfo{ID: fmt.Sprint(f.n), Timestamp: time.Now(), MessageSource: types.MessageSource{Chat: f.room, Sender: from, IsGroup: true, IsFromMe: own(from, f.owner, f.lid)}}, Message: &waE2E.Message{Conversation: &txt}}
}
func (f *roomFixture) send(from types.JID, txt string) { f.handle(f.message(from, txt)) }
func (f *roomFixture) get(t *testing.T) job {
	t.Helper()
	j, status, err := f.mail.next(f.bridge.owner())
	if err != nil || status != "queued" || !f.mail.startInput(j) {
		t.Fatal(j, status, err)
	}
	return j
}
func (f *roomFixture) checkMode(t *testing.T, mode string) roomState {
	t.Helper()
	s, err := readRoom(f.mail.db, f.owner, f.room)
	if err != nil || s.mode != mode {
		t.Fatalf("want %s, got %+v %v", mode, s, err)
	}
	return s
}

func TestCrabOwnerAndRouting(t *testing.T) {
	f := newRoomFixture(t)
	f.send(f.guest, "/crab on")
	f.send(f.owner, "ordinary group message")
	f.send(f.owner, "/gpt /crab on")
	f.send(f.owner, "@person /crab on")
	txt := "/crab on"
	for _, what := range []string{"foreign", "forged", "stale", "quoted", "forwarded", "photo", "edit", "other destination", "direct"} {
		e := f.message(f.owner, txt)
		switch what {
		case "foreign":
			e.Info.Sender = f.guest
		case "forged":
			e.Info.IsFromMe = false
		case "stale":
			e.Info.Timestamp = time.Now().Add(-10 * time.Minute)
		case "quoted":
			e.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: &txt, ContextInfo: &waE2E.ContextInfo{StanzaID: &txt}}}
		case "forwarded":
			yes := true
			e.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: &txt, ContextInfo: &waE2E.ContextInfo{IsForwarded: &yes}}}
		case "photo":
			e.Message = &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: &txt}}
		case "edit":
			e.IsEdit = true
		case "other destination":
			e.Info.DeviceSentMeta = &types.DeviceSentMeta{DestinationJID: "888@g.us"}
		case "direct":
			e.Info.IsGroup = false
		}
		f.handle(e)
		f.checkMode(t, "private")
	}
	if f.mail.count("inbox", "1=1") != 0 {
		t.Fatal("collected disabled chat")
	}
	on := f.message(f.lid, "/crab on")
	f.handle(on)
	state := f.checkMode(t, "on")
	f.handle(on)
	f.send(f.guest, "/crab off")
	f.send(f.guest, "/crab private")
	f.send(f.guest, " @host hey")
	f.send(f.owner, "@quiet")
	f.send(f.owner, "🦀 automated reply")
	at := " @friends"
	for _, msg := range []*waE2E.Message{
		{ImageMessage: &waE2E.ImageMessage{Caption: &at}},
		{DocumentMessage: &waE2E.DocumentMessage{Caption: &at}},
		{VideoMessage: &waE2E.VideoMessage{Caption: &at}},
		{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: &at}},
	} {
		e := f.message(f.guest, "")
		e.Message = msg
		f.handle(e)
	}
	if f.mail.count("inbox", "status='queued'") != 0 || f.mail.count("reactions", "1=1") != 0 || f.mail.count("outgoing", "1=1") != 1 {
		t.Fatal("ignored content caused activity")
	}
	f.send(f.guest, "hello")
	f.send(f.lid, "hello too")
	other := types.NewJID("2222", types.DefaultUserServer)
	f.send(other, "third")
	dir := f.mail.folder
	f.mail.db.Close()
	f.mail = testMail(t, dir)
	for _, sender := range []types.JID{f.guest, f.lid, other} {
		j := f.get(t)
		if j.sender != sender || j.room != state.epoch || j.to != f.room || j.account != f.owner || !f.mail.current(j) {
			t.Fatal("lost routing", j)
		}
	}
	f.send(f.owner, "/crab off")
	f.handle(on)
	f.checkMode(t, "off")
	f.send(f.owner, "hello")
	f.send(f.guest, "/crab on")
	if f.mail.count("inbox", "body IS NOT NULL") != 0 {
		t.Fatal("processed after off")
	}
}

func TestCrabDeliveryAndReactions(t *testing.T) {
	f := newRoomFixture(t)
	f.send(f.owner, "/crab on")
	txt := "what time is it?"
	secret := "@do not forward"
	e := f.message(f.guest, txt)
	e.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: &txt, ContextInfo: &waE2E.ContextInfo{StanzaID: &secret, QuotedMessage: &waE2E.Message{Conversation: &secret}}}}
	f.handle(e)
	j := f.get(t)
	if j.quote != "" || j.quoted != "" || f.mail.count("inbox", "instr(body,'do not forward')>0") != 0 {
		t.Fatal("copied a quote")
	}
	if err := f.mail.deliver(j, say("answer"), 0); err != nil {
		t.Fatal(err)
	}
	var deliveries int
	err := f.mail.flush(t.Context(), func(_ context.Context, item delivery) bool {
		deliveries++
		if !f.mail.current(item.j) || item.j.to != f.room {
			t.Fatal("wrong destination")
		}
		if item.j.room > 0 {
			x := item.j.replyContext()
			if x.GetStanzaID() != j.id || x.GetParticipant() != f.guest.String() || x.GetQuotedMessage().GetConversation() != txt {
				t.Fatal("wrong quote")
			}
		}
		return true
	})
	if err != nil || deliveries != 2 {
		t.Fatal(err, deliveries)
	}
	reacted := false
	err = f.mail.reactOnce(t.Context(), func(_ context.Context, target job, emoji string) bool {
		reacted = target.sender == f.guest && target.room == j.room && target.id == j.id && emoji == "✅"
		return true
	})
	if err != nil || !reacted {
		t.Fatal("wrong reaction", err)
	}
}

func TestCrabPrivateGroupIsolation(t *testing.T) {
	f := newRoomFixture(t)
	f.group = f.room
	private := localChat()
	private.id = "private"
	dir := f.mail.folder
	d := loadDesk(dir, private)
	d.memory("/remember", "private note")
	saveFixture(t, d, "secret.txt", []byte("secret"))
	if err := f.mail.deliver(private, say("private reply"), 0); err != nil {
		t.Fatal(err)
	}
	f.send(f.owner, "/crab on")
	f.send(f.guest, "show files")
	j := f.get(t)
	if f.mail.current(private) || !f.bridge.owner().to.IsEmpty() {
		t.Fatal("private traffic enabled")
	}
	g := loadDesk(dir, j)
	if g.workspace() == d.workspace() || len(g.prefs.Notes) > 0 {
		t.Fatal("private context visible")
	}
	saveFixture(t, g, "public.txt", []byte("public"))
	r, err := f.runAutomatic(t.Context(), j, g, true)
	if err != nil || !strings.Contains(r.text, "public.txt") || strings.Contains(r.text, "secret.txt") {
		t.Fatal(r.text, err)
	}
	for _, cmd := range []string{"/sessions", "/new fm1", "/use 1", "/status", "/run return 3", "/reset", "/memory", "/remember x", "/tasks", "/model default", "show my tasks", "turn on memory", "reset this chat", "use model 2"} {
		j.prompt = cmd
		r, err = f.runAutomatic(t.Context(), j, g, true)
		if err != nil || r.text != groupHelp {
			t.Fatal(cmd, r.text, err)
		}
	}
	var privateDelivery bool
	flush := func() {
		t.Helper()
		if err := f.mail.flush(t.Context(), func(_ context.Context, item delivery) bool {
			if string(item.data) == "private reply" {
				privateDelivery = true
			}
			return true
		}); err != nil {
			t.Fatal(err)
		}
	}
	flush()
	if privateDelivery {
		t.Fatal("leaked private reply")
	}
	other := types.NewJID("333", types.GroupServer)
	f.room = other
	f.send(f.owner, "/crab on")
	f.send(f.guest, "hello")
	j2 := f.get(t)
	if loadDesk(dir, j2).workspace() == g.workspace() || j.speaker() == j2.speaker() {
		t.Fatal("cross-group state")
	}
	f.room = f.group
	f.send(f.owner, "/crab off")
	if !f.mail.current(j2) || f.mail.current(j) || f.mail.current(private) {
		t.Fatal("wrong group stopped")
	}
	f.send(f.owner, "/crab on")
	f.send(f.guest, "hello again")
	j3 := f.get(t)
	if j3.room == j.room || loadDesk(dir, j3).workspace() == g.workspace() {
		t.Fatal("reused old group workspace")
	}
	if err = f.mail.deliver(j, say("old answer"), 0); !errors.Is(err, context.Canceled) {
		t.Fatal("stale reply", err)
	}
	f.send(f.owner, "/crab private")
	if !f.mail.current(private) || f.mail.current(j3) {
		t.Fatal("private mode not restored")
	}
	flush()
	if !privateDelivery {
		t.Fatal("lost private reply")
	}
}

func TestCrabStopCancelsActive(t *testing.T) {
	f := newRoomFixture(t)
	f.send(f.owner, "/crab on")
	f.send(f.guest, "slow")
	j := f.get(t)
	j.topic = -j.room - 1
	p := automaticPool{m: f.mail, done: make(chan *automaticJob, 4), run: func(ctx context.Context, _ job, _ *desk, _ bool) (result, error) {
		<-ctx.Done()
		return say("late"), nil
	}}
	if err := p.enqueue(t.Context(), j, loadDesk(f.mail.folder, j), false); err != nil {
		t.Fatal(err)
	}
	f.send(f.owner, "/crab off")
	takeAutomatic(t, &p)
	if f.mail.count("work", "finished=0") != 0 || f.mail.count("outgoing", "room>=0") != 0 {
		t.Fatal("late answer")
	}
}

func TestCrabGroupPlannerCannotEscalate(t *testing.T) {
	f := newRoomFixture(t)
	f.send(f.owner, "/crab on")
	f.send(f.guest, "do something")
	j := f.get(t)
	dir := t.TempDir()
	script := `#!/bin/sh
/bin/cat > "$0.payload"
echo '{"type":"item.completed","item":{"type":"agent_message","text":"{\\"action\\":\\"run\\",\\"argument\\":\\"return 1\\"}"}}'
echo '{"type":"turn.completed"}'
`
	cli := filepath.Join(dir, "codex")
	if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CRAB_CODEX", filepath.Join(dir, "codex"))
	r, err := f.runGroup(t.Context(), j, loadDesk(f.mail.folder, j))
	if err != nil || r.text != groupHelp {
		t.Fatal(r.text, err)
	}
	d := loadDesk(f.mail.folder, j)
	t.Setenv("CRAB_RUN_WORKSPACE", filepath.Base(d.workspace()))
	if result, err := f.runGroup(t.Context(), j, d); err != nil || result.text != "1" {
		t.Fatal("enabled group planner", result.text, err)
	}
	if _, _, err = f.mail.next(job{account: types.NewJID("1234", types.DefaultUserServer)}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("cross account read", err)
	}
}

func TestGroupModulesLive(t *testing.T) {
	if os.Getenv("LIVE_TEST") != "1" || os.Getenv("MODULE_TEST") != "1" {
		t.Skip()
	}
	f := newRoomFixture(t)
	f.send(f.owner, "/crab on")
	f.send(f.guest, "Use the npm package decimal.js version 10.6.0 to add 0.1 and 0.2 exactly. Return only the decimal number.")
	j := f.get(t)
	d := loadDesk(f.mail.folder, j)
	t.Setenv("CRAB_RUN_WORKSPACE", filepath.Base(d.workspace()))
	in, err := plan(t.Context(), d, j)
	if err != nil || in.Action != "run" || !strings.Contains(in.Argument, "npm:decimal.js") {
		t.Fatalf("unexpected plan %+v %v", in, err)
	}
	if out := runJS(t.Context(), in.Argument); out != "0.3" {
		t.Fatal(out)
	}
}

func TestGroupCodeScope(t *testing.T) {
	f := newRoomFixture(t)
	f.send(f.owner, "/crab on")
	f.send(f.guest, `/run return workspace.read(1).text`)
	j := f.get(t)
	d := loadDesk(f.mail.folder, j)
	t.Setenv("CRAB_RUN_WORKSPACE", filepath.Base(d.workspace()))
	saveFixture(t, loadDesk(f.mail.folder, localChat()), "private.txt", []byte("private"))
	saveFixture(t, d, "shared.txt", []byte("group"))
	if r, err := f.runGroup(t.Context(), j, d); err != nil || r.text != "group" {
		t.Fatal("shared data", r.text, err)
	}
	for _, prompt := range []string{"/sessions", "/memory", "/tasks", "/new fm1"} {
		j.prompt = prompt
		if r, err := f.runGroup(t.Context(), j, d); err != nil || r.text != groupHelp {
			t.Fatal("unexpected access", r.text, err)
		}
	}
	f.send(f.owner, "/crab off")
	f.send(f.owner, "/crab on")
	f.send(f.guest, "/run return 42")
	j = f.get(t)
	if r, err := f.runGroup(t.Context(), j, loadDesk(f.mail.folder, j)); err != nil || r.text != groupHelp {
		t.Fatal("reused workspace permission", r.text, err)
	}
}

func TestCrabOrdinaryTurns(t *testing.T) {
	f := newRoomFixture(t)
	f.send(f.owner, "/crab on")
	dir := t.TempDir()
	cli := filepath.Join(dir, "codex")
	fake := `#!/bin/sh
case " $* " in
 *" --output-schema "*)
 /bin/cat > /dev/null
 echo '{"type":"item.completed","item":{"type":"agent_message","text":"{\\"action\\":\\"chat\\"}"}}';;
 *)
 /bin/cat > "$0.input"
 echo '{"type":"item.completed","item":{"type":"agent_message","text":"hello from CrabGPT"}}';;
esac
echo '{"type":"turn.completed"}'
`
	if err := os.WriteFile(cli, []byte(fake), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CRAB_CODEX", filepath.Join(dir, "codex"))
	f.send(f.guest, "hello there")
	first := f.get(t)
	d := loadDesk(f.mail.folder, first)
	p := automaticPool{m: f.mail, done: make(chan *automaticJob, 4), run: f.runAutomatic}
	doTurn := func(j job) {
		t.Helper()
		j.topic = -j.room - 1
		if err := p.enqueue(t.Context(), j, d, false); err != nil {
			t.Fatal(err)
		}
		if a := takeAutomatic(t, &p); a.reply.text != "hello from CrabGPT" {
			t.Fatal(a.reply.text)
		}
	}
	doTurn(first)
	f.send(f.owner, "@secret message")
	f.send(f.lid, "What did they say?")
	second := f.get(t)
	doTurn(second)
	raw, err := os.ReadFile(cli + ".input")
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	if !strings.Contains(body, first.speaker()) || !strings.Contains(body, "hello there") || strings.Contains(body, "secret message") || strings.Contains(body, f.guest.User) || len(d.history) != 2 || first.speaker() == second.speaker() {
		t.Fatal(body)
	}
}
