package main

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

func TestPhotoRoute(t *testing.T) {
	phone := types.NewJID("123", types.DefaultUserServer)
	group := types.NewJID("999", types.GroupServer)
	now := time.Now()
	caption := "Translate this into English"
	photo := &waE2E.ImageMessage{Caption: &caption}
	m := &events.Message{Info: types.MessageInfo{ID: "photo", Timestamp: now, MessageSource: types.MessageSource{IsFromMe: true, IsGroup: true, Sender: phone, Chat: group}}, Message: &waE2E.Message{ImageMessage: photo}}
	check := func(want bool) job {
		t.Helper()
		j, got := route(m, phone, types.EmptyJID, group, now)
		if got != want || got && (j.photo != photo || j.to != group || j.prompt == "") {
			t.Fatalf("unexpected route %v", got)
		}
		return j
	}
	if check(true).prompt != caption {
		t.Fatal("caption missing")
	}
	caption = ""
	check(true)
	if imageCaption != "🦀 Generated image" {
		t.Fatal("unexpected image prefix")
	}
	caption = imageCaption
	check(false)
	caption = "Translate"
	yes := true
	photo.ViewOnce = &yes
	check(false)
	photo.ViewOnce = nil
	photo.ContextInfo = &waE2E.ContextInfo{IsForwarded: &yes}
	check(false)
	photo.ContextInfo = nil
	m.IsViewOnce = true
	check(false)
	m.IsViewOnce = false
	m.Info.IsGroup = false
	m.Info.Chat = phone
	check(false)
	m.Info.IsGroup = true
	m.Info.Chat = group
	quote := &waE2E.ContextInfo{QuotedMessage: m.Message}
	m.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: &caption, ContextInfo: quote}}
	check(true)
	remote := "555@g.us"
	quote.RemoteJID = &remote
	check(false)
}

func TestReadResult(t *testing.T) {
	root := t.TempDir()
	id := "01a2c0f5-dd08-79c3-9f86-37dc5facb104"
	dir := filepath.Join(root, id)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 200, 150))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "exec-sample.png"), buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	events := `{"type":"thread.started","thread_id":"` + id + `"}
 {"type":"item.completed","item":{"type":"agent_message","text":"ignore","phase":"commentary"}}
 {"type":"item.completed","item":{"type":"tool_call","tool":"image_generation"}}
 {"type":"item.completed","item":{"type":"agent_message","text":"Done","phase":"final_answer"}}
 {"type":"turn.completed"}`
	r, err := parseReply([]byte(events), root, true)
	if err != nil || !bytes.Equal(r.picture, buf.Bytes()) {
		t.Fatal("expected generated image", err)
	}
	jpeg, img, err := preparePhoto(r.picture)
	if err != nil || len(jpeg) == 0 || len(img.GetJPEGThumbnail()) == 0 || img.GetWidth() != 200 || img.GetHeight() != 150 {
		t.Fatal("invalid upload", err)
	}
	for _, e := range []string{strings.ReplaceAll(events, id, "../../"), strings.ReplaceAll(events, "image_generation", "other")} {
		r, err = parseReply([]byte(e), root, true)
		if err != nil || r.picture != nil || r.text != "Done" {
			t.Fatal("untrusted image selected")
		}
	}
	if _, _, err := inspectPhoto([]byte("invalid")); err == nil {
		t.Fatal("invalid bytes accepted")
	}
	if _, err = parseReply([]byte(`{"type":"turn.started"}`), root, true); err == nil {
		t.Fatal("incomplete turn")
	}
}

func TestLivePicture(t *testing.T) {
	path := os.Getenv("PICTURE_TEST_RESULT")
	if path == "" {
		t.Skip()
	}
	events, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sample, err := parseReply(events, filepath.Join(os.Getenv("HOME"), ".codex", "generated_images"), true)
	if err != nil || len(sample.picture) == 0 {
		t.Fatal("no generated sample", err)
	}
	payload, _, err := preparePhoto(sample.picture)
	if err != nil {
		t.Fatal(err)
	}
	r, err := respond(context.Background(), nil, "What object is shown? Transcribe all text, then translate it into English. Answer in English.", payload, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, word := range []string{"boat", "bonjour", "42", "hello"} {
		if !strings.Contains(strings.ToLower(r.text), word) {
			t.Fatalf("Unexpected sample response %q", r.text)
		}
	}
	t.Log(r.text)
}
