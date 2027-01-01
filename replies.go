package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"regexp"
	"slices"
	"strings"

	"go.mau.fi/whatsmeow/proto/waE2E"
)

// Never import text, captions, URLs or media keys from a WhatsApp quote.
var replyID = regexp.MustCompile("^[A-Za-z0-9._:-]{1,128}$")

func replyReference(msg *waE2E.Message, chats ...string) *waE2E.ContextInfo {
	for _, c := range []*waE2E.ContextInfo{
		msg.GetExtendedTextMessage().GetContextInfo(), msg.GetAudioMessage().GetContextInfo(),
		msg.GetDocumentMessage().GetContextInfo(), msg.GetImageMessage().GetContextInfo(), msg.GetVideoMessage().GetContextInfo(),
	} {
		id := c.GetStanzaID()
		if !replyID.MatchString(id) || c.GetRemoteJID() != "" && !slices.Contains(chats, c.GetRemoteJID()) {
			continue
		}
		ref := &waE2E.ContextInfo{StanzaID: &id}
		q := c.GetQuotedMessage()
		doc := q.GetDocumentMessage()
		if doc == nil {
			doc = q.GetDocumentWithCaptionMessage().GetMessage().GetDocumentMessage()
		}
		if hash := doc.GetFileSHA256(); len(hash) == sha256.Size {
			ref.QuotedMessage = &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{FileSHA256: bytes.Clone(hash), FileLength: doc.FileLength}}
		} else if img := q.GetImageMessage(); len(img.GetFileSHA256()) == sha256.Size {
			ref.QuotedMessage = &waE2E.Message{ImageMessage: &waE2E.ImageMessage{FileSHA256: bytes.Clone(img.GetFileSHA256()), FileLength: img.FileLength}}
		}
		return ref
	}
	return nil
}

// Never let a reply to another chat or activation select a message or file.
func (d *desk) resolveReply(ctx context.Context, j *job) (*savedFile, error) {
	if j.reply == nil || !d.recording() {
		return nil, nil
	}
	a := d.archive
	var t turn
	var file int
	var answer bool
	id := j.reply.GetStanzaID()
	err := a.db.QueryRowContext(ctx, `SELECT t.question,t.answer,r.answer,r.file_id
 FROM reply_index r JOIN transcript t USING(scope,seq)
 WHERE r.scope=? AND r.mid=? AND r.seq<?`, a.scope, id, j.seq).Scan(&t.Question, &t.Answer, &answer, &file)
	if errors.Is(err, sql.ErrNoRows) {
		// For uploads predating the index, use only an accepted input from this
		// activation. Match existing file bytes, never a filename from the quote.
		var seq int64
		err = a.db.QueryRowContext(ctx, `SELECT seq FROM inbox WHERE account=? AND dest=? AND room=? AND generation=? AND mid=? AND status='done' AND seq<?`, j.account.String(), j.to.String(), j.room, j.generation, id, j.seq).Scan(&seq)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		err = a.db.QueryRowContext(ctx, "SELECT question,answer FROM transcript WHERE scope=? AND seq=?", a.scope, seq).Scan(&t.Question, &t.Answer)
		if errors.Is(err, sql.ErrNoRows) {
			err = nil
		}
	}
	if err != nil {
		return nil, err
	}
	if t.Question != "" || t.Answer != "" {
		label := "[Reply target: earlier user message] "
		if answer {
			label = "[Reply target: earlier assistant answer] "
		}
		t.Question = label + t.Question
		d.history = append(d.history, fitTurn(t, 3000))
	}
	if (j.room <= 0 && !j.selfChat()) || j.photo != nil || j.document != nil {
		return nil, nil
	}
	q := j.reply.GetQuotedMessage()
	hash, size := q.GetDocumentMessage().GetFileSHA256(), q.GetDocumentMessage().GetFileLength()
	if len(hash) == 0 {
		hash, size = q.GetImageMessage().GetFileSHA256(), q.GetImageMessage().GetFileLength()
	}
	if file == 0 && len(hash) != sha256.Size {
		return nil, nil
	}
	all, err := d.catalog()
	if err != nil {
		return nil, err
	}
	var checked int64
	for _, item := range all {
		if file > 0 {
			if file == item.id {
				return &item, nil
			}
			continue
		}
		if size != 0 && uint64(item.size) != size {
			continue
		}
		checked += item.size
		if checked > 64<<20 {
			break
		}
		f, e := d.openFile(item)
		if e != nil {
			continue
		}
		got := sha256.Sum256(f.data)
		if bytes.Equal(got[:], hash) {
			return &item, nil
		}
	}
	return nil, nil
}

// A missing ID or a text-only quote can still identify "this PDF" if the
// workspace has exactly one. Never override a conflicting media checksum.
var thisPDF = regexp.MustCompile(`(?i)(\bthis\s+pdf\b|这(?:一)?[个份张本]?\s*(?:的)?\s*pdf|這(?:一)?[個份張本]?\s*(?:的)?\s*pdf)`)

func (d *desk) onlyPDF(j job) *savedFile {
	if (j.room <= 0 && !j.selfChat()) || j.reply.GetQuotedMessage() != nil || strings.HasPrefix(j.prompt, "/") || !thisPDF.MatchString(j.prompt) {
		return nil
	}
	all, err := d.catalog()
	if err != nil {
		return nil
	}
	var pdf *savedFile
	for _, f := range all {
		if fileKind(f.name) == "pdf" {
			if pdf != nil {
				return nil
			}
			pdf = &f
		}
	}
	return pdf
}
