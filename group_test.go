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
func TestVoice(t *testing.T)     { testTranscription(t, false) }
func TestVoiceLong(t *testing.T) { testTranscription(t, true) }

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
	t.Logf("Local decode and transcription with %d Whisper threads took %s", threads, time.Since(start).Round(time.Millisecond))
	if !strings.Contains(text, "fellow Americans") {
		t.Fatal("transcription failed")
	}
}
