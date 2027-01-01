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
	solo, unknown           bool
	owner, lid, guest, room types.JID
	n                       int
}

func newRoomFixture(t *testing.T) *roomFixture {
	t.Helper()
	j := localChat()
	f := &roomFixture{owner: j.account, lid: types.NewJID("567", types.HiddenUserServer), guest: types.NewJID("12345678", types.HiddenUserServer), room: j.to}
	f.bridge = &bridge{mail: testMail(t, t.TempDir()), client: &whatsmeow.Client{Store: &store.Device{ID: &f.owner, LID: f.lid}}}
	f.ctx = t.Context()
	f.groupInfo = func(ctx context.Context, id types.JID) (*types.GroupInfo, error) {
		if f.unknown {
			return nil, context.DeadlineExceeded
		}
		g := &types.GroupInfo{JID: id, Participants: []types.GroupParticipant{{JID: f.lid}}}
		if !f.solo {
			g.Participants = append(g.Participants, types.GroupParticipant{JID: f.guest})
		}
		return g, nil
	}
	return f
}

func (f *roomFixture) activateSolo(t *testing.T) {
	t.Helper()
	f.solo = true
	f.send(f.owner, "/crab on")
	f.checkMode(t, "private")
	if err := f.mail.flush(t.Context(), func(_ context.Context, item delivery) bool { return true }); err != nil {
		t.Fatal(err)
	}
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
	f.send(f.owner, "prefix /crab on")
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
	f.activateSolo(t)
	private := localChat()
	private.id = "private"
	dir := f.mail.folder
	d := loadDesk(dir, private)
	d.memory("/remember", "private note")
	saveFixture(t, d, "secret.txt", []byte("secret"))
	if err := f.mail.deliver(private, say("private reply"), 0); err != nil {
		t.Fatal(err)
	}
	f.solo = false
	f.send(f.guest, "show files")
	j := f.get(t)
	if f.mail.current(private) || len(f.activeGroups(false)) != 0 {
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
	for _, cmd := range []string{"/sessions", "/new fm1", "/use 1", "/status", "/run return 3", "/reset", "/memory off", "/forget all", "turn on memory", "reset this chat"} {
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
	f.room = private.to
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
	f.solo = true
	f.handle(&events.GroupInfo{JID: f.room, Timestamp: time.Now(), Leave: []types.JID{f.guest}})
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
	for _, prompt := range []string{"/sessions", "/memory off", "/new fm1"} {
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

func TestSoloActivationFollowsMembership(t *testing.T) {
	f := newRoomFixture(t)
	f.solo = true
	f.send(f.owner, "not activated")
	f.unknown = true
	f.send(f.owner, "/crab on")
	if len(f.activeGroups(true)) != 0 || f.mail.count("inbox", "1=1") != 0 {
		t.Fatal("unverified activation")
	}
	f.unknown = false
	f.activateSolo(t)
	first := f.checkMode(t, "private")
	f.send(f.owner, "/crab on")
	f.send(f.guest, "forged")
	if first.epoch == 0 || first.epoch != f.checkMode(t, "private").epoch {
		t.Fatal("unstable solo activation")
	}
	f.send(f.lid, "first project")
	one := f.get(t)
	f.room = types.NewJID("7733", types.GroupServer)
	f.activateSolo(t)
	f.send(f.owner, "second project")
	two := f.get(t)
	if one.room != 0 || two.room != 0 || one.prompt != "first project" || two.prompt != "second project" ||
		len(f.activeGroups(false)) != 2 || loadDesk(f.mail.folder, one).workspace() == loadDesk(f.mail.folder, two).workspace() {
		t.Fatal("one-person groups crossed")
	}
	f.unknown = true
	f.send(f.owner, "unverified")
	f.checkMode(t, "private")
	f.send(f.owner, "/crab off")
	f.unknown = false
	f.handle(&events.GroupInfo{JID: f.room, Timestamp: time.Now(), Join: []types.JID{f.guest}})
	f.send(f.owner, "disabled")
	f.checkMode(t, "off")
	if f.mail.count("inbox", "status='queued'") != 0 || !f.mail.current(one) || f.mail.current(two) {
		t.Fatal("failed to isolate offline and disabled rooms")
	}
}

func TestSharedSettingsAndSchedules(t *testing.T) {
	f := newRoomFixture(t)
	f.send(f.owner, "/crab on")
	f.send(f.guest, "/remember Use metric units")
	j := f.get(t)
	now := time.Now()
	path := filepath.Join(f.mail.folder, "schedules.json")
	f.tasks = fakeSchedule(t, path, &now)
	d := loadDesk(f.mail.folder, j)
	d.models = []string{"test-one", "test-two"}
	ask := func(sender types.JID, q, want string) {
		t.Helper()
		req := j
		req.sender, req.prompt = sender, q
		r, err := f.runGroup(t.Context(), req, d)
		if err != nil || !strings.Contains(r.text, want) {
			t.Fatalf("%s got %q, %v", q, r.text, err)
		}
	}
	ask(f.guest, j.prompt, "Saved")
	ask(f.owner, "/memory", "Use metric units")
	ask(f.guest, "/model 2", "test-two")
	if saved := loadDesk(f.mail.folder, j); len(saved.prefs.Notes) != 1 || saved.prefs.Model != "test-two" {
		t.Fatal("settings lost")
	}
	ask(f.owner, "/forget 1", "Note removed")
	ask(f.guest, "/model default", "default")
	ask(f.guest, "Remind me in 20 minutes to stretch.", "Scheduled for this chat")
	ask(f.owner, "Show my tasks", "stretch")
	ask(f.owner, "Pause task 1", "Paused")
	ask(f.guest, "Resume task 1", "Resumed")
	ask(f.owner, "Remind me in 30 minutes to walk.", "Scheduled for this chat")
	ask(f.guest, "Cancel task 2", "Cancelled")
	s := fakeSchedule(t, path, &now)
	task := s.book.Tasks[0]
	if !task.belongs(j) || task.belongs(localChat()) || task.Room != j.room {
		t.Fatal("task lost its group")
	}
	if msg := s.manage(localChat(), "", intent{Action: "cancel_task", Argument: "1"}); strings.Contains(msg, "Cancelled") {
		t.Fatal("solo control of shared schedule")
	}
	s.allowed = func(_ context.Context, recipient job) bool { return f.mail.current(recipient) }
	s.generate = func(_ context.Context, t scheduledTask) (string, error) { return t.Spec.Body, nil }
	sent := 0
	s.send = func(_ context.Context, r job, id, body string) bool {
		if !task.belongs(r) || !strings.Contains(body, "stretch") {
			t.Error("unexpected delivery")
		}
		sent++
		return true
	}
	now = now.Add(21 * time.Minute)
	drain(t, s)
	if sent != 1 {
		t.Fatal("shared reminder not sent")
	}
	brief := intent{Action: "schedule", Task: &scheduleSpec{Kind: "briefing", Repeat: "weekdays", At: "07:00", Zone: "America/New_York", Body: "Newark forecast"}}
	if msg := s.manage(j, "", brief); !strings.Contains(msg, "Scheduled for this chat") {
		t.Fatal(msg)
	}
	f.send(f.owner, "/crab off")
	f.send(f.owner, "/crab on")
	f.send(f.owner, "new group")
	next := f.get(t)
	if next.room == j.room || s.book.Tasks[0].belongs(next) {
		t.Fatal("reused prior activation")
	}
	now = now.Add(7 * 24 * time.Hour)
	s.mail = f.mail
	drain(t, s)
	if sent != 1 || len(s.book.Tasks) != 0 {
		t.Fatal("stale scheduled task")
	}
}

func TestSharedJobsScopedByActivation(t *testing.T) {
	f := newRoomFixture(t)
	f.send(f.owner, "/crab on")
	f.send(f.guest, "In the background, compare train routes")
	j := f.get(t)
	if msg, ok := f.mail.jobCommand(j, "demo"); !ok || !strings.Contains(msg, "Queued job #1") {
		t.Fatal(msg)
	}
	other := j
	other.sender = f.owner
	other.prompt = "job status 1"
	if msg, ok := f.mail.jobCommand(other, ""); !ok || !strings.Contains(msg, "queued") {
		t.Fatal(msg)
	}
	if strings.Contains(f.mail.cancelJob(localChat(), 1), "Cancelled") {
		t.Fatal("wrong scope")
	}
	group := f.activeGroups(true)[0]
	f.mail.startWork(t.Context(), group, func(_ context.Context, w workItem) result {
		if w.j.room != j.room || w.j.sender != f.guest || w.j.to != j.to {
			t.Error("lost job owner")
		}
		return say("done")
	})
	waitForJobs(t, f.mail)
	if f.mail.count("outgoing", "room=? AND body=?", j.room, []byte("Job #1\ndone")) != 1 {
		t.Fatal("missing shared job result")
	}
	f.send(f.guest, "In the background, compare buses")
	if msg, ok := f.mail.jobCommand(f.get(t), ""); !ok || !strings.Contains(msg, "Queued job #2") {
		t.Fatal(msg)
	}
	other.prompt = "Cancel job 2"
	if msg, ok := f.mail.jobCommand(other, ""); !ok || !strings.Contains(msg, "Cancelled") {
		t.Fatal(msg)
	}
	if strings.Contains(f.mail.jobList(localChat(), 0), "#2") {
		t.Fatal("leaked job")
	}
}

type profileFixture struct {
	store.ContactStore
	sender  types.JID
	contact types.ContactInfo
	calls   int
	err     error
}

func (p *profileFixture) GetContact(_ context.Context, sender types.JID) (types.ContactInfo, error) {
	p.calls++
	if sender != p.sender {
		return types.ContactInfo{}, errors.New("unexpected sender")
	}
	return p.contact, p.err
}

func TestGroupProfileLookup(t *testing.T) {
	f := newRoomFixture(t)
	cache := &profileFixture{sender: f.guest, contact: types.ContactInfo{Found: true, PushName: "Rin Maple", FullName: "Confidential full", FirstName: "Confidential first", BusinessName: "Confidential business", RedactedPhone: "+1•••80"}}
	f.client.Store.Contacts = cache
	f.client.Store.PushName = "Alex"
	f.send(f.guest, "inactive")
	f.send(f.owner, "/crab on")
	direct := f.message(f.guest, "hello")
	direct.Info.PushName = "Current Name"
	f.handle(direct)
	if j := f.get(t); j.displayName != "Current Name" || cache.calls != 0 {
		t.Fatal("unnecessary lookup")
	}
	f.send(f.lid, "hello")
	if j := f.get(t); j.displayName != "Alex" || cache.calls != 0 {
		t.Fatal("wrong linked account profile")
	}
	cli := historyModel(t)
	f.send(f.guest, "Hi there")
	j := f.get(t)
	if j.displayName != "Rin Maple" || cache.calls != 1 {
		t.Fatal("missing profile fallback")
	}
	if _, err := f.runGroup(t.Context(), j, loadDesk(f.mail.folder, j)); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{".plan", ".answer"} {
		body, err := os.ReadFile(cli + suffix)
		if err != nil || !strings.Contains(string(body), "Rin Maple") || strings.Contains(string(body), "Confidential") || strings.Contains(string(body), "•••") || strings.Contains(string(body), f.guest.User) {
			t.Fatalf("invalid speaker metadata for %s", suffix)
		}
	}
	for _, profile := range []string{"", "Rin 202 555 0123", "-"} {
		cache.contact.PushName = profile
		f.send(f.guest, "hello")
		if j := f.get(t); j.displayName != "" || j.speaker() == "" {
			t.Fatal("invalid name replaced with private data")
		}
	}
	cache.contact.PushName = "Old Profile"
	cache.err = context.Canceled
	f.send(f.guest, "hello")
	if j := f.get(t); j.displayName != "" {
		t.Fatal("lookup failed open")
	}
}

func TestGroupDisplayNames(t *testing.T) {
	for _, name := range []string{"", "-", "12345678", "Alice +1 212 555 0193", "علي ١٢٣٤٥٦٧", "name@host", "Member-aaaaaabb", "A\nB", "a\u202eb", strings.Repeat("x", 49)} {
		if got := safeDisplayName(name); got != "" {
			t.Errorf("unsafe name %q", got)
		}
	}
	for _, name := range []string{"Zoë O’Neil", "小林", "Анна", "مريم", "Ari 🦀", "Jae-min", "Alex 2"} {
		if got := safeDisplayName("  " + name + " "); got != name {
			t.Errorf("lost name %q", name)
		}
	}
	f := newRoomFixture(t)
	f.send(f.owner, "/crab on")
	msg := func(from types.JID, name string) {
		m := f.message(from, "Hello")
		m.Info.PushName = name
		f.handle(m)
	}
	msg(f.guest, "Alex")
	msg(f.lid, "Alex")
	msg(f.guest, "Sam")
	msg(f.guest, "")
	msg(f.guest, "Sam 202-555-0179")
	dir := f.mail.folder
	f.mail.db.Close()
	f.mail = testMail(t, dir)
	first, second, renamed, missing, phone := f.get(t), f.get(t), f.get(t), f.get(t), f.get(t)
	if first.displayName != "Alex" || second.displayName != "Alex" || first.speaker() == second.speaker() ||
		renamed.displayName != "Sam" || first.speaker() != renamed.speaker() || missing.displayName != "" || phone.displayName != "" {
		t.Fatal("profile names changed group identity or leaked a number")
	}
	if renamed.attributed("text") != first.speaker()+" (\"Sam\") · text" || missing.attributed("text") != first.speaker()+" · text" {
		t.Fatal("incorrect speaker history")
	}
	if err := f.mail.deliver(first, say("ok"), 0); err != nil {
		t.Fatal(err)
	}
	f.send(f.owner, "/crab off")
	if f.mail.count("inbox", "display_name!=''") != 0 {
		t.Fatal("kept queued names after completion or cancellation")
	}
	f.activateSolo(t)
	msg(f.owner, "Solo")
	j := f.get(t)
	if j.speakerInfo() != nil || j.displayName != "" || j.attributed("text") != "text" {
		t.Fatal("name outside shared group")
	}
}

func TestGroupDisplayNameLive(t *testing.T) {
	if os.Getenv("LIVE_TEST") != "1" {
		t.Skip()
	}
	f := newRoomFixture(t)
	f.send(f.owner, "/crab on")
	msg := f.message(f.guest, "What is my WhatsApp display name? Reply with only that name.")
	const name = "Rin Maple"
	f.client.Store.Contacts = &profileFixture{sender: f.guest, contact: types.ContactInfo{Found: true, PushName: name}}
	f.handle(msg)
	j := f.get(t)
	d := loadDesk(f.mail.folder, j)
	r, err := f.runGroup(t.Context(), j, d)
	if err != nil || !strings.Contains(r.text, name) || strings.Contains(r.text, j.speaker()) || strings.Contains(r.text, f.guest.User) {
		t.Fatalf("unexpected display name response %q, %v", r.text, err)
	}
}

func TestGroupDeparture(t *testing.T) {
	for _, kind := range []string{"leave", "removed", "deleted", "delete chat"} {
		t.Run(kind, func(t *testing.T) {
			f, _ := cacheFixture(t)
			shared := kind == "leave" || kind == "deleted"
			if !shared {
				f.activateSolo(t)
			}
			f.send(f.owner, "question")
			j := f.get(t)
			j.topic = -j.room - 1
			d := f.mail.openDesk(j)
			insertTurns(t, d.archive, 2, "saved")
			if _, err := query(t.Context(), nil, "test", nil, requestOptions{cache: f.mail.cache, cacheKey: d.path, question: "test"}); err != nil {
				t.Fatal(err)
			}
			worker := f.mail.cache.idle[d.path]
			if worker == nil {
				t.Fatal("missing worker")
			}
			other := &chatWorker{}
			f.mail.cache.put("other", other, f.mail.cache.revision)
			s, err := newScheduler(filepath.Join(t.TempDir(), "test.json"), f.bridge)
			if err != nil {
				t.Fatal(err)
			}
			f.tasks = s
			task := scheduledTask{ID: 1, Account: j.account.String(), Group: j.to.String(), Room: j.room, Pending: "old"}
			if err = s.save(task, false); err != nil {
				t.Fatal(err)
			}
			unrelated := task
			unrelated.ID, unrelated.Group = 2, "1000@g.us"
			if err = s.save(unrelated, false); err != nil {
				t.Fatal(err)
			}
			reminder, cancel := context.WithCancel(t.Context())
			defer cancel()
			s.active[1] = &taskRun{cancel: cancel}
			started := make(chan struct{})
			pool := automaticPool{m: f.mail, done: make(chan *automaticJob, 4), run: func(ctx context.Context, _ job, _ *desk, _ bool) (result, error) {
				close(started)
				<-ctx.Done()
				return say("late reply"), nil
			}}
			if err = pool.enqueue(t.Context(), j, d, false); err != nil {
				t.Fatal(err)
			}
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("worker never started")
			}
			f.mail.submit(j, "", "background job")
			f.send(f.owner, "queued note")
			now := time.Now()
			f.unknown = true
			switch kind {
			case "leave":
				f.handle(&events.GroupInfo{JID: f.room, Timestamp: now, Leave: []types.JID{f.owner}})
			case "removed":
				f.handle(&events.GroupInfo{JID: f.room, Timestamp: now, Leave: []types.JID{f.lid}})
			case "deleted":
				f.handle(&events.GroupInfo{JID: f.room, Timestamp: now, Delete: &types.GroupDelete{Deleted: true}})
			case "delete chat":
				f.handle(&events.DeleteChat{JID: f.room, Timestamp: now})
			}
			takeAutomatic(t, &pool)
			f.checkMode(t, "off")
			if err = f.mail.deliver(j, say("late"), 0); !errors.Is(err, context.Canceled) {
				t.Fatal("late response survived departure", err)
			}
			f.mail.reaction(j, "late")
			if strings.HasPrefix(f.mail.submit(j, "", "late"), "Queued") {
				t.Fatal("late work survived departure")
			}
			if worker.cmd.ProcessState == nil || f.mail.cache.idle["other"] != other || f.mail.cache.idle[d.path] != nil {
				t.Fatal("incorrect process cleanup")
			}
			if reminder.Err() == nil || len(s.active) > 0 {
				t.Fatal("reminder still running")
			}
			restored, err := newScheduler(s.path, f.bridge)
			if err != nil || len(restored.book.Tasks) != 2 || !restored.book.Tasks[0].Paused || restored.book.Tasks[0].Pending != "" || restored.book.Tasks[1].Paused {
				t.Fatal("incorrect saved reminders", err)
			}
			if f.mail.count("work", "finished=0") != 0 || f.mail.count("inbox", "status!='done' OR body IS NOT NULL") != 0 || f.mail.count("outgoing", "1=1") != 0 || f.mail.count("reactions", "1=1") != 0 {
				t.Fatal("departure left queued traffic")
			}
			if f.mail.count("transcript", "1=1") != 2 {
				t.Fatal("departure erased history")
			}
			f.unknown = false
			f.send(f.owner, "ignore me")
			if f.mail.count("inbox", "status='queued'") != 0 {
				t.Fatal("auto-enabled after departure")
			}
			f.send(f.owner, "/crab on")
			if shared {
				if f.checkMode(t, "on").epoch == j.room {
					t.Fatal("reused shared activation")
				}
			} else {
				f.checkMode(t, "private")
			}
		})
	}
}

func TestGroupDepartureGuards(t *testing.T) {
	f := newRoomFixture(t)
	f.send(f.owner, "/crab on")
	now := time.Now()
	f.handle(&events.ClearChat{JID: f.room, Timestamp: now})
	f.handle(&events.DeleteChat{JID: f.room, Timestamp: now.Add(-time.Hour), FromFullSync: true})
	f.handle(&events.DeleteChat{JID: f.room, FromFullSync: true})
	f.handle(&events.DeleteChat{JID: f.owner, Timestamp: now})
	f.handle(&events.GroupInfo{JID: f.room, Leave: []types.JID{f.lid}, Timestamp: now.Add(-time.Minute)})
	f.handle(&events.GroupInfo{JID: f.room, Leave: []types.JID{f.guest}, Timestamp: now})
	f.checkMode(t, "on")
	lookupErr := errors.New("temporary failure")
	f.groupInfo = func(context.Context, types.JID) (*types.GroupInfo, error) { return nil, lookupErr }
	f.send(f.owner, "unavailable")
	f.checkMode(t, "on")
	lookupErr = fmt.Errorf("lookup: %w", whatsmeow.ErrNotInGroup)
	f.send(f.owner, "removed")
	f.checkMode(t, "off")
}
