package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// Exercise the regular CLI planner and the isolated reply worker separately.
func cacheFixture(t *testing.T) (*roomFixture, string) {
	t.Helper()
	t.Setenv("CRAB_TRANSCRIPTS", "1")
	cli := historyModel(t)
	raw, err := os.ReadFile(cli)
	if err != nil {
		t.Fatal(err)
	}
	fake := `if [ "$1" = app-server ]; then
 echo start >> "$0.starts"
 read -r init
 echo '{"id":1,"result":{}}'
 read -r ready
 read -r start
 isolated=true
 if [ -f "$0.unsafe" ]; then isolated=false; fi
 echo '{"id":2,"result":{"thread":{"id":"00000000-0000-0000-0000-000000000001","ephemeral":true},"approvalPolicy":"never","modelProvider":"openai","sandbox":{"type":"readOnly"},"isolatedDynamicTools":' "$isolated" '}}'
 while IFS= read -r turn; do
  printf '%s\n' "$turn" >> "$0.turns"
  answer=ok
  case "$turn" in
   *'\"Current\":\"lookup\"'*) answer=CRAB_NEEDS_TOOLS;;
   *stall*) read -r more; exit;;
  esac
  echo '{"id":3,"result":{"turn":{"id":"a"}}}'
  echo '{"method":"item/completed","params":{"threadId":"00000000-0000-0000-0000-000000000001","turnId":"a","item":{"type":"agentMessage","text":"'$answer'"}}}'
  echo '{"method":"turn/completed","params":{"threadId":"00000000-0000-0000-0000-000000000001","turn":{"id":"a","status":"completed"}}}'
 done
 exit
fi
`
	if err = os.WriteFile(cli, []byte(strings.Replace(string(raw), "case ", fake+"case ", 1)), 0700); err != nil {
		t.Fatal(err)
	}
	f := newRoomFixture(t)
	f.mail.cache = &chatCache{}
	t.Cleanup(f.mail.cache.close)
	f.send(f.owner, "/crab on")
	return f, cli
}

func TestChatCacheConversation(t *testing.T) {
	f, cli := cacheFixture(t)
	p := automaticPool{m: f.mail, run: f.runAutomatic, done: make(chan *automaticJob, 4)}
	var d *desk
	send := func(msg, want string) {
		t.Helper()
		f.send(f.guest, msg)
		j := f.get(t)
		j.topic = -j.room - 1
		if d == nil {
			d = f.mail.openDesk(j)
		}
		if err := p.enqueue(t.Context(), j, d, false); err != nil {
			t.Fatal(err)
		}
		if got := takeAutomatic(t, &p).reply.text; got != want {
			t.Fatalf("want %q, got %q", want, got)
		}
	}
	read := func(ext string) string {
		t.Helper()
		data, err := os.ReadFile(cli + ext)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	send("amber", "ok")
	send("coral", "ok")
	if read(".starts") != "start\n" || strings.Count(read(".turns"), "amber") != 1 || !strings.Contains(read(".turns"), "coral") {
		t.Fatal("follow-up resent history or restarted")
	}
	d.prefs.Notes = []string{"use metric units"}
	send("green", "ok")
	if strings.Count(read(".starts"), "start") != 2 || strings.Count(read(".turns"), "amber") != 2 {
		t.Fatal("changed preferences must reload the full history")
	}
	send("lookup", "Acknowledged reply")
	if !strings.Contains(read(".answer"), "green") || len(f.mail.cache.idle) != 0 {
		t.Fatal("tool fallback lost history")
	}
	send("again", "ok")
	d.memory("/reset", "")
	if len(f.mail.cache.idle) != 0 {
		t.Fatal("reset left a worker alive")
	}
	send("fresh", "ok")
	turns := strings.Split(strings.TrimSpace(read(".turns")), "\n")
	if strings.Contains(turns[len(turns)-1], "amber") {
		t.Fatal("reset leaked history")
	}
	f.send(f.owner, "/crab off")
	if len(f.mail.cache.idle) != 0 {
		t.Fatal("room disabled with cached session")
	}
}

func TestChatCacheIsolation(t *testing.T) {
	f, cli := cacheFixture(t)
	pool := f.mail.cache
	opt := requestOptions{cache: pool, cacheKey: "one", question: "alpha"}
	run := func(q string, history []turn) *chatWorker {
		t.Helper()
		opt.question = q
		r, err := query(t.Context(), history, q, nil, opt)
		if err != nil || r.text != "ok" {
			t.Fatal(r.text, err)
		}
		return pool.idle[opt.cacheKey]
	}
	first := run("alpha", nil)
	h := []turn{{"alpha", "ok"}}
	opt.cacheKey = "two"
	if w := run("beta", h); w == first {
		t.Fatal("cross-chat reuse")
	}
	opt.cacheKey = "one"
	if w := run("gamma", []turn{{"different", "ok"}}); w == first {
		t.Fatal("reused after history edit")
	}
	pool.drop("one")
	if err := os.WriteFile(cli+".unsafe", nil, 0600); err != nil {
		t.Fatal(err)
	}
	r, err := query(t.Context(), nil, "sensitive", nil, opt)
	sent, _ := os.ReadFile(cli + ".turns")
	if err != nil || r.text != "Acknowledged reply" || strings.Contains(string(sent), "sensitive") {
		t.Fatal("failed to reject unisolated worker")
	}
}

func TestChatCacheIdleTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := &chatCache{}
		defer pool.close()
		pool.put("chat", &chatWorker{}, 0)
		time.Sleep(24*time.Hour - time.Minute)
		synctest.Wait()
		w, rev := pool.take("chat")
		if w == nil {
			t.Fatal("worker expired before 24 hours")
		}
		pool.put("chat", w, rev)
		time.Sleep(24*time.Hour - time.Minute)
		synctest.Wait()
		pool.mu.Lock()
		current := pool.idle["chat"]
		pool.mu.Unlock()
		if current != w {
			t.Fatal("reuse did not restart the idle timer")
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if remaining, _ := pool.take("chat"); remaining != nil {
			t.Fatal("worker still active after 24 hours idle")
		}
	})
}

func TestChatCacheLifetime(t *testing.T) {
	pool := &chatCache{}
	defer pool.close()
	for _, key := range []string{"one", "two", "three", "four"} {
		pool.put(key, &chatWorker{}, 0)
	}
	if len(pool.idle) != cacheCapacity || pool.idle["one"] != nil {
		t.Fatal("idle workers not bounded")
	}
	w, revision := pool.take("two")
	pool.drop("two")
	pool.put("two", w, revision)
	if pool.idle["two"] != nil {
		t.Fatal("pre-reset turn reentered cache")
	}
	pool.close()
	pool.put("five", &chatWorker{}, pool.revision)
	if len(pool.idle) > 0 {
		t.Fatal("worker survived shutdown")
	}
}

func TestChatCacheCancellation(t *testing.T) {
	f, _ := cacheFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	_, err := query(ctx, nil, "stall", nil, requestOptions{cache: f.mail.cache, cacheKey: "test", question: "stall"})
	if err == nil || ctx.Err() == nil || len(f.mail.cache.idle) != 0 {
		t.Fatal("canceled worker should be discarded")
	}
}

func TestChatCacheLive(t *testing.T) {
	if os.Getenv("LIVE_TEST") != "1" {
		t.Skip()
	}
	pool := &chatCache{}
	defer pool.close()
	h := []turn{{"What is the station code?", "WILLOW-594"}, {"Example schedule", strings.Repeat("The train stops at the park. ", 240)}}
	opt := requestOptions{cache: pool, cacheKey: filepath.Join(t.TempDir(), "demo"), generate: true}
	var worker *chatWorker
	for _, q := range []string{"Reply with just the word ready.", "Return only the station code from our earlier conversation."} {
		opt.question = q
		r, err := query(t.Context(), h, q, nil, opt)
		w := pool.idle[opt.cacheKey]
		if err != nil || w == nil {
			t.Fatal("no isolated chat worker", err)
		}
		if worker != nil && (worker != w || !strings.Contains(r.text, "WILLOW-594")) {
			t.Fatal("follow-up lost context")
		}
		t.Logf("answer input %d, cached %d", w.usage.InputTokens, w.usage.CachedInputTokens)
		worker = w
		h = append(h, turn{q, r.text})
	}
}
