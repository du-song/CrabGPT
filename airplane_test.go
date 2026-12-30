package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

func TestAirplaneLanguage(t *testing.T) {
	for s, d := range map[string]time.Duration{
		"I’ll be on airplane for 4 hours":              4 * time.Hour,
		"I'll be on an airplane for 4hours.":           4 * time.Hour,
		"I'm on the plane for the next four hours":     4 * time.Hour,
		"Airplane mode on for 90 minutes":              90 * time.Minute,
		"text only for 4h30m":                          270 * time.Minute,
		"flight mode for 1.5 hours":                    90 * time.Minute,
		"pause attachments for 2 hours and 20 minutes": 140 * time.Minute,
	} {
		r := parseFlight(s)
		if r.action != "on" || r.duration != d {
			t.Error(s, r)
		}
	}
	for _, s := range []string{"@I'll be on airplane for 4 hours", "translate airplane mode for 4 hours", "what is airplane mode?", "resume attachments later", "I am not flying for 4 hours"} {
		if r := parseFlight(s); r.action != "" {
			t.Error(s, r)
		}
	}
	if parseFlight("airplane mode for 0 minutes").action != "help" || parseFlight("resume attachments").action != "off" || parseFlight("airplane mode status").action != "status" {
		t.Fatal("missing control")
	}
}

func TestAirplaneDelivery(t *testing.T) {
	f := newRoomFixture(t)
	f.activateSolo(t)
	j := localChat()
	j.id = "before"
	if err := f.mail.deliver(j, fileResult(attachment{"old.txt", []byte("older")}), 0); err != nil {
		t.Fatal(err)
	}
	before := time.Now().Unix()
	control := f.message(f.lid, "I’ll be on airplane for 4 hours")
	f.handle(control)
	until, err := flightUntil(f.mail.db, j.account)
	if err != nil || until < before+14400 || until > time.Now().Unix()+14400 || !textFirst(f.mail.withReplySkill(t.Context(), j)) {
		t.Fatal(until, err)
	}
	j.id = "photo"
	if err = f.mail.deliver(j, result{picture: []byte("photo")}, 0); err != nil {
		t.Fatal(err)
	}
	j.id = "both"
	if err = f.mail.deliver(j, result{text: "Here's the summary", file: attachment{"notes.txt", []byte("new")}}, 0); err != nil {
		t.Fatal(err)
	}
	j.id = "ordinary"
	if err = f.mail.deliver(j, say("hello"), 0); err != nil {
		t.Fatal(err)
	}
	var sent []delivery
	flush := func() {
		t.Helper()
		if err := f.mail.flush(t.Context(), func(_ context.Context, d delivery) bool { sent = append(sent, d); return true }); err != nil {
			t.Fatal(err)
		}
	}
	flush()
	if len(sent) != 6 || sent[0].name != "old.txt" || !strings.Contains(string(sent[1].data), "favor text") || sent[2].kind != "photo" || sent[3].name != "notes.txt" || string(sent[4].data) != "Here's the summary" || string(sent[5].data) != "hello" {
		t.Fatal("airplane mode interfered with delivery", sent)
	}
	if f.mail.count("outgoing", "1=1") != 0 {
		t.Fatal("unexpected backlog")
	}
	dir := f.mail.folder
	f.mail.db.Close()
	f.mail = testMail(t, dir)
	if !textFirst(f.mail.withReplySkill(t.Context(), j)) {
		t.Fatal("preference lost on restart")
	}
	f.send(f.owner, "airplane mode status")
	flush()
	if len(sent) != 7 || !strings.Contains(string(sent[6].data), "favor text") {
		t.Fatal("missing status")
	}
	_, err = f.mail.db.Exec("UPDATE service SET value=unixepoch()-1 WHERE key=?", "airplane:"+j.account.String())
	if err != nil {
		t.Fatal(err)
	}
	f.handle(control)
	flush()
	if len(sent) != 7 || textFirst(f.mail.withReplySkill(t.Context(), j)) {
		t.Fatal("expiry sent a backlog or duplicate reactivated timer")
	}
}

func TestAirplaneGroupScope(t *testing.T) {
	f := newRoomFixture(t)
	f.send(f.owner, "/crab on")
	f.send(f.lid, "airplane mode for 4 hours")
	j := localChat()
	if !textFirst(f.mail.withReplySkill(t.Context(), j)) {
		t.Fatal("did not apply to account")
	}
	other := j
	other.account = types.NewJID("45678", types.DefaultUserServer)
	if textFirst(f.mail.withReplySkill(t.Context(), other)) {
		t.Fatal("different account affected")
	}
	f.room = types.NewJID("1234321", types.GroupServer)
	f.send(f.owner, "/crab on")
	f.send(f.guest, "resume attachments")
	f.send(f.owner, "@resume attachments")
	caption := "resume attachments"
	e := f.message(f.owner, "")
	e.Message = &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: &caption}}
	f.handle(e)
	e = f.message(f.owner, "")
	e.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: &caption, ContextInfo: &waE2E.ContextInfo{StanzaID: &caption}}}
	f.handle(e)
	if !textFirst(f.mail.withReplySkill(t.Context(), j)) {
		t.Fatal("bypassed owner control")
	}
	msg := f.get(t)
	if err := f.mail.deliver(msg, result{picture: []byte("image")}, 0); err != nil {
		t.Fatal(err)
	}
	images := 0
	flush := func() {
		t.Helper()
		if err := f.mail.flush(t.Context(), func(_ context.Context, d delivery) bool {
			if d.kind == "photo" {
				images++
				if d.j.to != f.room {
					t.Fatal("wrong destination")
				}
			}
			return true
		}); err != nil {
			t.Fatal(err)
		}
	}
	flush()
	if images != 1 {
		t.Fatal("an attachment was blocked")
	}
	f.send(f.owner, "resume attachments")
	flush()
	if images != 1 || textFirst(f.mail.withReplySkill(t.Context(), j)) {
		t.Fatal("did not resume")
	}
}

func TestAirplaneSkillRouting(t *testing.T) {
	f := newRoomFixture(t)
	f.activateSolo(t)
	dir := t.TempDir()
	cli := filepath.Join(dir, "codex")
	// Check the planner and answer calls independently, without contacting a live model.
	fake := `#!/bin/sh
payload=$(/bin/cat)
case "$payload" in *"Make the answer usable in chat"*) exit 13;; esac
case " $* " in
  *"Make the answer usable in chat"*) style=inline;;
  *) style=default;;
esac
case " $* " in
  *" --output-schema "*)
    echo "$style" > "$0.plan"
    echo '{"type":"item.completed","item":{"type":"agent_message","text":"{\\"action\\":\\"chat\\"}"}}';;
  *)
    echo '{"type":"item.completed","item":{"type":"agent_message","text":"'"$style"'"}}';;
esac
echo '{"type":"turn.completed"}'
`
	if err := os.WriteFile(cli, []byte(fake), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CRAB_CODEX", filepath.Join(dir, "codex"))
	j := localChat()
	d := loadDesk(f.mail.folder, j)
	check := func(want string) {
		t.Helper()
		j.prompt = "Compare these fares"
		r, err := f.runAutomatic(t.Context(), j, d, false)
		if err != nil || r.text != want {
			t.Fatal("answer style", r.text, err)
		}
		plan, err := os.ReadFile(cli + ".plan")
		if err != nil || strings.TrimSpace(string(plan)) != want {
			t.Fatal("planner style", string(plan), err)
		}
	}
	check("default")
	f.send(f.owner, "I’ll be on airplane for 4 hours")
	check("inline")
	saveFixture(t, d, "budget.txt", []byte("totals"))
	j.prompt = "Send me file #1"
	r, err := f.runAutomatic(t.Context(), j, d, false)
	if err != nil || string(r.file.data) != "totals" {
		t.Fatal("explicit download failed", r.text, err)
	}
	f.send(f.owner, "airplane mode off")
	check("default")
}
