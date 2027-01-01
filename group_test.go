package main

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

func TestPrivateGroup(t *testing.T) {
	phone := types.NewJID("123", types.DefaultUserServer)
	lid := types.NewJID("456", types.HiddenUserServer)
	other := types.NewJID("222", types.HiddenUserServer)
	group := types.NewJID("987", types.GroupServer)
	wrong := types.NewJID("999", types.GroupServer)
	g := &types.GroupInfo{JID: group, Participants: []types.GroupParticipant{{JID: lid}}}
	if !privateGroup(g, group, phone, lid) || privateGroup(g, wrong, phone, lid) {
		t.Fatal("group identity")
	}
	g.ParticipantCount = 2
	if privateGroup(g, group, phone, lid) {
		t.Fatal("participant count")
	}
	g.ParticipantCount = 0
	g.Participants = append(g.Participants, types.GroupParticipant{JID: other})
	if privateGroup(g, group, phone, lid) {
		t.Fatal("additional participant")
	}
	g.Participants = g.Participants[1:]
	if privateGroup(g, group, phone, lid) {
		t.Fatal("foreign participant")
	}
	now := time.Now()
	text := "What is 3 plus 4?"
	m := &events.Message{Info: types.MessageInfo{ID: "1", Timestamp: now, MessageSource: types.MessageSource{IsFromMe: true, IsGroup: true, Sender: lid, Chat: group}}, Message: &waE2E.Message{Conversation: &text}}
	check := func(ok bool) job {
		t.Helper()
		j, got := route(m, phone, lid, group, now)
		if got != ok || got && (j.to != group || j.account != phone) {
			t.Fatalf("route allowed=%v", got)
		}
		return j
	}
	if check(true).prompt != text {
		t.Fatal("prompt")
	}
	m.Info.Chat = wrong
	check(false)
	m.Info.Chat = group
	m.Info.Sender = other
	check(false)
	m.Info.Sender = lid
	m.Info.IsFromMe = false
	check(false)
	m.Info.IsFromMe = true
	text = "🦀 reply"
	check(false)
	text = "🤖 reply"
	check(false)
	text = "GPT · reply"
	check(false)
	text = "/reset"
	if !check(true).reset {
		t.Fatal("reset")
	}
	yes := true
	m.Message = &waE2E.Message{AudioMessage: &waE2E.AudioMessage{PTT: &yes}}
	if check(true).voice == nil {
		t.Fatal("voice")
	}
	m.Message.AudioMessage.ViewOnce = &yes
	check(false)
	m.Message.AudioMessage.ViewOnce = nil
	m.Info.IsGroup = false
	m.Info.Chat = phone
	check(false)
}
func TestVoice(t *testing.T) { testTranscription(t, false) }
func TestVoiceLong(t *testing.T) {
	if os.Getenv("VOICE_TEST_LONG") != "1" {
		t.Skip("Set VOICE_TEST_LONG=1 to benchmark a three-minute voice note")
	}
	testTranscription(t, true)
}

func testTranscription(t *testing.T, long bool) {
	sample := os.Getenv("VOICE_TEST_SAMPLE")
	if sample == "" {
		t.Skip()
	}
	ffmpeg, err := tool("ffmpeg")
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"-loglevel", "error"}
	if long {
		args = append(args, "-stream_loop", "-1")
	}
	args = append(args, "-i", sample, "-t", "180", "-c:a", "libopus", "-f", "ogg", "-")
	ogg, err := exec.CommandContext(t.Context(), ffmpeg, args...).Output()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	threads, err := voiceThreads(runtime.GOMAXPROCS(0))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	text := transcribe(ctx, ogg)
	t.Logf("Local decode and transcription with %d CPU threads took %s", threads, time.Since(start).Round(time.Millisecond))
	if !strings.Contains(text, "fellow Americans") {
		t.Fatal("transcription failed")
	}
}

func queuedVoice(t *testing.T, solo bool) (*roomFixture, job) {
	t.Helper()
	f := newRoomFixture(t)
	from := f.guest
	if solo {
		f.activateSolo(t)
		from = f.lid
	} else {
		f.send(f.owner, "/crab on")
		if err := f.mail.flush(t.Context(), func(context.Context, delivery) bool { return true }); err != nil {
			t.Fatal(err)
		}
	}
	m := f.message(from, "")
	m.Info.PushName = "Rin"
	yes, seconds, earlier, url := true, uint32(17), "earlier", "private"
	m.Message = &waE2E.Message{AudioMessage: &waE2E.AudioMessage{
		PTT: &yes, Seconds: &seconds, URL: &url, MediaKey: []byte("private"),
		ContextInfo: &waE2E.ContextInfo{StanzaID: &earlier},
	}}
	f.handle(m)
	return f, f.get(t)
}

func voiceQuote(t *testing.T, item delivery, id string, sender types.JID) string {
	t.Helper()
	msg, err := item.textMessage()
	text := msg.GetExtendedTextMessage()
	ref := text.GetContextInfo()
	audio := ref.GetQuotedMessage().GetAudioMessage()
	if err != nil || item.kind != "transcript" || ref.GetStanzaID() != id || ref.GetParticipant() != sender.String() {
		t.Fatal("transcript must reply to the original speaker's voice note", err)
	}
	if !audio.GetPTT() || audio.GetSeconds() != 17 || audio.GetURL() != "" || audio.MediaKey != nil || audio.ContextInfo != nil {
		t.Fatal("expected only a voice note preview")
	}
	if !isBridgeReply(text.GetText()) {
		t.Fatal("transcript could re-enter the inbox")
	}
	return strings.TrimPrefix(text.GetText(), replyPrefix)
}

func TestVoiceEchoBeforeAnswer(t *testing.T) {
	t.Setenv("CRAB_TRANSCRIPTS", "1")
	f, j := queuedVoice(t, false)
	j.prompt = "明天几点出发？\r\n八点吗？"
	f.mail.reaction(j, "⚙️")
	for range 2 {
		if err := f.mail.echoVoice(t.Context(), &j); err != nil {
			t.Fatal(err)
		}
	}
	if len(j.echoIDs) != 1 || f.mail.count("outgoing", "1=1") != 1 {
		t.Fatal("missing or repeated echo")
	}
	if err := f.mail.flush(t.Context(), func(_ context.Context, item delivery) bool {
		body := voiceQuote(t, item, j.id, f.guest)
		if item.j.outID != j.echoIDs[0] || item.j.to != j.to || item.j.sender != j.sender || item.j.id != j.id || item.final != "-" || body != "Transcript · Rin\n> 明天几点出发？\n> 八点吗？" {
			t.Fatal("wrong transcript or destination")
		}
		f.send(f.owner, replyPrefix+body)
		return true
	}); err != nil {
		t.Fatal(err)
	}
	checkReaction(t, f.mail, j, "⚙️")
	if f.mail.count("inbox", "status='running'") != 1 || f.mail.count("inbox", "status='queued'") != 0 || f.mail.count("transcript", "1=1") != 0 {
		t.Fatal("echo finished or restarted the job")
	}
	d := f.mail.openDesk(j)
	d.pending = &changes{}
	d.capture(j, nil)
	answer := say("Tomorrow at 8.")
	answer.entry = d.pending.entry
	answer.entry.complete(answer)
	if err := f.mail.deliver(j, answer, 0); err != nil {
		t.Fatal(err)
	}
	if f.mail.count("transcript", "kind='voice' AND answer=?", answer.text) != 1 || f.mail.count("outgoing", "target=? AND final='✅'", j.id) != 1 {
		t.Fatal("lost answer or duplicate transcript")
	}
	if err := f.mail.flush(t.Context(), func(_ context.Context, item delivery) bool {
		msg, err := item.textMessage()
		if err != nil || msg.GetConversation() != replyPrefix+answer.text {
			t.Fatal("expected a separate, ordinary answer", err)
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	follow := job{account: j.account, to: j.to, room: j.room, seq: j.seq + 1, reply: &waE2E.ContextInfo{StanzaID: &j.echoIDs[0]}}
	if _, err := d.resolveReply(t.Context(), &follow); err != nil || len(d.history) != 1 || !strings.Contains(d.history[0].Question, j.prompt) || !strings.Contains(d.history[0].Question, "earlier user message") {
		t.Fatal("echo was not linked to the voice note", err)
	}
}

func TestVoiceEchoSoloAndCancellation(t *testing.T) {
	t.Setenv("CRAB_TRANSCRIPTS", "0")
	f, j := queuedVoice(t, true)
	if err := f.mail.echoVoice(t.Context(), &j); err != nil || len(j.echoIDs) != 0 {
		t.Fatal("echoed failed recognition", err)
	}
	j.prompt = strings.Repeat("long 語", 1100)
	if err := f.mail.echoVoice(t.Context(), &j); err != nil {
		t.Fatal(err)
	}
	var heard string
	if err := f.mail.flush(t.Context(), func(_ context.Context, item delivery) bool {
		body := voiceQuote(t, item, j.id, f.lid)
		if item.j.to != j.to || item.j.room != 0 || !strings.HasPrefix(body, "Transcript\n> ") || len([]rune(body)) > 3800 {
			t.Fatal("incorrect solo transcript")
		}
		heard += strings.TrimPrefix(body, "Transcript\n> ")
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if heard != j.prompt || len(j.echoIDs) < 2 {
		t.Fatal("long transcript was truncated")
	}
	f, j = queuedVoice(t, false)
	j.prompt = "should not be sent"
	f.send(f.owner, "/crab off")
	if err := f.mail.echoVoice(t.Context(), &j); err != nil || len(j.echoIDs) != 0 {
		t.Fatal("echoed a disabled group's message", err)
	}
}
