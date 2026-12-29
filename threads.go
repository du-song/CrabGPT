package main

import (
	"database/sql"
	"errors"
	"fmt"
	"go.mau.fi/whatsmeow/types"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var newTopic = regexp.MustCompile(`(?i)^(?:start (?:a )?new thread|new thread|/thread new)(?: (?:called |named )?(.+))?$`)
var switchTopic = regexp.MustCompile(`(?i)^(?:switch to thread|open thread|use thread|/thread) #?([0-9]+)$`)

func (m *mailbox) selectTopic(j *job, id int64) error {
	_, err := m.db.Exec("INSERT OR REPLACE INTO selection VALUES(?,?,?)", j.account.String(), j.to.String(), id)
	if err == nil {
		j.topic = id
	}
	return err
}
func (m *mailbox) chooseTopic(j *job) (string, error) {
	if j.to.Server != types.GroupServer {
		return "", nil
	}
	a, d := j.account.String(), j.to.String()
	err := m.db.QueryRow("SELECT topic FROM selection WHERE account=? AND dest=?", a, d).Scan(&j.topic)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	// Anchor only to a message actually routed through this private chat.
	// Replies to a main-chat message fork once. Further replies reuse the fork.
	if j.quote != "" {
		var id int64
		err = m.db.QueryRow("SELECT topic FROM anchors WHERE account=? AND dest=? AND mid=?", a, d, j.quote).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			j.quoted = ""
			return "", nil
		}
		if err != nil {
			return "", err
		}
		if id == 0 {
			if _, err = m.db.Exec("INSERT OR IGNORE INTO topics(account,dest,title,root) VALUES(?,?,?,?)", a, d, "Reply", j.quote); err != nil {
				return "", err
			}
			if err = m.db.QueryRow("SELECT id FROM topics WHERE account=? AND dest=? AND root=?", a, d, j.quote).Scan(&id); err != nil {
				return "", err
			}
		}
		return "", m.selectTopic(j, id)
	}
	if !j.plain() {
		return "", nil
	}
	text := strings.TrimSpace(j.prompt)
	switch strings.ToLower(strings.TrimRight(text, ".!?")) {
	case "show threads", "show my threads", "list threads", "my threads", "/threads":
		rows, err := m.db.Query("SELECT id,title FROM topics WHERE account=? AND dest=? ORDER BY id DESC LIMIT 35", a, d)
		if err != nil {
			return "", err
		}
		defer rows.Close()
		lines := []string{fmt.Sprintf("Active thread #%d · #0 is the main chat", j.topic)}
		for rows.Next() {
			var id int64
			var title string
			if err = rows.Scan(&id, &title); err != nil {
				return "", err
			}
			lines = append(lines, fmt.Sprintf("#%d %s", id, title))
		}
		return strings.Join(lines, "\n") + "\nSay “new thread Travel”, “switch to thread 2” or “back to main chat”.", rows.Err()
	case "back to main chat", "back to main thread", "main thread", "/thread main":
		return "Back to the main chat.", m.selectTopic(j, 0)
	}
	if match := newTopic.FindStringSubmatch(text); match != nil {
		title := short(strings.TrimSpace(match[1]), 64)
		if title == "" {
			title = "Untitled"
		}
		res, err := m.db.Exec("INSERT INTO topics(account,dest,title) VALUES(?,?,?)", a, d, title)
		if err != nil {
			return "", err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Started thread #%d · %s", id, title), m.selectTopic(j, id)
	}
	if match := switchTopic.FindStringSubmatch(text); match != nil {
		id, err := strconv.ParseInt(match[1], 10, 64)
		title := "Main chat"
		if err == nil && id > 0 {
			err = m.db.QueryRow("SELECT title FROM topics WHERE account=? AND dest=? AND id=?", a, d, id).Scan(&title)
		}
		if err != nil {
			return "I couldn’t find that thread. Say “show threads”.", nil
		}
		return fmt.Sprintf("Now in thread #%d · %s", id, title), m.selectTopic(j, id)
	}
	return "", nil
}

// The quoted text came from WhatsApp, never the action classifier. Only use
// it to seed an empty conversation. History retention remains opt-in.
func (d *desk) seed(j job) {
	d.expire()
	if j.topic <= 0 || j.quoted == "" || len(d.history) != 0 {
		return
	}
	d.last = time.Now()
	d.history = []turn{{Question: "Quoted message for context only", Answer: strings.TrimPrefix(j.quoted, replyPrefix)}}
}
