package main

import (
	"context"
	"fmt"
	"go.mau.fi/whatsmeow/types"
	"os"
	"strings"
	"testing"
	"time"
)

func TestSessionLive(t *testing.T) {
	if os.Getenv("SESSION_TEST") != "1" {
		t.Skip()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	client := &appServer{}
	defer client.close()
	s := sessions{api: client}
	j := job{to: types.NewJID("999", types.GroupServer), account: types.NewJID("123", types.DefaultUserServer)}
	if _, err := s.search(ctx, j, ""); err != nil || len(s.list) == 0 {
		t.Fatalf("list %v", err)
	}
	t.Logf("listed %d sessions", len(s.list))
	if _, err := s.read(ctx, s.list[0].ID); err != nil {
		t.Fatal("read", err)
	}
	if _, err := s.newSession(ctx, j, "fm1"); err != nil || s.current.ID == "" {
		t.Fatal("new", err)
	}
	id := s.current.ID
	defer func() {
		if err := client.call(context.Background(), "thread/archive", params{"threadId": id}, nil); err != nil {
			t.Error("test archive", err)
		}
	}()
	t.Log("new", s.current.Status)
	j.prompt = "For this bridge integration check, reply only with the number equal to 21 plus 21. Do not use tools or change files."
	ack, err := s.submit(ctx, j, nil)
	if err != nil || s.watching == "" {
		t.Fatalf("submit %s %v", ack, err)
	}
	for range 42 {
		time.Sleep(time.Second)
		th, err := s.read(ctx, id)
		if err != nil {
			t.Fatal("read", err)
		}
		turns, err := s.recent(ctx, 1)
		if err != nil {
			t.Fatal("recent", err)
		}
		if len(turns) == 0 {
			continue
		}
		t.Log("state", th.Status, turns[0].Status, turns[0].ID == s.watching)
		if turns[0].Status == "completed" {
			if !strings.Contains(turns[0].final(), "42") {
				t.Fatal("missing answer")
			}
			break
		}
	}
	var messages []string
	enqueue := func(_ job, msg string) bool {
		messages = append(messages, msg)
		return true
	}
	s.notify(ctx, enqueue)
	s.notify(ctx, enqueue)
	if len(messages) != 1 || !strings.Contains(messages[0], "42") || s.subscribed || s.current.ID != id {
		t.Fatal("completion notification or subscription release failed")
	}
	s.detach()
	client.close()
	time.Sleep(time.Second)
	if _, err = s.search(ctx, j, ""); err != nil {
		t.Fatal(err)
	}
	for i, item := range s.list {
		if item.ID == id {
			j.prompt = fmt.Sprintf("/use %d", i+1)
			s.handle(ctx, j, nil)
			break
		}
	}
	if s.current.ID != id {
		t.Fatal("test session missing from list")
	}
	t.Log("reselected after disconnect", s.current.Status)
	j.prompt = "For this check reply only with the word done. Do not use tools or change files."
	old := s.watching
	_, err = s.submit(ctx, j, nil)
	if err != nil || old == s.watching {
		t.Fatal("follow up", err)
	}
	time.Sleep(400 * time.Millisecond)
	j.prompt = "Use uppercase for the reply."
	ack, err = s.submit(ctx, j, nil)
	if err != nil || !strings.HasPrefix(ack, "Update sent") {
		t.Fatal("steer", ack, err)
	}
	t.Log("verified completion, session selection and steering")
	ack, err = s.describe(ctx, true)
	if err != nil || !strings.HasPrefix(ack, "Stop requested") {
		t.Fatal("interrupt", ack, err)
	}
	time.Sleep(time.Second)
	turns, err := s.recent(ctx, 2)
	if err != nil || len(turns) < 2 || turns[0].Status != "interrupted" || !strings.Contains(historyText(turns), "42") {
		t.Fatal("verify stop/history", err)
	}
	t.Log("verified follow-up, interrupt and history")
}
