package main

import (
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"testing"
	"time"
)

func TestQueueTargetsOnlyLinkedAccount(t *testing.T) {
	phone := types.NewJID("123", types.DefaultUserServer)
	phone.Device = 3
	lid := types.NewJID("456", types.HiddenUserServer)
	b := bridge{client: &whatsmeow.Client{Store: &store.Device{ID: &phone, LID: lid}}, mail: testMail(t, t.TempDir())}
	prompt := "/gpt hello"
	m := &events.Message{Info: types.MessageInfo{ID: "one", Timestamp: time.Now(), MessageSource: types.MessageSource{IsFromMe: true, Chat: lid, Sender: phone.ToNonAD()}}, Message: &waE2E.Message{Conversation: &prompt}}
	b.handle(m)
	b.handle(m)
	m.Info.ID = "other"
	m.Info.Chat = types.NewJID("321", types.DefaultUserServer)
	b.handle(m)
	if b.mail.count("inbox", "1=1") != 1 || len(b.mail.incoming) != 1 {
		t.Fatal("missing or duplicate input")
	}
	j, _, err := b.mail.next(b.owner())
	if err != nil || j.to != phone.ToNonAD() || j.prompt != "hello" {
		t.Fatal("wrong reply address or prompt", err)
	}
}
