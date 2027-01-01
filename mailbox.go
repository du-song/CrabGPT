package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// This database is outside the JavaScript workspace. The worker is the single
// inbox consumer. Only the sender removes acknowledged outbox entries.
type mailbox struct {
	cache              *chatCache
	incoming           chan struct{}
	db                 *sql.DB
	folder             string
	started            time.Time
	lastOK, lastError  atomic.Int64
	draining           atomic.Bool
	mu                 sync.Mutex
	running, automatic map[int64]context.CancelFunc
	wake               chan struct{}
}

func openMailbox(folder string) (*mailbox, error) {
	path := filepath.Join(folder, "mailbox.db")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	f.Close()
	db, err := sql.Open("sqlite3", path+"?_busy_timeout=5000&_secure_delete=on&_synchronous=FULL")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`
 CREATE TABLE IF NOT EXISTS inbox (seq INTEGER PRIMARY KEY AUTOINCREMENT, account TEXT, dest TEXT, mid TEXT, body BLOB, status TEXT DEFAULT 'queued', ts INTEGER, UNIQUE(account,dest,mid));
 CREATE TABLE IF NOT EXISTS outgoing (seq INTEGER PRIMARY KEY AUTOINCREMENT,account TEXT,dest TEXT,mid TEXT UNIQUE,topic INTEGER,kind TEXT,filename TEXT,target TEXT,final TEXT,body BLOB,ts INTEGER,attempts INTEGER DEFAULT 0,due INTEGER DEFAULT 0);
 CREATE TABLE IF NOT EXISTS work (id INTEGER PRIMARY KEY AUTOINCREMENT,account TEXT,dest TEXT,topic INTEGER,model TEXT,mid TEXT,prompt TEXT,stage TEXT,ts INTEGER,retry INTEGER DEFAULT 0,finished INTEGER DEFAULT 0);
 CREATE TABLE IF NOT EXISTS reactions(seq INTEGER PRIMARY KEY AUTOINCREMENT,account TEXT,dest TEXT,target TEXT,emoji TEXT,ts INTEGER,due INTEGER DEFAULT 0,attempts INTEGER DEFAULT 0,UNIQUE(account,dest,target));
 CREATE TABLE IF NOT EXISTS service (key TEXT PRIMARY KEY,value TEXT);
 UPDATE work SET stage='interrupted',finished=strftime('%s','now') WHERE finished=0 AND prompt='';
 UPDATE work SET stage='queued',retry=0 WHERE finished=0;
 UPDATE inbox SET status='interrupted' WHERE status='running';
 `)
	if err == nil {
		_, err = db.Exec(transcriptSchema)
	}
	if err == nil {
		err = migrateRooms(db, folder)
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return &mailbox{incoming: make(chan struct{}, 1), db: db, folder: folder, started: time.Now(), automatic: make(map[int64]context.CancelFunc), running: make(map[int64]context.CancelFunc), wake: make(chan struct{}, 1)}, nil
}
func signalQueue(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (m *mailbox) problem(err error) {
	if err != nil {
		m.lastError.Store(time.Now().Unix())
		log.Printf("Bridge queue operation failed (%T)", err)
	}
}
func (m *mailbox) push(j job, msg *waE2E.Message) error {
	if j.room > 0 || j.selfChat() {
		// A reply may contain copies of pre-activation or @-prefixed messages.
		// Keep only the ID and optional checksum for local lookup.
		msg = proto.Clone(msg).(*waE2E.Message)
		if x := msg.GetExtendedTextMessage(); x != nil {
			x.ContextInfo = j.reply
		}
		if x := msg.GetDocumentMessage(); x != nil {
			x.ContextInfo = j.reply
		}
		if x := msg.GetImageMessage(); x != nil {
			x.ContextInfo = j.reply
		}
		if x := msg.GetAudioMessage(); x != nil {
			x.ContextInfo = j.reply
		}
		if x := msg.GetVideoMessage(); x != nil {
			x.ContextInfo = j.reply
		}
	}
	data, err := proto.Marshal(msg)
	if err != nil {
		return err
	}
	// A leave event may have arrived while membership was being checked.
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.current(j) {
		return nil
	}
	res, err := m.db.Exec("INSERT OR IGNORE INTO inbox(account,dest,mid,body,ts,room,sender,display_name,generation) VALUES(?,?,?,?,?,?,?,?,?)", j.account.String(), j.to.String(), j.id, data, time.Now().Unix(), j.room, j.sender.String(), j.displayName, j.generation)
	if err == nil {
		if n, _ := res.RowsAffected(); n == 1 {
			m.reaction(j, "👀")
			signalQueue(m.incoming)
		}
	}
	return err
}
func (m *mailbox) next(owner job) (job, string, error) {
	var received int64
	var raw []byte
	var j job
	var status, account, dest string
	var sender string
	err := m.db.QueryRow(`SELECT i.seq,i.account,i.dest,i.mid,i.body,i.status,i.ts,i.room,i.sender,i.display_name,i.generation FROM inbox i
	LEFT JOIN rooms g ON g.account=i.account AND g.dest=i.dest
	WHERE i.status IN ('queued','interrupted') AND i.retry<=unixepoch() AND i.account=? AND (
	(i.room=0 AND (g.mode='private' OR (g.mode IS NULL AND i.dest IN (?,?))))
	OR (i.room>0 AND g.mode='on' AND g.epoch=i.room)) ORDER BY i.seq LIMIT 1`, owner.account.String(), owner.account.String(), owner.to.String()).Scan(&j.seq, &account, &dest, &j.id, &raw, &status, &received, &j.room, &sender, &j.displayName, &j.generation)
	if err == nil && j.room > 0 {
		j.sender, err = types.ParseJID(sender)
	}
	if err != nil {
		return j, status, err
	}
	j.account, err = types.ParseJID(account)
	if err == nil {
		j.to, err = types.ParseJID(dest)
	}
	if err != nil {
		return j, status, err
	}
	if status == "interrupted" {
		return j, status, nil
	}
	// Rehydrate only messages which passed route() on receipt, after checking
	// the currently linked identity and group binding again.
	msg := new(waE2E.Message)
	if err = proto.Unmarshal(raw, msg); err != nil {
		return j, status, err
	}
	decoded, ok := replayMessage(j, msg)
	if !ok {
		return j, "interrupted", nil
	}
	if (decoded.literal("apply bridge update") || decoded.reviewControl()) && time.Since(time.Unix(received, 0)) > 5*time.Minute {
		return j, "expired", nil
	}
	// Solo replay uses the account for authorization. Keep the original
	// participant (which can be a linked ID) for the WhatsApp quote.
	if decoded.voice != nil && j.room == 0 && sender != "" {
		decoded.sender, err = types.ParseJID(sender)
		if err != nil {
			return j, status, err
		}
	}
	decoded.generation = j.generation
	decoded.seq = j.seq
	decoded.displayName = j.displayName
	return decoded, status, nil
}
func (m *mailbox) startInput(j job) bool {
	r, err := m.db.Exec("UPDATE inbox SET status='running' WHERE seq=? AND status='queued'", j.seq)
	if err != nil {
		m.problem(err)
		return false
	}
	n, _ := r.RowsAffected()
	return n == 1
}
func queuePart(tx *sql.Tx, j job, kind, name string, body []byte, final string) (string, error) {
	id := whatsmeow.GenerateMessageID()
	_, err := tx.Exec("INSERT INTO outgoing(account,dest,mid,topic,kind,filename,target,final,body,ts,room,sender,excerpt) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)",
		j.account.String(), j.to.String(), id, j.topic, kind, name, j.id, final, body, time.Now().Unix(), j.room, j.sender.String(), j.groupExcerpt())
	return id, err
}

func (j job) transcriptQuotes() []string {
	header := "Transcript"
	if j.room > 0 && j.displayName != "" {
		header += " · " + j.displayName
	}
	prefix := []rune(header + "\n> ")
	part := append([]rune(nil), prefix...)
	var parts []string
	text := strings.ReplaceAll(j.prompt, "\r\n", "\n")
	for _, r := range strings.ReplaceAll(text, "\r", "\n") {
		if len(part) == 3800 || (r == '\n' && len(part)+3 >= 3800) {
			parts = append(parts, string(part))
			part = append(part[:0], prefix...)
			if r == '\n' {
				continue
			}
		}
		part = append(part, r)
		if r == '\n' {
			part = append(part, '>', ' ')
		}
	}
	if len(part) > len(prefix) {
		parts = append(parts, string(part))
	}
	return parts
}

// A transcript is progress, not the answer. Keep the inbox and work rows
// active, and index replies to the echo as replies to the original question.
func (m *mailbox) echoVoice(ctx context.Context, j *job) error {
	if j.voice == nil || j.prompt == "" || len(j.echoIDs) > 0 {
		return nil
	}
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	state, err := readRoom(tx, j.account, j.to)
	if err != nil {
		return err
	}
	if !state.accepts(*j) || state.epoch == 0 {
		return nil
	}
	var active bool
	if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM inbox WHERE seq=? AND status='running' AND room=? AND mid=? AND account=? AND dest=?)", j.seq, j.room, j.id, j.account.String(), j.to.String()).Scan(&active); err != nil || !active {
		return err
	}
	// Queue only the voice preview. Never embed media keys, download
	// links or the message the speaker was replying to.
	quote := &waE2E.ContextInfo{
		StanzaID: &j.id, Participant: proto.String(j.sender.String()),
		QuotedMessage: &waE2E.Message{AudioMessage: &waE2E.AudioMessage{
			PTT: proto.Bool(true), Seconds: j.voice.Seconds, Mimetype: proto.String("audio/ogg; codecs=opus"),
		}},
	}
	var ids []string
	for _, text := range j.transcriptQuotes() {
		body, err := proto.Marshal(&waE2E.ExtendedTextMessage{Text: &text, ContextInfo: quote})
		if err != nil {
			return err
		}
		id, err := queuePart(tx, *j, "transcript", "", body, "-")
		if err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	j.echoIDs = ids
	signalQueue(m.wake)
	return nil
}

func (m *mailbox) deliver(j job, r result, workID int64) error {
	tx, err := m.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	if j.chatTarget() {
		state, e := readRoom(tx, j.account, j.to)
		if e != nil {
			return e
		}
		// Ordinary mode changes pause solo deliveries. Departure retires them.
		if j.generation != state.generation || ((j.room > 0 || j.selfChat()) && !state.accepts(j)) || (state.mode == "off" && state.epoch == 0) {
			return context.Canceled
		}
	}
	index := func(mid string, answer bool, file int) error {
		if j.seq == 0 || mid == "" {
			return nil
		}
		_, e := tx.Exec("INSERT INTO reply_index(scope,mid,seq,answer,file_id) VALUES(?,?,?,?,?)", r.entry.scope, mid, j.seq, answer, file)
		return e
	}
	add := func(kind, name string, body []byte) error {
		id, err := queuePart(tx, j, kind, name, body, completion(r))
		if err != nil {
			return err
		}
		if r.entry != nil {
			file := r.entry.output
			if kind == "text" && file == 0 {
				file = r.entry.input
			}
			if err := index(id, true, file); err != nil {
				return err
			}
		}
		return nil
	}
	if len(r.picture) > 0 {
		err = add("photo", "", r.picture)
	} else if len(r.file.data) > 0 {
		err = add("file", r.file.name, r.file.data)
	}
	if err != nil {
		return err
	}
	if r.text != "" {
		if err = add("text", "", []byte(short(r.text, 3800))); err != nil {
			return err
		}
	}
	if j.seq != 0 {
		if e := r.entry; e != nil {
			if err = index(j.id, false, e.input); err != nil {
				return err
			}
			for _, id := range e.echoIDs {
				if err = index(id, false, e.input); err != nil {
					return err
				}
			}
			if _, err = tx.Exec(`INSERT INTO transcript(scope,seq,ts,kind,question,answer,tokens)
			VALUES(?,?,coalesce((SELECT ts FROM inbox WHERE seq=?),?),?,?,?,?)`,
				e.scope, j.seq, j.seq, now, e.kind, e.Question, e.Answer, e.tokens); err != nil {
				return err
			}
		}
		if _, err = tx.Exec("UPDATE inbox SET body=NULL,display_name='',status='done' WHERE seq=?", j.seq); err != nil {
			return err
		}
	}
	if workID != 0 {
		res, e := tx.Exec("UPDATE work SET stage='finished',prompt='',finished=? WHERE id=? AND finished=0", now, workID)
		if e != nil {
			return e
		}
		n, _ := res.RowsAffected()
		if n != 1 {
			return context.Canceled
		}
	}
	if err = tx.Commit(); err == nil {
		signalQueue(m.wake)
	}
	return err
}

type delivery struct {
	seq               int64
	j                 job
	kind, name, final string
	data              []byte
	attempts          int
}

func (m *mailbox) flush(ctx context.Context, send func(context.Context, delivery) bool) error {
	for range 20 {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var item delivery
		var a, d string
		var sender string
		err := m.db.QueryRow(`SELECT o.seq,o.account,o.dest,o.mid,o.topic,o.kind,o.filename,o.target,o.final,o.body,o.attempts,o.room,o.sender,o.excerpt,coalesce(g.generation,0) FROM outgoing o
		LEFT JOIN rooms g ON g.account=o.account AND g.dest=o.dest
		WHERE o.due<=? AND (
		(o.room=0 AND COALESCE(g.mode,'private')='private') OR
		(o.room=g.epoch AND g.mode='on') OR (o.room=-g.epoch AND g.mode!='private'))
		ORDER BY o.seq LIMIT 1`, time.Now().Unix()).Scan(&item.seq, &a, &d, &item.j.outID, &item.j.topic, &item.kind, &item.name, &item.j.id, &item.final, &item.data, &item.attempts, &item.j.room, &sender, &item.j.excerpt, &item.j.generation)
		if err == nil && item.j.room > 0 {
			item.j.sender, err = types.ParseJID(sender)
		}
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		item.j.account, err = types.ParseJID(a)
		if err != nil {
			return err
		}
		item.j.to, err = types.ParseJID(d)
		if err != nil {
			return err
		}
		if send(ctx, item) {
			m.lastOK.Store(time.Now().Unix())
			_, err = m.db.Exec("DELETE FROM outgoing WHERE seq=?", item.seq)
			if err == nil && item.j.id != "" && item.final != "-" {
				var left int
				if e := m.db.QueryRow("SELECT count(*) FROM outgoing WHERE account=? AND dest=? AND target=? AND final!='-'", a, d, item.j.id).Scan(&left); e == nil && left == 0 {
					m.reaction(item.j, item.final)
				}
			}
		} else {
			if item.attempts == 0 && item.final != "-" {
				m.reaction(item.j, "🔄")
			}
			delay := min(300, 5<<min(6, item.attempts))
			_, err = m.db.Exec("UPDATE outgoing SET attempts=attempts+1,due=? WHERE seq=?", time.Now().Unix()+int64(delay), item.seq)
		}
		if err != nil {
			return err
		}
	}
	return nil
}
func (b *bridge) transmit(ctx context.Context, d delivery) bool {
	// Each send function rechecks the recipient just before transmission.
	switch d.kind {
	case "file":
		return b.sendFile(ctx, d.j, attachment{d.name, d.data}) == nil
	case "photo":
		return b.sendPhoto(ctx, d.j, d.data) == nil
	case "transcript", "text":
		return b.sendText(ctx, d)
	}
	return false
}
func (b *bridge) sender(ctx context.Context) {
	m := b.mail
	startupQueued := false
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.wake:
		case <-ticker.C:
		}
		if !b.client.IsLoggedIn() || !b.client.IsConnected() {
			continue
		}
		owner := b.owner().account
		if !startupQueued {
			err := m.queueServerNotice(owner, "started", "")
			m.problem(err)
			startupQueued = err == nil
		}
		if err := m.flushServerNotice(ctx, owner, b.sendServerNotice); err != nil && ctx.Err() == nil {
			m.problem(err)
		}
		if err := m.flush(ctx, b.transmit); err != nil && ctx.Err() == nil {
			m.problem(err)
		}
	}
}
func (m *mailbox) cleanup(now time.Time) {
	_, err := m.db.Exec("DELETE FROM reactions WHERE attempts>=3 OR ts<?", now.Add(-time.Hour).Unix())
	m.problem(err)
	// Remove deduplication keys, expired references and completed job metadata.
	for _, q := range []string{
		"DELETE FROM inbox WHERE status='done' AND ts<?",
		"DELETE FROM work WHERE finished>0 AND finished<?",
	} {
		_, err := m.db.Exec(q, now.Add(-30*24*time.Hour).Unix())
		m.problem(err)
	}
}
func (m *mailbox) count(table, clause string, args ...any) int {
	var n int
	if m.db.QueryRow(fmt.Sprintf("SELECT count(*) FROM %s WHERE %s", table, clause), args...).Scan(&n) != nil {
		return -1
	}
	return n
}
func (j job) plain() bool {
	return j.chatTarget() && j.voice == nil && j.audio == nil && j.video == nil && j.document == nil && j.photo == nil
}
func (j job) literal(s string) bool {
	return j.plain() && j.quote == "" && j.reply == nil && strings.EqualFold(strings.TrimSpace(j.prompt), s)
}
