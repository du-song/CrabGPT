package main

import (
	"bytes"
	"crypto/sha256"
	"os"
	"testing"

	"go.mau.fi/whatsmeow/proto/waE2E"
)

func TestGroupReplyTarget(t *testing.T) {
	testReplyTarget(t, false)
}

func TestSelfReplyTarget(t *testing.T) {
	testReplyTarget(t, true)
}

func testReplyTarget(t *testing.T, self bool) {
	t.Setenv("CRAB_TRANSCRIPTS", "1")
	cli := historyModel(t)
	f := newRoomFixture(t)
	if self {
		f.handle(selfNote(f, "/crab on"))
		f.handle(selfNote(f, "Original request"))
	} else {
		f.send(f.owner, "/crab on")
		f.send(f.guest, "Original request")
	}
	first := f.get(t)
	d := f.mail.openDesk(first)
	item := &exchange{scope: d.archive.scope, kind: "text", turn: turn{Question: first.prompt}}
	result1 := say("Blue is the second option")
	item.complete(result1)
	result1.entry = item
	if err := f.mail.deliver(first, result1, 0); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := f.mail.db.QueryRow("SELECT mid FROM outgoing WHERE target=?", first.id).Scan(&id); err != nil {
		t.Fatal(err)
	}
	// Acknowledged outbox entries are removed, then the host restarts.
	if _, err := f.mail.db.Exec("DELETE FROM outgoing"); err != nil {
		t.Fatal(err)
	}
	folder := f.mail.folder
	f.mail.db.Close()
	f.mail = testMail(t, folder)
	d = f.mail.openDesk(first)
	fake := "untrusted copied quote"
	msg := "What did that refer to?"
	e := f.message(f.owner, msg)
	e.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: &msg, ContextInfo: &waE2E.ContextInfo{StanzaID: &id, QuotedMessage: &waE2E.Message{Conversation: &fake}}}}
	if self {
		e.Info = selfNote(f, msg).Info
		phone := f.owner.String()
		e.Message.ExtendedTextMessage.ContextInfo.RemoteJID = &phone
	}
	f.handle(e)
	j := f.get(t)
	if j.reply.GetStanzaID() != id || f.mail.count("inbox", "instr(body,?)>0", fake) != 0 {
		t.Fatal("reply sanitization")
	}
	p := automaticPool{m: f.mail, run: f.runAutomatic, done: make(chan *automaticJob, 4)}
	if err := p.enqueue(t.Context(), j, d, false); err != nil {
		t.Fatal(err)
	}
	takeAutomatic(t, &p)
	for _, name := range []string{".plan", ".answer"} {
		payload, err := os.ReadFile(cli + name)
		if err != nil || !bytes.Contains(payload, []byte("Reply target: earlier assistant answer")) || !bytes.Contains(payload, []byte(result1.text)) || bytes.Contains(payload, []byte(fake)) {
			t.Fatal(name, err, string(payload))
		}
	}
	j.reply = &waE2E.ContextInfo{StanzaID: &first.id}
	check := f.mail.openDesk(j)
	if _, err := check.resolveReply(t.Context(), &j); err != nil || len(check.history) != 1 {
		t.Fatal("incoming target", err)
	}
	if self {
		j.to = f.room
	} else {
		j.room++
	}
	other := f.mail.openDesk(j)
	if _, err := other.resolveReply(t.Context(), &j); err != nil || len(other.history) != 0 {
		t.Fatal("cross-activation quote")
	}
	d.memory("/reset", "")
	if f.mail.count("reply_index", "1=1") != 0 {
		t.Fatal("reset left reply references")
	}
}

func TestVoiceReplyToExistingPDF(t *testing.T) {
	t.Setenv("CRAB_TRANSCRIPTS", "1")
	cli := historyModel(t)
	f := newRoomFixture(t)
	f.send(f.owner, "/crab on")
	f.send(f.guest, "Upload from before indexing")
	original := f.get(t)
	if err := f.mail.deliver(original, say("received"), 0); err != nil {
		t.Fatal(err)
	}
	d := f.mail.openDesk(original)
	raw, err := fileOperation(t.Context(), "write", "pdf", []byte("Synthetic invoice 8357"))
	if err != nil {
		t.Fatal(err)
	}
	file := saveFixture(t, d, "earlier.pdf", raw)
	hash := sha256.Sum256(raw)
	size := uint64(len(raw))
	private := "do not forward this"
	quote := &waE2E.ContextInfo{StanzaID: &original.id, QuotedMessage: &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{FileSHA256: hash[:], FileLength: &size, Caption: &private, URL: &private}}}
	yes := true
	e := f.message(f.guest, "")
	e.Message = &waE2E.Message{AudioMessage: &waE2E.AudioMessage{PTT: &yes, ContextInfo: quote}}
	f.handle(e)
	j := f.get(t)
	if j.voice == nil || j.reply.GetStanzaID() != original.id || f.mail.count("inbox", "instr(body,?)>0", private) != 0 {
		t.Fatal("voice reply lost or leaked")
	}
	j.prompt = "请总结这张 PDF 的内容。"
	got, err := d.resolveReply(t.Context(), &j)
	if err != nil || got == nil || got.id != file.id {
		t.Fatal("no PDF", err)
	}
	plain := j
	plain.reply = nil
	if d.onlyPDF(plain) == nil {
		t.Fatal("unambiguous PDF missed")
	}
	plain.reply = &waE2E.ContextInfo{StanzaID: &original.id}
	if d.onlyPDF(plain) == nil {
		t.Fatal("missing quote checksum")
	}
	plain.reply = nil
	saveFixture(t, d, "later.pdf", []byte("irrelevant"))
	if d.onlyPDF(plain) != nil {
		t.Fatal("ambiguous fallback")
	}
	// Replay the words after local speech recognition, without downloading audio.
	j.voice = nil
	p := automaticPool{m: f.mail, run: f.runAutomatic, done: make(chan *automaticJob, 4)}
	if err := p.enqueue(t.Context(), j, d, false); err != nil {
		t.Fatal(err)
	}
	answer := takeAutomatic(t, &p)
	if answer.reply.text != "Acknowledged reply" {
		t.Fatal(answer.reply.text)
	}
	body, err := os.ReadFile(cli + ".answer")
	if err != nil || !bytes.Contains(body, []byte("8357")) || bytes.Contains(body, []byte(private)) {
		t.Fatal(string(body), err)
	}
	if f.mail.count("reply_index", "answer=1 AND file_id=?", file.id) != 1 {
		t.Fatal("reply to a PDF answer would lose the file")
	}
	foreign := "other@g.us"
	quote.RemoteJID = &foreign
	if replyReference(e.Message, f.room.String()) != nil {
		t.Fatal("cross chat reference")
	}
	unknown := "UNKNOWN"
	j.reply.StanzaID = &unknown
	if got, err := d.resolveReply(t.Context(), &j); err != nil || got != nil {
		t.Fatal("opened skipped message")
	}
}
