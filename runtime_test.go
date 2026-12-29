package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRuntimePaths(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "helper with spaces")
	if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CRAB_DENO", p)
	if got, err := tool("deno"); err != nil || got != p {
		t.Fatal(got, err)
	}
	for _, invalid := range []string{"./deno", p + "-missing"} {
		t.Setenv("CRAB_DENO", invalid)
		if _, err := tool("deno"); err == nil {
			t.Fatal("ignored invalid override", invalid)
		}
	}
	t.Setenv("CODEX_HOME", root)
	t.Setenv("CRAB_PROJECTS_DIR", root)
	t.Setenv("TZ", "Asia/Tokyo")
	if controlSocket() != filepath.Join(root, "app-server-control/app-server-control.sock") || projectsRoot() != root || localZone() != "Asia/Tokyo" {
		t.Fatal("wrong service paths or zone")
	}
	if err := checkSQLite(); err != nil {
		t.Fatal(err)
	}
}

func TestVoiceBudget(t *testing.T) {
	t.Setenv("CRAB_VOICE_THREADS", "")
	t.Setenv("CRAB_MODEL_LIMIT", "")
	for cpus, want := range map[int]int{1: 1, 2: 1, 4: 2, 6: 3, 8: 4, 32: 4} {
		if n, err := voiceThreads(cpus); n != want || err != nil {
			t.Fatal(cpus, n, err)
		}
	}
	t.Setenv("CRAB_VOICE_THREADS", "3")
	if n, err := voiceThreads(4); n != 3 || err != nil {
		t.Fatal(n, err)
	}
	if n, err := modelLimit(); n != 4 || err != nil {
		t.Fatal(n, err)
	}
	t.Setenv("CRAB_VOICE_THREADS", "0")
	if _, err := voiceThreads(4); err == nil {
		t.Fatal("invalid voice setting accepted")
	}
}

func TestModelBudget(t *testing.T) {
	for _, s := range []string{"0", "-1", "17", "auto"} {
		t.Setenv("CRAB_MODEL_LIMIT", s)
		if _, err := modelLimit(); err == nil {
			t.Fatal(s)
		}
	}
	t.Setenv("CRAB_MODEL_LIMIT", "1")
	n, err := modelLimit()
	if err != nil || n != 1 {
		t.Fatal(n, err)
	}
	s := make(slots, n)
	if err := s.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.acquire(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	s.release()
	if len(s) != 0 {
		t.Fatal("leaked slot")
	}
}

func TestPrivateActivity(t *testing.T) {
	j := localChat()
	j.id = "flight"
	j.prompt = "What’s running?"
	if !activityRequest(j) {
		t.Fatal("missed question")
	}
	j.room = 1
	if activityRequest(j) {
		t.Fatal("shared room")
	}
	j.room = 0
	j.quote = "quoted"
	if activityRequest(j) {
		t.Fatal("quoted message")
	}
	j.quote = ""
	m := testMail(t, t.TempDir())
	if err := m.airplane(j, parseFlight("airplane mode for 1 hour"), time.Now()); err != nil {
		t.Fatal(err)
	}
	j.id = "work"
	m.submit(j, "", "private prompt")
	if _, err := m.db.Exec("INSERT INTO work(account,dest,topic,stage,ts) VALUES(?,?,-3,'shared stage',?)", j.account.String(), j.to.String(), time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	task := scheduledTask{ID: 5, Account: j.account.String(), Group: j.to.String(), Next: time.Now().Add(time.Hour)}
	paused := task
	paused.Paused = true
	other := task
	other.Group = "other"
	b := bridge{mail: m, tasks: &scheduler{book: taskBook{Tasks: []scheduledTask{task, paused, other}}}}
	ui := &sessions{current: thread{ID: "1", Name: "demo", Cwd: "/project"}, recipient: j}
	out := b.activity(j, ui)
	for _, s := range []string{"demo", "queued", "1 active · 1 paused", "task #5", "Text preferred"} {
		if !strings.Contains(out, s) {
			t.Error(s, out)
		}
	}
	if strings.Contains(out, "shared stage") || strings.Contains(out, "private prompt") {
		t.Error(out)
	}
	ui.recipient.to = job{}.to
	if strings.Contains(b.activity(j, ui), "demo") {
		t.Fatal("other chat session visible")
	}
}
