package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

func TestQueueTargetsOnlyLinkedAccount(t *testing.T) {
	phone := types.NewJID("123", types.DefaultUserServer)
	phone.Device = 3
	lid := types.NewJID("456", types.HiddenUserServer)
	b := bridge{client: &whatsmeow.Client{Store: &store.Device{ID: &phone, LID: lid}}, mail: testMail(t, t.TempDir())}
	prompt := "/crab on"
	m := &events.Message{Info: types.MessageInfo{ID: "one", Timestamp: time.Now(), MessageSource: types.MessageSource{IsFromMe: true, Chat: lid, Sender: phone.ToNonAD()}}, Message: &waE2E.Message{Conversation: &prompt}}
	b.handle(m)
	prompt = "hello"
	m.Info.ID = "two"
	b.handle(m)
	b.handle(m)
	m.Info.ID = "other"
	m.Info.Chat = types.NewJID("321", types.DefaultUserServer)
	b.handle(m)
	if b.mail.count("inbox", "status='queued'") != 1 || len(b.mail.incoming) != 1 {
		t.Fatal("missing or duplicate input")
	}
	j, _, err := b.mail.next(b.owner())
	if err != nil || j.to != phone.ToNonAD() || j.prompt != "hello" {
		t.Fatal("wrong reply address or prompt", err)
	}
}

func selfNote(f *roomFixture, text string) *events.Message {
	m := f.message(f.lid, text)
	m.Info.IsGroup = false
	m.Info.Chat = f.lid
	return m
}

func TestSelfNoteMode(t *testing.T) {
	f := newRoomFixture(t)
	send := func(text string) { f.handle(selfNote(f, text)) }
	send("private before activation")
	on := selfNote(f, "/crab on")
	f.handle(on)
	f.handle(on)
	if active := f.activeChats(true); f.mail.count("outgoing", "1=1") != 1 || len(active) != 1 || !active[0].selfChat() {
		t.Fatal("duplicate notice or missing active self chat")
	}
	if err := f.mail.flush(t.Context(), func(_ context.Context, item delivery) bool {
		if item.j.to != f.owner || item.j.room != 0 || !strings.Contains(string(item.data), "/crab off") {
			t.Fatal("wrong activation notice")
		}
		send(replyPrefix + string(item.data))
		return true
	}); err != nil {
		t.Fatal(err)
	}
	dir := f.mail.folder
	f.mail.db.Close()
	f.mail = testMail(t, dir)
	send("@ personal reminder")
	quoted := selfNote(f, "")
	text, id := "/crab off", "earlier"
	quoted.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: &text, ContextInfo: &waE2E.ContextInfo{StanzaID: &id}}}
	f.handle(quoted)
	send("hello")
	send("follow-up")
	send("/reset")
	if f.mail.count("inbox", "status='queued'") != 3 {
		t.Fatal("unexpected queued messages")
	}
	for _, want := range []string{"hello", "follow-up", "/reset"} {
		j := f.get(t)
		if j.prompt != want || j.account != f.owner || j.to != f.owner || j.room != 0 || j.reset != (want == "/reset") || !j.plain() {
			t.Fatalf("wrong self routing for %q", want)
		}
	}
	off := selfNote(f, "/crab off")
	off.Info.Chat = f.owner
	f.handle(off)
	f.handle(on)
	send("private again")
	send("/recall private")
	if f.mail.count("inbox", "status='queued'") != 0 {
		t.Fatal("off must ignore notes and commands")
	}
	if f.mail.count("outgoing", "1=1") != 1 {
		t.Fatal("missing off acknowledgement")
	}
}

func TestSelfNoteAuthorization(t *testing.T) {
	f := newRoomFixture(t)
	yes := true
	id := "earlier"
	for _, c := range []*waE2E.ContextInfo{{StanzaID: &id}, {QuotedMessage: &waE2E.Message{}}, {IsForwarded: &yes}} {
		text := "/crab on"
		m := selfNote(f, text)
		m.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: &text, ContextInfo: c}}
		f.handle(m)
	}
	for _, edit := range []func(*events.Message){
		func(m *events.Message) { m.Info.IsFromMe = false },
		func(m *events.Message) { m.Info.Sender = f.guest },
		func(m *events.Message) { m.Info.Chat = f.guest },
		func(m *events.Message) {
			m.Info.DeviceSentMeta = &types.DeviceSentMeta{DestinationJID: f.guest.String()}
		},
		func(m *events.Message) { m.Info.Timestamp = time.Now().Add(-time.Hour) },
		func(m *events.Message) { m.IsEdit = true },
	} {
		m := selfNote(f, "/crab on")
		edit(m)
		f.handle(m)
	}
	f.handle(selfNote(f, "ordinary note"))
	if f.mail.count("inbox", "1=1") != 0 {
		t.Fatal("invalid control enabled self chat")
	}
	f.handle(selfNote(f, "/crab on"))
	for _, txt := range []string{"@skip", "  @quiet", replyPrefix + "answer", "🤖 old", "GPT · old"} {
		f.handle(selfNote(f, txt))
	}
	m := selfNote(f, "prior note")
	m.Info.Timestamp = time.Now().Add(-time.Minute)
	f.handle(m)
	m = selfNote(f, "other direct chat")
	m.Info.Chat = f.guest
	f.handle(m)
	m = selfNote(f, "other account")
	m.Info.IsFromMe = false
	m.Info.Sender = f.guest
	f.handle(m)
	m = selfNote(f, "")
	m.Message = &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{ContextInfo: &waE2E.ContextInfo{IsForwarded: &yes}}}
	f.handle(m)
	f.send(f.owner, "unactivated group")
	if f.mail.count("inbox", "status='queued'") != 0 {
		t.Fatal("self activation accepted ignored or unrelated messages")
	}
}

func TestSelfVoiceMode(t *testing.T) {
	f := newRoomFixture(t)
	yes := true
	voice := func() *events.Message {
		m := selfNote(f, "")
		m.Message = &waE2E.Message{AudioMessage: &waE2E.AudioMessage{PTT: &yes}}
		return m
	}
	f.handle(voice())
	f.handle(selfNote(f, "/crab on"))
	m := voice()
	m.Message.AudioMessage.ContextInfo = &waE2E.ContextInfo{IsForwarded: &yes}
	f.handle(m)
	m = voice()
	m.Message.AudioMessage.ViewOnce = &yes
	f.handle(m)
	m = voice()
	f.handle(m)
	j := f.get(t)
	if j.id != m.Info.ID || j.voice == nil || j.sender != f.lid || j.to != f.owner {
		t.Fatal("incorrect self voice route")
	}
	j.prompt = "voice test"
	if err := f.mail.echoVoice(t.Context(), &j); err != nil || len(j.echoIDs) != 1 {
		t.Fatal("self transcript missing", err)
	}
	if err := f.mail.flush(t.Context(), func(_ context.Context, item delivery) bool {
		if item.kind == "transcript" {
			msg, err := item.textMessage()
			text := msg.GetExtendedTextMessage()
			if err != nil || text.GetContextInfo().GetStanzaID() != j.id || !strings.Contains(text.GetText(), "> voice test") {
				t.Fatal("wrong voice reply")
			}
			echo := selfNote(f, "")
			echo.Message = msg
			f.handle(echo)
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	f.handle(selfNote(f, "/crab off"))
	f.handle(voice())
	if f.mail.count("inbox", "status='queued'") != 0 {
		t.Fatal("voice replay loop or off still enabled")
	}
}

func TestSelfAttachments(t *testing.T) {
	f := newRoomFixture(t)
	f.handle(selfNote(f, "/crab on"))
	for _, msg := range []*waE2E.Message{
		{DocumentMessage: &waE2E.DocumentMessage{}},
		{ImageMessage: &waE2E.ImageMessage{}},
		{AudioMessage: &waE2E.AudioMessage{}},
		{VideoMessage: &waE2E.VideoMessage{}},
	} {
		e := selfNote(f, "")
		e.Message = msg
		f.handle(e)
		j := f.get(t)
		if !j.selfChat() || j.plain() || (j.document != nil) != (msg.DocumentMessage != nil) || (j.photo != nil) != (msg.ImageMessage != nil) || (j.audio != nil) != (msg.AudioMessage != nil) || (j.video != nil) != (msg.VideoMessage != nil) {
			t.Fatal("wrong media route", j.id)
		}
	}
}

func TestSelfWorkspaceAndJobs(t *testing.T) {
	f := newRoomFixture(t)
	f.activateSolo(t)
	f.handle(selfNote(f, "/crab on"))
	f.handle(selfNote(f, "hello"))
	j := f.get(t)
	group := localChat()
	d := f.mail.openDesk(j)
	if d.workspace() == f.mail.openDesk(group).workspace() {
		t.Fatal("shared file workspace")
	}
	saveFixture(t, d, "self.txt", []byte("private"))
	j.prompt = "/run return workspace.read(1).text"
	if r, err := f.runAutomatic(t.Context(), j, d, false); err != nil || r.text != "private" {
		t.Fatal("self workspace", r.text, err)
	}
	s, err := newScheduler(t.TempDir()+"/tasks.json", f.bridge)
	if err != nil {
		t.Fatal(err)
	}
	in := intent{Action: "schedule", Task: &scheduleSpec{Kind: "reminder", Repeat: "once", At: "+20m", Body: "stretch"}}
	if got := s.manage(j, "", in); !strings.HasPrefix(got, "Scheduled") {
		t.Fatal(got)
	}
	if dest, ok := s.book.Tasks[0].recipient(); !ok || !dest.selfChat() {
		t.Fatal("wrong reminder destination")
	}
	if got := s.manage(group, "", intent{Action: "tasks"}); !strings.HasPrefix(got, "No scheduled") {
		t.Fatal(got)
	}
	if got := f.mail.submit(j, "", "Research"); !strings.HasPrefix(got, "Queued job") {
		t.Fatal(got)
	}
	if f.mail.jobList(j, 0) == f.mail.jobList(group, 0) {
		t.Fatal("shared job list")
	}
	if f.mail.count("reactions", "dest=?", f.owner.String()) == 0 {
		t.Fatal("missing progress reaction")
	}
	f.handle(selfNote(f, "/crab off"))
	if f.mail.current(j) || !f.mail.current(group) || f.mail.count("work", "finished=0") != 0 {
		t.Fatal("off did not stop self chat work independently")
	}
	if err := f.mail.flush(t.Context(), func(_ context.Context, item delivery) bool {
		if !item.j.selfChat() || item.j.room >= 0 || !f.mail.current(item.j) || !strings.Contains(string(item.data), "is off") {
			t.Fatal("invalid off delivery")
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}
}
