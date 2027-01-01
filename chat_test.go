package main

import (
	"context"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"os"
	"strings"
	"testing"
	"time"
)

func TestFilter(t *testing.T) {
	phone := types.NewJID("123", types.DefaultUserServer)
	lid := types.NewJID("456", types.HiddenUserServer)
	other := types.NewJID("789", types.DefaultUserServer)
	now := time.Now()
	s := "hello"
	m := &events.Message{Info: types.MessageInfo{ID: "test", Timestamp: now, MessageSource: types.MessageSource{IsFromMe: true, Chat: phone, Sender: lid}}, Message: &waE2E.Message{Conversation: &s}}
	check := func(want bool) {
		t.Helper()
		j, ok := routeScoped(m, phone, lid, types.EmptyJID, now, 0, true)
		got := j.prompt
		if ok != want || (want && got != "hello") {
			t.Errorf("got %q, %t", got, ok)
		}
	}
	if _, ok := route(m, phone, lid, types.EmptyJID, now); ok {
		t.Fatal("self notes must default to off")
	}
	check(true)
	m.Info.Chat = other
	check(false)
	m.Info.Chat = lid
	check(true)
	m.Info.DeviceSentMeta = &types.DeviceSentMeta{DestinationJID: other.String()}
	check(false)
	m.Info.DeviceSentMeta = nil
	m.Info.Sender = other
	check(false)
	m.Info.Sender = phone
	m.Info.IsFromMe = false
	check(false)
	m.Info.IsFromMe = true
	m.Info.IsGroup = true
	check(false)
	m.Info.IsGroup = false
	m.Info.Timestamp = now.Add(-time.Hour)
	check(false)
	m.Info.Timestamp = now
	for _, s = range []string{"@ordinary note", "🦀 reply", "GPT · echo"} {
		check(false)
	}
	s = "hello"
	m.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: &s}}
	check(true)
}
func TestLive(t *testing.T) {
	if os.Getenv("LIVE_TEST") != "1" {
		t.Skip()
	}
	a, err := ask(context.Background(), nil, "What is 17 plus 25? Reply with the number only.")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(a, "42") {
		t.Fatal("unexpected reply")
	}
}

func TestSelfCode(t *testing.T) {
	t.Setenv("CRAB_MODULE_CACHE", t.TempDir())
	j := localChat()
	j.to = j.account
	d := loadDesk(t.TempDir(), j)
	for _, prompt := range []string{"/run return 42", "Run this code: return 42"} {
		msg, ok := replayMessage(job{account: j.account, to: j.to, id: "test"}, &waE2E.Message{Conversation: &prompt})
		if !ok {
			t.Fatal("self-chat command missed")
		}
		r, err := (&bridge{}).runAutomatic(t.Context(), msg, d, false)
		if err != nil || r.text != "42" {
			t.Fatal(r.text, err)
		}
	}
}
