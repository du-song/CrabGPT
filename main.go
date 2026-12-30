package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/skip2/go-qrcode"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

//go:embed setup.html
var page []byte

const address = "127.0.0.1:17439"

type state struct {
	Status string
	QR     string `json:",omitempty"`
}
type job struct {
	reply                             *waE2E.ContextInfo
	replyFile                         int
	id, quote, quoted, outID, excerpt string
	seq, topic, room                  int64
	sender                            types.JID
	account, to                       types.JID
	voice                             *waE2E.AudioMessage
	audio                             *waE2E.AudioMessage
	video                             *waE2E.VideoMessage
	photo                             *waE2E.ImageMessage
	document                          *waE2E.DocumentMessage
	reset                             bool
	prompt                            string
}
type bridge struct {
	stop    context.CancelFunc
	mail    *mailbox
	tasks   *scheduler
	ctx     context.Context
	setupMu sync.Mutex
	group   types.JID
	mu      sync.Mutex
	state   state
	token   string
	client  *whatsmeow.Client
}

func (b *bridge) set(status, qr string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.state = state{status, qr}
}
func (b *bridge) handle(raw any) {
	switch m := raw.(type) {
	case *events.Connected:
		b.set("connected", "")
		go b.setupGroup()
	case *events.LoggedOut:
		b.mu.Lock()
		b.group = types.EmptyJID
		b.mu.Unlock()
		b.set("unlinked", "")
	case *events.TemporaryBan:
		b.set("restricted", "")
	case *events.ClientOutdated:
		b.set("outdated", "")
	case *events.Disconnected:
		b.mu.Lock()
		if b.state.Status == "connected" {
			b.state = state{Status: "reconnecting"}
		}
		b.mu.Unlock()
	case *events.Message:
		phone := b.client.Store.GetJID().ToNonAD()
		b.mu.Lock()
		group := b.group
		b.mu.Unlock()
		now, lid := time.Now(), b.client.Store.GetLID()
		var room int64
		if m.Info.IsGroup && m.Info.Chat.Server == types.GroupServer && !phone.IsEmpty() {
			dest := m.Info.Chat
			if mode := roomCommand(m, phone, lid, now); mode != "" {
				if mode != "private" || dest == group {
					b.mail.problem(b.mail.changeRoom(job{account: phone, to: dest, id: m.Info.ID}, mode, m.Info.Timestamp.Unix()))
				}
				return
			}
			state, err := readRoom(b.mail.db, phone, dest)
			if err != nil {
				b.mail.problem(err)
				return
			}
			if state.mode == "off" || m.Info.Timestamp.Unix() < state.since {
				return
			}
			if state.mode == "on" {
				group, room = dest, state.epoch
			}
		}
		j, ok := routeScoped(m, phone, lid, group, now, room)
		if !ok || phone.IsEmpty() {
			return
		}
		if req := flightControl(m, j, lid); req.action != "" {
			b.mail.problem(b.mail.airplane(j, req, now))
			return
		}
		b.mail.problem(b.mail.push(j, m.Message))
	}
}
func (b *bridge) worker(ctx context.Context) {
	type conversation struct {
		account, to types.JID
		topic       int64
	}
	chats := make(map[conversation]*desk)
	api := &appServer{}
	defer api.close()
	ui := &sessions{api: api, reviewPath: ".state/selected-thread"}
	ui.detach()
	defer ui.detach()
	b.restoreAfterUpdate(ctx, ui, takeHandoff(".state/update-session"))
	updates := time.NewTicker(4 * time.Second)
	defer updates.Stop()
	inbox := time.NewTicker(3 * time.Second)
	defer inbox.Stop()
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	m := b.mail
	pool := automaticPool{m: m, done: make(chan *automaticJob, 4), run: b.runAutomatic}
	for {
		select {
		case <-ctx.Done():
			return
		case a := <-pool.done:
			pool.finish(a)
			continue
		case <-updates.C:
			if ui.current.ID != "" && !m.current(ui.recipient) {
				ui.detach()
				ui.list = nil
			}
			if ui.full != nil && !time.Now().Before(ui.full.expires) {
				ui.full = nil
			}
			b.notifySession(ctx, ui)
			continue
		case <-ticker.C:
			for key, d := range chats {
				d.expire()
				if time.Since(d.last) > time.Hour {
					delete(chats, key)
				}
			}
			continue
		case <-inbox.C:
		case <-m.incoming:
		}
		if !b.client.IsLoggedIn() || !b.client.IsConnected() {
			continue
		}
		j, status, err := m.next(b.owner())
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			m.problem(err)
			continue
		}
		// Keep draining even if an older message was interrupted or delayed.
		signalQueue(m.incoming)
		if !b.allowed(ctx, j) {
			// An unavailable private chat must not block unrelated groups.
			_, _ = m.db.Exec("UPDATE inbox SET retry=? WHERE seq=?", time.Now().Unix()+15, j.seq)
			continue
		}
		if status == "expired" {
			m.problem(m.deliver(j, result{reaction: "⚠️", text: "That control request expired. Check the current status before trying again."}, 0))
			continue
		}
		if status == "interrupted" {
			m.problem(m.deliver(j, result{reaction: "⚠️", text: "A request was interrupted by a restart. Check your jobs or session history before resending it."}, 0))
			continue
		}
		if !m.startInput(j) {
			continue
		}
		if j.room > 0 {
			// Negative topics are internal. A new activation always gets a
			// distinct desk, even in the original private group.
			j.topic = -j.room - 1
			key := conversation{j.account, j.to, j.topic}
			d := chats[key]
			if d == nil {
				d = m.openDesk(j)
				chats[key] = d
			}
			d.expire()
			if d.recording() && j.literal("/reset") {
				answer := b.resetGroup(j, d)
				m.problem(m.deliver(j, say(answer), 0))
				continue
			}
			if err = pool.enqueue(ctx, j, d, false); err != nil && !errors.Is(err, context.Canceled) {
				m.problem(m.deliver(j, say("I’m busy. Please try again in a moment."), 0))
			}
			continue
		}
		if ui.full != nil && j.to == ui.recipient.to && !j.fullControl() {
			ui.full = nil
		}
		previous := ui.current.ID
		var reply result
		if ui.current.ID == "" {
			reply.text, err = m.chooseTopic(&j)
		} else if j.to.Server == types.GroupServer {
			j.topic = -1
		}
		key := conversation{j.account, j.to, max(int64(0), j.topic)}
		d := chats[key]
		if d == nil {
			d = m.openDesk(j)
			chats[key] = d
		}
		d.seed(j)
		restart := false
		switch {
		case err != nil:
			m.problem(err)
			reply = result{reaction: "⚠️", text: "I couldn’t open that thread. Please try again."}
		case reply.text != "":
		case activityRequest(j):
			reply = say(b.activity(j, ui))
		case j.literal("check bridge update") || j.literal("check for bridge updates"):
			reply = say(releaseStatus("."))
		case j.literal("apply bridge update"):
			reply.text, restart = b.applyUpdate(j, ui)
		default:
			var handled bool
			reply.text, handled = m.jobCommand(j, d.prefs.Model)
			if handled {
				if strings.HasPrefix(reply.text, "Queued job #") {
					reply.reaction = "-"
				}
			} else if healthRequest(j) || automaticRequest(j, ui.current.ID != "") {
				if err = pool.enqueue(ctx, j, d, ui.current.ID != ""); err == nil {
					continue
				}
				m.problem(err)
				reply = result{text: "I couldn’t start that request. Check jobs and try again.", reaction: "⚠️"}
			} else {
				// Check a previous turn before steering it, without delaying job controls.
				if ui.watching != "" && j.prompt != "/chat" && !j.reviewControl() {
					b.notifySession(ctx, ui)
				}
				m.reaction(j, "⚙️")
				reply, err = b.process(ctx, j, d, ui)
				if ctx.Err() != nil {
					return
				}
				if err != nil {
					reply = errorReply(j)
					reply.reaction = "⚠️"
				}
				if ui.current.ID != "" && ui.recipient.id == j.id && ui.watching != "" {
					reply.reaction = "-"
				}
			}
		}
		if err = m.deliver(j, d.retain(reply), 0); err != nil {
			m.problem(err)
			if previous != ui.current.ID || j.reviewControl() {
				ui.detach()
			}
			_, _ = m.db.Exec("UPDATE inbox SET status='interrupted' WHERE seq=?", j.seq)
		}
		if restart {
			b.stop()
			return
		}
	}
}
func (b *bridge) pair(ctx context.Context) {
	qrctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	ch, err := b.client.GetQRChannel(qrctx)
	if err == nil {
		err = b.client.ConnectContext(ctx)
	}
	if err == nil {
		for item := range ch {
			switch item.Event {
			case "code":
				png, err := qrcode.Encode(item.Code, qrcode.Medium, 460)
				if err != nil {
					break
				}
				b.set("scan", base64.StdEncoding.EncodeToString(png))
			case "success":
				b.mu.Lock()
				if b.state.Status == "scan" {
					b.state = state{Status: "linking"}
				}
				b.mu.Unlock()
				return
			}
		}
	}
	b.mu.Lock()
	if b.state.Status == "starting" || b.state.Status == "scan" {
		b.state = state{Status: "expired"}
	}
	b.mu.Unlock()
}
func (b *bridge) serve(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src data:; connect-src 'self'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'")
	if r.Host != address {
		http.NotFound(w, r)
		return
	}
	if r.Method == "GET" && r.URL.Path == "/" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(page)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if r.Method == "GET" && r.URL.Path == "/health" {
		fmt.Fprint(w, b.state.Status)
		return
	}
	if r.Method != "POST" || r.URL.Path != "/status" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+b.token)) != 1 {
		http.NotFound(w, r)
		return
	}
	if r.URL.Query().Get("pair") == "1" && (b.state.Status == "ready" || b.state.Status == "expired") {
		b.state = state{Status: "starting"}
		go b.pair(ctx)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(b.state)
}
func main() {
	if len(os.Args) > 1 {
		if os.Args[1] == "transcript" && len(os.Args) <= 3 {
			if err := showTranscript(".state/mailbox.db", os.Args[2:], os.Stdout); err != nil {
				log.Fatal(err)
			}
			return
		}
		if len(os.Args) == 2 && os.Args[1] == "doctor" {
			if !doctor(os.Stdout) {
				os.Exit(1)
			}
			return
		}
		fmt.Fprintln(os.Stderr, "Usage: bridge [doctor | transcript [scope]]")
		os.Exit(2)
	}
	n, err := modelLimit()
	if err != nil {
		log.Fatal(err)
	}
	if _, err = voiceThreads(runtime.GOMAXPROCS(0)); err != nil {
		log.Fatal(err)
	}
	modelSlots = make(slots, n)
	if runBridge() {
		// Only a verified update requested in a standalone private message
		// reaches this point. The old listener and databases have closed.
		if err := syscall.Exec("./bridge", []string{"./bridge"}, os.Environ()); err != nil {
			log.Fatal("Updated bridge did not start")
		}
	}
}
func runBridge() bool {
	syscall.Umask(0077)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	listener, err := net.Listen("tcp4", address)
	if err != nil {
		log.Fatal(err)
	}
	if err = os.MkdirAll(".state", 0700); err != nil {
		log.Fatal(err)
	}
	db, err := sqlstore.New(ctx, "sqlite3", "file:.state/device.db?_foreign_keys=on&_busy_timeout=5000", nil)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	device, err := db.GetFirstDevice(ctx)
	if err != nil {
		log.Fatal(err)
	}
	store.SetOSInfo("Self Chat", [3]uint32{1, 0, 0})
	client := whatsmeow.NewClient(device, nil)
	client.ManualHistorySyncDownload = true
	client.DisableManualHistorySyncReceipt = true
	b := &bridge{ctx: ctx, client: client, token: rand.Text()}
	b.stop = cancel
	b.mail, err = openMailbox(".state")
	if err != nil {
		log.Fatal("Could not open bridge message queue")
	}
	defer b.mail.db.Close()
	b.tasks, err = newScheduler(".state/schedules.json", b)
	if err != nil {
		log.Print("Unable to load saved schedules. Scheduling disabled.")
	} else {
		go b.tasks.loop(ctx)
	}
	client.AddEventHandler(b.handle)
	defer client.Disconnect()
	go b.sender(ctx)
	go b.monitor(ctx)
	go b.workLoop(ctx)
	go b.reactionLoop(ctx)
	go b.worker(ctx)
	b.set("ready", "")
	if device.ID != nil {
		b.set("reconnecting", "")
		client.InitialAutoReconnect = true
		go func() {
			if client.ConnectContext(ctx) != nil {
				b.set("failed", "")
			}
		}()
	}
	url := "http://" + address + "/#" + b.token
	if err = os.WriteFile(".state/setup-url", []byte(strings.TrimSpace(url)), 0600); err != nil {
		log.Fatal(err)
	}
	server := &http.Server{ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { b.serve(ctx, w, r) })}
	go func() { <-ctx.Done(); server.Close() }()
	if err = server.Serve(listener); err != http.ErrServerClosed {
		log.Fatal(err)
	}
	return b.mail.draining.Load()
}
