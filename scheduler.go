package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

type taskBook struct {
	LastID int
	Tasks  []scheduledTask
}
type taskRun struct {
	cancel context.CancelFunc
	web    bool
}
type scheduler struct {
	mu       sync.Mutex
	path     string
	book     taskBook
	active   map[int]*taskRun
	now      func() time.Time
	allowed  func(context.Context, job) bool
	mail     *mailbox
	generate func(context.Context, scheduledTask) (string, error)
	send     func(context.Context, job, string, string) bool
}

func newScheduler(path string, b *bridge) (*scheduler, error) {
	s := &scheduler{path: path, mail: b.mail, active: make(map[int]*taskRun), now: time.Now, allowed: b.allowed, generate: func(ctx context.Context, t scheduledTask) (string, error) {
		if j, ok := t.recipient(); ok && (t.Spec.Kind == "prompt" || t.Spec.Kind == "briefing") {
			ctx = b.mail.withReplySkill(ctx, j)
		}
		return scheduledAnswer(ctx, t)
	}, send: b.sendNotice}
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if err == nil {
		if err = json.Unmarshal(data, &s.book); err != nil {
			return nil, err
		}
	}
	return s, nil
}
func (b *bridge) sendNotice(ctx context.Context, j job, id, text string) bool {
	if !j.chatTarget() || !b.allowed(ctx, j) || ctx.Err() != nil {
		return false
	}
	text = replyPrefix + short(text, 3800)
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	_, err := b.client.SendMessage(ctx, j.to, &waE2E.Message{Conversation: &text}, whatsmeow.SendRequestExtra{ID: id})
	return err == nil
}
func (t scheduledTask) recipient() (job, bool) {
	account, e := types.ParseJID(t.Account)
	group, g := types.ParseJID(t.Group)
	j := job{account: account, to: group, room: t.Room, generation: t.Generation}
	return j, t.Room >= 0 && e == nil && g == nil && !account.IsEmpty() && j.chatTarget()
}
func (t scheduledTask) belongs(j job) bool {
	return t.Account == j.account.String() && t.Group == j.to.String() && t.Room == j.room && t.Generation == j.generation
}

// Caller holds mu. Replace the file first so a positive chat reply always
// refers to a durable task. Zero ID is reserved for new entries.
func (s *scheduler) save(t scheduledTask, remove bool) error {
	next := taskBook{LastID: s.book.LastID, Tasks: make([]scheduledTask, 0, len(s.book.Tasks)+1)}
	for _, old := range s.book.Tasks {
		if old.ID != t.ID {
			next.Tasks = append(next.Tasks, old)
		}
	}
	if !remove {
		next.Tasks = append(next.Tasks, t)
		next.LastID = max(next.LastID, t.ID)
	}
	return s.saveBook(next)
}

// Caller holds s.mu.
func (s *scheduler) saveBook(next taskBook) error {
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(s.path), ".schedule-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(f.Name(), s.path)
	}
	if err == nil {
		s.book = next
	}
	return err
}

// Leaving a group must also stop any reminder already being generated.
func (s *scheduler) pauseGroup(account, group string, generation int64) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.book
	next.Tasks = append([]scheduledTask(nil), s.book.Tasks...)
	changed := false
	for i := range next.Tasks {
		t := &next.Tasks[i]
		if t.Account != account || t.Group != group || t.Generation != generation {
			continue
		}
		if r := s.active[t.ID]; r != nil {
			r.cancel()
			delete(s.active, t.ID)
		}
		if !t.Paused || t.Pending != "" {
			t.Paused = true
			t.Pending, t.MessageID = "", ""
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return s.saveBook(next)
}

const saveError = "I couldn’t save the schedule change on the bridge host. Check “show my tasks” before retrying."

func (s *scheduler) manage(j job, model string, in intent) string {
	if s == nil {
		return "Scheduling is unavailable. Check the bridge log on the bridge host."
	}
	if !j.chatTarget() || j.account.IsEmpty() || j.document != nil || j.photo != nil || j.audio != nil || j.video != nil {
		return "Use a separate message in this chat."
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mail != nil && !s.mail.current(j) {
		return "Chat unavailable."
	}
	var own []scheduledTask
	for _, t := range s.book.Tasks {
		if t.belongs(j) {
			own = append(own, t)
		}
	}
	if in.Action == "schedule" {
		if in.Task == nil {
			return "What should I send, and when?"
		}
		t, msg := buildSchedule(*in.Task, s.now())
		if msg != "" {
			return msg
		}
		for _, old := range own {
			if old.Spec == t.Spec && (old.Next.Equal(t.Next) || t.Spec.Repeat != "once" || old.Next.Sub(t.Next).Abs() < 30*time.Second) {
				return "Already scheduled.\n" + old.description()
			}
		}
		t.ID = s.book.LastID + 1
		t.Account = j.account.String()
		t.Group = j.to.String()
		t.Room = j.room
		t.Generation = j.generation
		t.Model = model
		if err := s.save(t, false); err != nil {
			return saveError
		}
		return "Scheduled for this chat.\n" + t.description() + fmt.Sprintf("\nSay “cancel task %d” to stop it.", t.ID)
	}
	if len(own) == 0 {
		return "No scheduled tasks in this chat. Try “Remind me in 20 minutes to stretch.”"
	}
	id, _ := strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(in.Argument), "#"))
	if in.Action == "tasks" || id < 1 {
		lines := []string{"Scheduled tasks · say “pause task 2”, “resume task 2” or “cancel task 2”."}
		for _, t := range own {
			if id < 1 || t.ID == id {
				lines = append(lines, t.description())
			}
		}
		return strings.Join(lines, "\n")
	}
	for _, t := range own {
		if t.ID != id {
			continue
		}
		msg := fmt.Sprintf("Cancelled task #%d.", id)
		switch in.Action {
		case "cancel_task":
		case "pause_task":
			t.Paused = true
			msg = fmt.Sprintf("Paused task #%d.", id)
		case "resume_task":
			if !t.Paused {
				return "Already active.\n" + t.description()
			}
			if !t.Next.After(s.now()) && t.Spec.Repeat != "once" {
				t.Next = t.following(s.now())
				if t.Next.IsZero() {
					return "That schedule has ended. Create a new task."
				}
				if t.Pending != "" {
					t.Matched = false
				}
				t.Pending = ""
				t.MessageID = ""
				t.Failures = 0
			}
			t.Paused = false
			t.Retry = time.Time{}
			msg = "Resumed.\n" + t.description()
		default:
			return "Say “show my tasks” to see available schedules."
		}
		if err := s.save(t, in.Action == "cancel_task"); err != nil {
			return saveError
		}
		if running := s.active[id]; running != nil {
			running.cancel()
			delete(s.active, id)
		}
		return msg
	}
	return "I couldn’t find that task in this chat. Say “show my tasks”."
}

const noAlert = "NO_ALERT"

func scheduledAnswer(ctx context.Context, t scheduledTask) (string, error) {
	if t.Spec.Kind == "reminder" {
		return t.Spec.Body, nil
	}
	loc, err := t.Spec.location()
	if err != nil {
		return "", err
	}
	opt := requestOptions{model: t.Model, scheduled: t.Spec.Kind}
	prompt := fmt.Sprintf("Current local time %s. Task follows.\n%s", time.Now().In(loc).Format(time.RFC1123), t.Spec.Body)
	res, err := query(ctx, nil, prompt, nil, opt)
	if err != nil || res.text == "" {
		return "", errors.New("no result")
	}
	if t.Spec.Kind == "monitor" {
		value, url, ok := strings.Cut(res.text, "\n")
		value, prefixed := strings.CutPrefix(value, "VALUE ")
		value = strings.Join(strings.Fields(value), " ")
		url = strings.TrimSpace(url)
		if !ok || !prefixed || value == "" || len(value) > 500 || !publicURL(url) || strings.EqualFold(value, "UNKNOWN") {
			return "", errors.New("no verified value")
		}
		return value + "\n" + url, nil
	}
	if t.Spec.Kind == "watch" {
		if res.text == noAlert {
			return noAlert, nil
		}
		text, ok := strings.CutPrefix(res.text, "ALERT ")
		if !ok {
			return "", errors.New("inconclusive web check")
		}
		res.text = strings.TrimSpace(text)
	}
	if t.Spec.Kind != "prompt" {
		found := false
		for _, url := range httpLink.FindAllString(res.text, -1) {
			if publicURL(url) {
				found = true
				break
			}
		}
		if !found {
			return "", errors.New("no public source")
		}
	}
	return res.text, nil
}
func (s *scheduler) loop(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		s.tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
func (s *scheduler) tick(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	busy := 0
	for _, r := range s.active {
		if r.web {
			busy++
		}
	}
	for _, t := range s.book.Tasks {
		if t.Paused || t.Next.After(now) || t.Retry.After(now) || s.active[t.ID] != nil {
			continue
		}
		web := t.Spec.Kind != "reminder" && t.Pending == ""
		if len(s.active) >= 5 || web && busy >= 2 {
			continue
		}
		if web {
			busy++
		}
		child, cancel := context.WithTimeout(ctx, 4*time.Minute)
		run := &taskRun{cancel, web}
		s.active[t.ID] = run
		go s.execute(child, t, run)
	}
}
func (s *scheduler) record(t scheduledTask, r *taskRun, remove bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active[t.ID] != r {
		return false
	}
	if err := s.save(t, remove); err != nil {
		log.Print("Unable to save notification state")
		return false
	}
	return true
}
func (s *scheduler) advance(t scheduledTask, r *taskRun) {
	t.Next = t.following(s.now())
	t.Failures = 0
	t.Pending = ""
	t.MessageID = ""
	t.Retry = time.Time{}
	s.record(t, r, t.Next.IsZero())
}
func (s *scheduler) execute(ctx context.Context, t scheduledTask, r *taskRun) {
	defer func() {
		r.cancel()
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.active[t.ID] == r {
			delete(s.active, t.ID)
		}
	}()
	j, ok := t.recipient()
	if !ok {
		return
	}
	retry := func() {
		t.Retry = s.now().Add(time.Minute)
		s.record(t, r, false)
	}
	if !t.End.IsZero() && s.now().After(t.End.Add(time.Minute)) && t.Pending == "" {
		s.record(t, r, true)
		return
	}
	if j.room > 0 && s.mail != nil {
		// A retired shared activation is never reused, even in the same group.
		if state, err := readRoom(s.mail.db, j.account, j.to); err == nil && !state.accepts(j) {
			s.record(t, r, true)
			return
		}
	}
	if !s.allowed(ctx, j) {
		retry()
		return
	}
	if t.Pending == "" {
		text, err := s.generate(ctx, t)
		if ctx.Err() == context.Canceled {
			return
		}
		if ctx.Err() == context.DeadlineExceeded {
			err = ctx.Err()
		}
		if err != nil {
			t.Failures++
			if t.Failures < 3 {
				retry()
				return
			}
			t.Pending = fmt.Sprintf("Task #%d couldn’t complete this check. I couldn’t verify a result for %s", t.ID, short(t.Spec.Body, 160))
		} else {
			if t.Spec.Kind == "monitor" {
				value, source, _ := strings.Cut(text, "\n")
				previous := t.Baseline
				t.Baseline = value
				if previous == "" || strings.EqualFold(previous, value) {
					s.advance(t, r)
					return
				}
				text = short(t.Spec.Body, 230) + "\n" + previous + " → " + value + "\n" + source
			}
			if t.Spec.Kind == "watch" {
				matched := text != noAlert
				notify := matched && !t.Matched
				t.Matched = matched
				if !notify {
					s.advance(t, r)
					return
				}
			}
			label := map[string]string{"reminder": "Reminder", "watch": "Alert", "monitor": "Change", "prompt": "Scheduled task", "briefing": "Briefing"}[t.Spec.Kind]
			t.Pending = fmt.Sprintf("%s #%d\n%s", label, t.ID, short(text, 3550))
		}
		// Save the message and reuse its ID on retries, including after restart.
		var seed [9]byte
		rand.Read(seed[:])
		t.MessageID = whatsmeow.WebMessageIDPrefix + strings.ToUpper(hex.EncodeToString(seed[:]))
		if !s.record(t, r, false) {
			return
		}
	}
	if ctx.Err() != nil {
		return
	}
	if !s.send(ctx, j, t.MessageID, t.Pending) {
		retry()
		return
	}
	s.advance(t, r)
}
