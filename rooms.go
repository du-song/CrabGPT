package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// A positive room is the inbox sequence of one /crab on. Zero is always
// private. Negative values are reserved for owner mode announcements.
type roomState struct {
	mode                              string
	epoch, since, generation, deleted int64
}

func migrateRooms(db *sql.DB, folder string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("CREATE TABLE IF NOT EXISTS rooms(account TEXT NOT NULL,dest TEXT NOT NULL,mode TEXT NOT NULL,epoch INTEGER NOT NULL,since INTEGER NOT NULL,PRIMARY KEY(account,dest))"); err != nil {
		return err
	}
	for _, table := range []string{"inbox", "outgoing", "reactions", "work", "rooms"} {
		cols := []string{"room INTEGER NOT NULL DEFAULT 0", "sender TEXT NOT NULL DEFAULT ''"}
		if table == "work" || table == "rooms" {
			cols = nil
		}
		if table == "work" || table == "rooms" || table == "inbox" {
			cols = append(cols, "generation INTEGER NOT NULL DEFAULT 0")
		}
		if table == "rooms" {
			cols = append(cols, "deleted INTEGER NOT NULL DEFAULT 0")
		}
		if table == "inbox" {
			cols = append(cols, "retry INTEGER NOT NULL DEFAULT 0", "display_name TEXT NOT NULL DEFAULT ''")
		}
		if table == "outgoing" {
			cols = append(cols, "excerpt TEXT NOT NULL DEFAULT ''")
		}
		for _, col := range cols {
			var exists bool
			if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info(?) WHERE name=?)", table, strings.Fields(col)[0]).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				if _, err = tx.Exec("ALTER TABLE " + table + " ADD COLUMN " + col); err != nil {
					return err
				}
			}
		}
	}
	if err = indexWorkspaces(tx, folder); err != nil {
		return err
	}
	if _, err = tx.Exec(noticeSchema); err != nil {
		return err
	}
	return tx.Commit()
}

type roomReader interface{ QueryRow(string, ...any) *sql.Row }

func readRoom(db roomReader, account, to types.JID) (roomState, error) {
	var s roomState
	err := db.QueryRow("SELECT mode,epoch,since,generation,deleted FROM rooms WHERE account=? AND dest=?", account.String(), to.String()).Scan(&s.mode, &s.epoch, &s.since, &s.generation, &s.deleted)
	if errors.Is(err, sql.ErrNoRows) {
		return roomState{mode: "private"}, nil
	}
	return s, err
}
func (s roomState) accepts(j job) bool {
	if j.generation != s.generation {
		return false
	}
	if j.selfChat() {
		return s.epoch > 0 && ((s.mode == "private" && j.room == 0) || (s.mode == "off" && j.room == -s.epoch))
	}
	if j.room == 0 {
		return s.mode == "private"
	}
	if j.room < 0 {
		return s.mode != "private" && -j.room == s.epoch
	}
	return s.mode == "on" && j.room == s.epoch
}
func (m *mailbox) current(j job) bool {
	if !j.chatTarget() && !(j.selfChat() && j.room < 0) {
		return false
	}
	if m == nil {
		return j.room == 0 && !j.selfChat()
	}
	s, err := readRoom(m.db, j.account, j.to)
	return err == nil && s.accepts(j)
}

// Only a fresh, directly authored owner message can change a room. Never
// interpret model output, transcriptions, forwarded text or captions as setup.
func roomCommand(e *events.Message, phone, lid types.JID, now time.Time) string {
	i := e.Info
	if !i.IsFromMe || !own(i.Sender, phone, lid) {
		return ""
	}
	x := e.Message.GetExtendedTextMessage().GetContextInfo()
	if x.GetStanzaID() != "" || x.GetQuotedMessage() != nil || x.GetIsForwarded() || x.GetForwardingScore() != 0 {
		return ""
	}
	raw := e.Message.GetConversation()
	if raw == "" {
		raw = e.Message.GetExtendedTextMessage().GetText()
	}
	for _, mode := range []string{"on", "off"} {
		if !strings.EqualFold(strings.TrimSpace(raw), "/crab "+mode) {
			continue
		}
		j, ok := routeScoped(e, phone, lid, i.Chat, now, 0, true)
		if ok && j.literal("/crab "+mode) {
			return mode
		}
	}
	return ""
}

func (m *mailbox) changeRoom(j job, mode string, stamp, expectedEpoch int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	tx, err := m.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	a, d, now := j.account.String(), j.to.String(), time.Now().Unix()
	old, err := readRoom(tx, j.account, j.to)
	if err != nil {
		return err
	}
	j.generation = old.generation
	self := j.selfChat()
	if self && mode == "on" {
		mode = "private"
	}
	if stamp < old.since || (!self && mode == "off" && old.epoch == 0) || (expectedEpoch != 0 && old.epoch != expectedEpoch) {
		return nil
	}
	res, err := tx.Exec("INSERT OR IGNORE INTO inbox(account,dest,mid,status,ts,generation) VALUES(?,?,?,'done',?,?)", a, d, j.id, now, j.generation)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil
	}
	seq, err := res.LastInsertId()
	if err != nil {
		return err
	}
	state := roomState{mode: mode, epoch: seq, since: stamp, generation: old.generation, deleted: old.deleted}
	var cancelIDs []int64
	if old.epoch > 0 && old.mode == mode {
		state = old
		if _, err = tx.Exec("UPDATE rooms SET since=? WHERE account=? AND dest=?", stamp, a, d); err != nil {
			return err
		}
	} else {
		if _, err = tx.Exec("INSERT OR REPLACE INTO rooms(account,dest,mode,epoch,since,generation,deleted) VALUES(?,?,?,?,?,?,?)", a, d, mode, seq, stamp, old.generation, old.deleted); err != nil {
			return err
		}
		// During a membership change, preserve private deliveries for solo mode.
		cancelIDs, err = discardGroupWork(tx, a, d, now, self && mode == "off")
		if err != nil {
			return err
		}
	}
	if err = markWorkspace(tx, j, state, stamp); err != nil {
		return err
	}
	room := -state.epoch
	var notice string
	switch {
	case self && mode == "private":
		room = 0
		notice = "CrabGPT is on in Message Yourself. You can use files, reminders, Google accounts and coding sessions here. I send relevant messages, voice transcripts and file content to OpenAI. With history on, I save conversations locally. Start a note with @ to skip me. Send /crab off to stop replies."
	case self && mode == "off":
		notice = "CrabGPT is off in Message Yourself. Send /crab on to turn it back on."
	case mode == "on":
		notice = "CrabGPT is on for everyone here. I send messages and supported attachments to OpenAI to answer. Files are shared within this group and saved on the bridge host. I use WhatsApp display names to tell speakers apart. Everyone can manage this group’s reminders, preferences, model and jobs. Start a message with @ to skip me. The owner can type /crab off."
		if os.Getenv("CRAB_TRANSCRIPTS") == "1" {
			notice += " Messages, voice transcripts and replies are saved locally. Members can search this group’s history with /recall. Only the owner can clear it with /reset."
		}
	case mode == "off":
		notice = "CrabGPT is off for this group."
	case mode == "private":
		room = 0
		notice = "CrabGPT is on. You’re the only member, so solo tools are available. If someone joins, I’ll start a separate shared conversation."
	default:
		return errors.New("unknown room mode")
	}
	_, err = tx.Exec("INSERT INTO outgoing(account,dest,mid,topic,kind,filename,target,final,body,ts,room) VALUES(?,?,?,-1,'text','','','-',?,?,?)", a, d, whatsmeow.GenerateMessageID(), []byte(notice), now, room)
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if old.mode != mode && m.cache != nil {
		prev := j
		prev.room = 0
		if old.mode == "on" {
			prev.room = old.epoch
		}
		m.cache.drop(deskPath(m.folder, prev))
	}
	m.cancelWork(cancelIDs)
	signalQueue(m.wake)
	return nil
}

func (b *bridge) resetGroup(j job, d *desk) string {
	if !j.literal("/reset") || !own(j.sender, b.client.Store.GetJID(), b.client.Store.GetLID()) {
		return "Only the linked account can clear shared history."
	}
	return d.memory("/reset", "")
}

// Shared conversations never use the owner’s coding session.
func (b *bridge) runGroup(ctx context.Context, j job, d *desk) (result, error) {
	if !b.mail.current(j) {
		return result{}, context.Canceled
	}
	if j.plain() && parseFlight(j.prompt).action != "" {
		return say("Only the linked account can change the text preference. Use a fresh text message."), nil
	}
	if j.reviewControl() || healthRequest(j) || j.literal("apply bridge update") || j.literal("check bridge update") {
		return say(groupHelp), nil
	}
	api := &appServer{}
	defer api.close()
	return b.process(ctx, j, d, &sessions{api: api})
}

const groupHelp = "CrabGPT can chat, search the public web, work with this group’s files and create images or documents. JavaScript needs an enabled workspace and a typed request. Everyone can manage this group’s reminders, preferences, model and jobs. Coding sessions and host controls require sole membership. Start a message with @ to skip me."

func groupAction(cmd string) bool {
	if formats[cmd] != "" {
		return true
	}
	switch cmd {
	case "", "/research", "/search", "/browse", "/image", "/edit", "/read", "/files", "/download", "/clarify",
		"/remember", "/memory", "/forget", "/models", "/model",
		"/schedule", "/tasks", "/pause_task", "/resume_task", "/cancel_task":
		return true
	}
	return false
}

// Labels stay stable when members change names or share a display name.
type speakerInfo struct {
	Label       string
	DisplayName string `json:"DisplayName,omitempty"`
}

func (j job) speakerInfo() *speakerInfo {
	label := j.speaker()
	if label == "" {
		return nil
	}
	return &speakerInfo{Label: label, DisplayName: j.displayName}
}

func (j job) attributed(text string) string {
	s := j.speakerInfo()
	if s == nil {
		return text
	}
	if s.DisplayName != "" {
		return fmt.Sprintf("%s (%q) · %s", s.Label, s.DisplayName, text)
	}
	return s.Label + " · " + text
}

// PushName is the profile name chosen by the sender. Never use local address-book fields.
func (b *bridge) profileName(ctx context.Context, j job, notify string) string {
	if j.room <= 0 || j.sender.IsEmpty() {
		return ""
	}
	if name := strings.TrimSpace(notify); name != "" && name != "-" {
		return safeDisplayName(name)
	}
	device := b.client.Store
	if own(j.sender, device.GetJID(), device.GetLID()) {
		return safeDisplayName(device.PushName)
	}
	if device.Contacts == nil {
		return ""
	}
	info, err := device.Contacts.GetContact(ctx, j.sender)
	if err != nil || !info.Found {
		return ""
	}
	return safeDisplayName(info.PushName)
}

func safeDisplayName(name string) string {
	name = strings.TrimSpace(name)
	if !utf8.ValidString(name) || utf8.RuneCountInString(name) > 48 ||
		strings.HasPrefix(strings.ToLower(name), "member-") {
		return ""
	}
	letters, numbers := 0, 0
	for _, r := range name {
		switch {
		case unicode.IsLetter(r):
			letters++
		case unicode.IsNumber(r):
			numbers++
		case unicode.IsMark(r), unicode.IsSymbol(r), strings.ContainsRune(" .·'’-_", r):
		default:
			return ""
		}
	}
	// Reject number-only names and phone-like strings, including formatted numbers.
	if letters == 0 || numbers > 4 {
		return ""
	}
	return name
}

func (j job) speaker() string {
	if j.room <= 0 {
		return ""
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%d|%s", j.to, j.room, j.sender)))
	return fmt.Sprintf("Member-%x", sum[:4])
}

func (j job) groupExcerpt() string {
	if j.room <= 0 || !j.plain() {
		return ""
	}
	return short(j.prompt, 200)
}

func (j job) replyContext() *waE2E.ContextInfo {
	if j.room <= 0 || j.id == "" || j.sender.IsEmpty() || j.excerpt == "" {
		return nil
	}
	sender := j.sender.String()
	return &waE2E.ContextInfo{StanzaID: &j.id, Participant: &sender, QuotedMessage: &waE2E.Message{Conversation: &j.excerpt}}
}

// A departure also retires solo deliveries. Never send an acknowledgement
// into a deleted chat or retry a pending answer when someone rejoins.
func discardGroupWork(tx *sql.Tx, account, dest string, now int64, includeSolo bool) ([]int64, error) {
	for _, q := range []string{
		"UPDATE inbox SET status='done',body=NULL,display_name='' WHERE account=? AND dest=? AND (? OR room>0) AND status!='done'",
		"DELETE FROM outgoing WHERE account=? AND dest=? AND (? OR room!=0)",
		"DELETE FROM reactions WHERE account=? AND dest=? AND (? OR room!=0)",
	} {
		if _, err := tx.Exec(q, account, dest, includeSolo); err != nil {
			return nil, err
		}
	}
	rows, err := tx.Query("UPDATE work SET stage='cancelled',prompt='',finished=? WHERE account=? AND dest=? AND (? OR topic < -1) AND finished=0 RETURNING id", now, account, dest, includeSolo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Caller holds m.mu and has committed the queue changes.
func (m *mailbox) cancelWork(cancelIDs []int64) {
	for _, id := range cancelIDs {
		if cancel := m.running[id]; cancel != nil {
			cancel()
		}
		if cancel := m.automatic[id]; cancel != nil {
			cancel()
		}
	}
}

func (b *bridge) retireChat(to types.JID, at time.Time, expectedEpoch int64, reason string) {
	account := b.client.Store.GetJID().ToNonAD()
	if own(to, account, b.client.Store.GetLID()) {
		to = account
	}
	if account.IsEmpty() || !(job{account: account, to: to}).chatTarget() {
		return
	}
	if at.IsZero() {
		at = time.Now()
	}
	b.mail.problem(b.archiveChat(job{account: account, to: to}, at.Unix(), expectedEpoch, reason))
}

func (b *bridge) archiveChat(j job, stamp, expectedEpoch int64, reason string) error {
	m := b.mail
	m.mu.Lock()
	defer m.mu.Unlock()
	tx, err := m.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	old, err := readRoom(tx, j.account, j.to)
	if err != nil || (old.epoch == 0 && (old.mode == "off" || old.since == 0)) || stamp <= old.deleted || stamp < old.since || (expectedEpoch != 0 && old.epoch != expectedEpoch) {
		return err
	}
	a, d := j.account.String(), j.to.String()
	j.generation = old.generation
	if err = queueArchiveNotice(tx, j, reason); err != nil {
		return err
	}
	if _, err = tx.Exec("UPDATE workspaces SET status='Archived',changed=?,reason=? WHERE account=? AND dest=? AND generation=? AND status!='Archived'", stamp, reason, a, d, j.generation); err != nil {
		return err
	}
	if _, err = tx.Exec("UPDATE rooms SET mode='off',epoch=0,since=?,deleted=?,generation=generation+1 WHERE account=? AND dest=?", stamp, stamp, a, d); err != nil {
		return err
	}
	ids, err := discardGroupWork(tx, a, d, time.Now().Unix(), true)
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	signalQueue(m.wake)
	m.cancelWork(ids)
	m.cache.drop(deskPath(m.folder, j))
	if old.mode == "on" {
		j.room = old.epoch
		m.cache.drop(deskPath(m.folder, j))
	}
	if g := b.google; g != nil {
		g.mu.Lock()
		for k := range g.chats {
			if k.dest == j.to {
				delete(g.chats, k)
			}
		}
		g.mu.Unlock()
	}
	return b.tasks.pauseGroup(a, d, j.generation)
}
