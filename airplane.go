package main

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// Local, whole-message matching only. Never derive account-wide controls
// from the intent model, a transcript, quoted text or another participant.
var flightStart = regexp.MustCompile(`^(?:(?:turn on |enable |start )?(?:airplane|flight) mode(?: on)?(?: for)?|(?:please )?(?:pause|hold|stop sending(?: me)?) attachments for|text only for|(?:i'll be|i will be|i'm|i am|i'm going to be) (?:in flight|inflight|flying|on (?:board )?(?:(?:an?|the) )?(?:airplane|aeroplane|plane|flight)) for) (?:the next )?(.+)$`)
var flightPeriod = regexp.MustCompile(`^([0-9]{1,6}(?:\.[0-9]{1,3})?|one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve) *(hours?|hrs?|h|minutes?|mins?|m)(?: *(?:and )?([0-9]{1,2}) *(?:minutes?|mins?|m))?$`)

type flightRequest struct {
	action   string
	duration time.Duration
}

func parseFlight(text string) flightRequest {
	key := strings.ReplaceAll(strings.ToLower(strings.TrimRight(strings.TrimSpace(text), ".!?")), "’", "'")
	key = strings.Join(strings.Fields(key), " ")
	switch key {
	case "airplane mode off", "flight mode off", "disable airplane mode", "turn off airplane mode", "resume attachments", "i've landed", "i have landed", "i landed":
		return flightRequest{action: "off"}
	case "airplane mode status", "flight mode status", "when does airplane mode end", "is airplane mode on":
		return flightRequest{action: "status"}
	case "airplane mode", "turn on airplane mode", "enable airplane mode":
		return flightRequest{action: "help"}
	}
	match := flightStart.FindStringSubmatch(key)
	if match == nil {
		return flightRequest{}
	}
	parts := flightPeriod.FindStringSubmatch(match[1])
	if parts == nil {
		return flightRequest{action: "help"}
	}
	n := parts[1]
	for i, name := range strings.Fields("one two three four five six seven eight nine ten eleven twelve") {
		if name == n {
			n = fmt.Sprint(i + 1)
			break
		}
	}
	spec := n + parts[2][:1]
	if parts[3] != "" {
		if parts[2][0] != 'h' {
			return flightRequest{action: "help"}
		}
		spec += parts[3] + "m"
	}
	d, err := time.ParseDuration(spec)
	if err != nil || d < time.Minute {
		return flightRequest{action: "help"}
	}
	return flightRequest{"on", d}
}

func flightControl(e *events.Message, j job, lid types.JID) flightRequest {
	x := e.Message.GetExtendedTextMessage().GetContextInfo()
	if !e.Info.IsFromMe || !own(e.Info.Sender, j.account, lid) || x.GetQuotedMessage() != nil || x.GetStanzaID() != "" || x.GetIsForwarded() || x.GetForwardingScore() != 0 ||
		j.quote != "" || j.photo != nil || j.document != nil || j.voice != nil || j.video != nil || j.audio != nil {
		return flightRequest{}
	}
	return parseFlight(j.prompt)
}

func flightUntil(db roomReader, account types.JID) (int64, error) {
	var until int64
	err := db.QueryRow("SELECT value FROM service WHERE key=?", "airplane:"+account.String()).Scan(&until)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return until, err
}

// The bridge runs isolated model calls with skill discovery disabled. Carry
// the selected skill in request context, never in chat history or saved notes.
//
//go:embed skills/whatsapp-text-first/SKILL.md
var textFirstSkill string

type replySkillKey struct{}

func (m *mailbox) withReplySkill(ctx context.Context, j job) context.Context {
	if m == nil {
		return ctx
	}
	until, err := flightUntil(m.db, j.account)
	if err != nil {
		m.problem(err)
		return ctx
	}
	if until <= time.Now().Unix() {
		return ctx
	}
	return context.WithValue(ctx, replySkillKey{}, until)
}

func textFirst(ctx context.Context) bool {
	until, _ := ctx.Value(replySkillKey{}).(int64)
	return until > time.Now().Unix()
}

func flightClock(until int64) string { return time.Unix(until, 0).Format("Mon Jan 2, 3:04 PM MST") }

// Commit the setting, deduplication key and acknowledgement together.
// Delivery stays independent of this temporary presentation preference.
func (m *mailbox) airplane(j job, req flightRequest, now time.Time) error {
	tx, err := m.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	a, d := j.account.String(), j.to.String()
	state, err := readRoom(tx, j.account, j.to)
	if err != nil || !state.accepts(j) {
		return err
	}
	row, err := tx.Exec("INSERT OR IGNORE INTO inbox(account,dest,mid,status,ts,room,sender,generation) VALUES(?,?,?,'done',?,?,?,?)", a, d, j.id, now.Unix(), j.room, j.sender.String(), j.generation)
	if err != nil {
		return err
	}
	if n, _ := row.RowsAffected(); n != 1 {
		return nil
	}
	until, err := flightUntil(tx, j.account)
	if err != nil {
		return err
	}
	if req.action == "on" || req.action == "off" {
		until = 0
		if req.action == "on" {
			until = now.Add(req.duration).Unix()
		}
		if _, err = tx.Exec("INSERT OR REPLACE INTO service(key,value) VALUES(?,?)", "airplane:"+a, until); err != nil {
			return err
		}
	}
	msg := "Airplane mode is off. Normal replies resumed."
	if req.action == "help" {
		msg = "Try “airplane mode for 4 hours”, “airplane mode status” or “resume attachments”."
	} else if until > now.Unix() {
		msg = "✈️ I’ll favor text until " + flightClock(until) + ". You can still ask for a file or image. Say “airplane mode off” to end early."
	}
	_, err = tx.Exec("INSERT INTO outgoing(account,dest,mid,topic,kind,filename,target,final,body,ts,room,sender) VALUES(?,?,?,-1,'text','',?,'✅',?,?,?,?)", a, d, whatsmeow.GenerateMessageID(), j.id, []byte(msg), now.Unix(), j.room, j.sender.String())
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	signalQueue(m.wake)
	return nil
}
