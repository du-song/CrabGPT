package main

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
	"unicode"

	"go.mau.fi/whatsmeow/types"
)

func (j job) scope() string { return strings.TrimSuffix(deskPath("", j), ".json") }

// Keep the original hash for existing data. A deletion permanently retires
// the generation, even if WhatsApp later reuses the same chat ID.
func legacyPrivate(folder string, j job) bool {
	for _, path := range []string{deskPath(folder, j), filepath.Join(folder, "workspaces", j.scope())} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			return true
		}
	}
	return false
}

func indexWorkspaces(tx *sql.Tx, folder string) error {
	var exists bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='workspaces')").Scan(&exists); err != nil || exists {
		return err
	}
	if _, err := tx.Exec(`CREATE TABLE workspaces (
 scope TEXT PRIMARY KEY,account TEXT NOT NULL,dest TEXT NOT NULL,generation INTEGER NOT NULL,room INTEGER NOT NULL,
 name TEXT NOT NULL DEFAULT '', status TEXT NOT NULL, changed INTEGER NOT NULL, reason TEXT NOT NULL DEFAULT '',
 UNIQUE(account,dest,generation,room))`); err != nil {
		return err
	}
	// Early self chats were stored before explicit activation existed.
	accounts, err := tx.Query("SELECT account FROM rooms UNION SELECT account FROM inbox WHERE account IS NOT NULL")
	if err != nil {
		return err
	}
	var owners []string
	for accounts.Next() {
		var a string
		if err = accounts.Scan(&a); err != nil {
			accounts.Close()
			return err
		}
		owners = append(owners, a)
	}
	if err = accounts.Err(); err != nil {
		return err
	}
	for _, a := range owners {
		j, err := storedJob(a, a, 0, 0)
		if err != nil {
			continue
		}
		var last int64
		if err = tx.QueryRow("SELECT coalesce(max(ts),0) FROM transcript WHERE scope=?", j.scope()).Scan(&last); err != nil {
			return err
		}
		if last == 0 && !legacyPrivate(folder, j) {
			continue
		}
		if _, err = tx.Exec("INSERT OR IGNORE INTO rooms(account,dest,mode,epoch,since) VALUES(?,?,'private',0,?)", a, a, max(last, 1)); err != nil {
			return err
		}
	}
	// Older installations have no record of the cause of a departure.
	rows, err := tx.Query(`SELECT account,dest,mode,epoch,since,CASE WHEN mode='on' THEN epoch ELSE 0 END FROM rooms
 UNION SELECT account,dest,mode,epoch,since,0 FROM rooms WHERE mode='on'
 UNION SELECT r.account,r.dest,r.mode,r.epoch,r.since,i.room FROM rooms r JOIN inbox i USING(account,dest) WHERE i.room>0`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var a, d, mode string
		var epoch, since, room int64
		if err = rows.Scan(&a, &d, &mode, &epoch, &since, &room); err != nil {
			return err
		}
		j, e := storedJob(a, d, room, 0)
		if e != nil {
			return e
		}
		if room == 0 && mode == "on" {
			var found bool
			if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM transcript WHERE scope=?)", j.scope()).Scan(&found); err != nil {
				return err
			}
			if !found && !legacyPrivate(folder, j) {
				continue
			}
		}
		status, reason := "Disabled", ""
		if mode == "off" && epoch == 0 {
			status, reason = "Archived", "prior departure"
		} else if epoch > 0 && (room == 0 && mode == "private" || room > 0 && mode == "on" && room == epoch) {
			status = "Active"
		}
		if _, err = tx.Exec("INSERT INTO workspaces(scope,account,dest,generation,room,status,changed,reason) VALUES(?,?,?,0,?,?,?,?)", j.scope(), a, d, room, status, since, reason); err != nil {
			return err
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	_, err = tx.Exec("UPDATE rooms SET generation=1,deleted=since WHERE mode='off' AND epoch=0")
	return err
}

func storedJob(account, dest string, room, generation int64) (job, error) {
	a, e := types.ParseJID(account)
	d, f := types.ParseJID(dest)
	j := job{account: a, to: d, room: room, generation: generation}
	if e != nil || f != nil || a.IsEmpty() || !j.chatTarget() || room < 0 || generation < 0 {
		return job{}, errors.New("invalid workspace identity")
	}
	return j, nil
}

func markWorkspace(tx *sql.Tx, j job, s roomState, stamp int64) error {
	a, d := j.account.String(), j.to.String()
	if _, err := tx.Exec("UPDATE workspaces SET status='Disabled',changed=? WHERE account=? AND dest=? AND generation=? AND status='Active'", stamp, a, d, j.generation); err != nil {
		return err
	}
	if s.mode == "off" {
		return nil
	}
	if s.mode == "on" {
		j.room = s.epoch
	}
	_, err := tx.Exec(`INSERT INTO workspaces(scope,account,dest,generation,room,name,status,changed) VALUES(?,?,?,?,?,?,'Active',?)
 ON CONFLICT(scope) DO UPDATE SET status='Active',changed=excluded.changed,name=CASE WHEN excluded.name='' THEN name ELSE excluded.name END WHERE status!='Archived'`, j.scope(), a, d, j.generation, j.room, j.chatName, stamp)
	return err
}

func workspaceLock(folder string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(folder, "workspace.lock"), os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("workspace in use. Stop CrabGPT before confirming a purge")
	}
	return f, nil
}

type workspaceRecord struct {
	j                           job
	scope, name, status, reason string
	changed, last, messages     int64
}

func workspaceRecords(db *sql.DB, archived bool, cutoff int64) ([]workspaceRecord, error) {
	rows, err := db.Query(`WITH activity AS (
 SELECT account,dest,generation,room,max(ts) AS last FROM inbox GROUP BY account,dest,generation,room
 ), history AS (
 SELECT scope,max(ts) AS last,count(*) AS turns FROM transcript GROUP BY scope
 )
 SELECT w.account,w.dest,w.room,w.generation,w.scope,w.name,w.status,w.reason,w.changed,
 coalesce(nullif(max(coalesce(h.last,0),coalesce(i.last,0)),0),w.changed) AS last_active,coalesce(h.turns,0)
 FROM workspaces w LEFT JOIN history h USING(scope) LEFT JOIN activity i USING(account,dest,generation,room)
 WHERE (?=0 OR w.status='Archived') AND (?=0 OR w.changed<?)
 ORDER BY last_active DESC,w.scope`, archived, cutoff, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []workspaceRecord
	for rows.Next() {
		var r workspaceRecord
		var account, dest string
		var room, generation int64
		if err = rows.Scan(&account, &dest, &room, &generation, &r.scope, &r.name, &r.status, &r.reason, &r.changed, &r.last, &r.messages); err != nil {
			return nil, err
		}
		r.j, err = storedJob(account, dest, room, generation)
		if err != nil || r.scope != r.j.scope() {
			return nil, errors.New("workspace identity mismatch")
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

func workspaceCommand(folder string, args []string, w io.Writer) error {
	purge, confirm, archived := args[0] == "purge", false, false
	var cutoff int64
	usage := errors.New("usage: bridge workspaces [--archived] | bridge purge --older-than 90d [--confirm]")
	if purge {
		if len(args) < 3 || len(args) > 4 || args[1] != "--older-than" || !strings.HasSuffix(args[2], "d") {
			return usage
		}
		days, err := strconv.Atoi(strings.TrimSuffix(args[2], "d"))
		if err != nil || days < 1 || days > 36500 {
			return usage
		}
		cutoff = time.Now().Unix() - int64(days)*86400
		if cutoff <= 0 {
			return usage
		}
		archived = true
		if len(args) == 4 {
			if args[3] != "--confirm" {
				return usage
			}
			confirm = true
			lock, err := workspaceLock(folder)
			if err != nil {
				return err
			}
			defer lock.Close()
		}
	} else if len(args) == 2 && args[1] == "--archived" {
		archived = true
	} else if len(args) != 1 {
		return usage
	}
	mode := "ro"
	if confirm {
		mode = "rw"
	}
	db, err := sql.Open("sqlite3", "file:"+filepath.Join(folder, "mailbox.db")+"?mode="+mode+"&_busy_timeout=5000&_secure_delete=on")
	if err != nil {
		return err
	}
	defer db.Close()
	records, err := workspaceRecords(db, archived, cutoff)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "STATUS\tCHAT\tTYPE\tLAST ACTIVE\tFILES (KiB)\tTURNS\tWORKSPACE\tARCHIVED\tREASON")
	for _, r := range records {
		name, kind := r.name, "Solo"
		if r.j.selfChat() {
			name, kind = "Message yourself", "Self"
		} else if r.j.room > 0 {
			kind = "Shared"
		}
		if name == "" {
			name = "Group"
		}
		name = strings.Map(func(c rune) rune {
			if unicode.IsPrint(c) {
				return c
			}
			return ' '
		}, name)
		var size int64
		path := filepath.Join(folder, "workspaces", r.scope)
		err = filepath.WalkDir(path, func(p string, e os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if e.Type().IsRegular() {
				info, err := e.Info()
				if err != nil {
					return err
				}
				size += info.Size()
			}
			return nil
		})
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		date := "-"
		if r.status == "Archived" {
			date = time.Unix(r.changed, 0).Format(time.DateOnly)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%d\t%s\t%s\t%s\n", r.status, name, kind, time.Unix(r.last, 0).Format(time.DateOnly), (size+1023)/1024, r.messages, r.scope, date, r.reason)
	}
	if err = tw.Flush(); err != nil {
		return err
	}
	if !purge {
		return nil
	}
	if !confirm {
		fmt.Fprintf(w, "Preview only. %d archived workspace(s) eligible.\n", len(records))
		return nil
	}
	for _, r := range records {
		if err = purgeWorkspace(folder, db, r, cutoff); err != nil {
			return err
		}
	}
	fmt.Fprintf(w, "Removed %d archived workspace(s).\n", len(records))
	return nil
}

// Confirmation requires exclusive access to the scheduling file. Each step
// can be repeated if interrupted before the catalog transaction commits.
func purgeWorkspace(folder string, db *sql.DB, r workspaceRecord, cutoff int64) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	j := r.j
	a, d := j.account.String(), j.to.String()
	state, err := readRoom(tx, j.account, j.to)
	if err != nil {
		return err
	}
	if state.generation <= j.generation || r.scope != j.scope() {
		return errors.New("refusing to purge a current workspace")
	}
	res, err := tx.Exec("DELETE FROM workspaces WHERE scope=? AND status='Archived' AND changed<?", r.scope, cutoff)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errors.New("archive changed")
	}
	for _, table := range []string{"reply_index", "digests", "transcript"} {
		if _, err = tx.Exec("DELETE FROM "+table+" WHERE scope=?", r.scope); err != nil {
			return err
		}
	}
	if _, err = tx.Exec("DELETE FROM inbox WHERE account=? AND dest=? AND generation=? AND room=?", a, d, j.generation, j.room); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM work WHERE account=? AND dest=? AND generation=? AND ((?=0 AND topic>=-1) OR topic=?)", a, d, j.generation, j.room, -j.room-1); err != nil {
		return err
	}
	s, err := newScheduler(filepath.Join(folder, "schedules.json"), &bridge{})
	if err != nil {
		return err
	}
	next := taskBook{LastID: s.book.LastID}
	for _, t := range s.book.Tasks {
		if !t.belongs(j) {
			next.Tasks = append(next.Tasks, t)
		}
	}
	if len(next.Tasks) != len(s.book.Tasks) {
		if err = s.saveBook(next); err != nil {
			return err
		}
	}
	root, err := os.OpenRoot(folder)
	if err != nil {
		return err
	}
	defer root.Close()
	if err = root.RemoveAll(filepath.Join("workspaces", r.scope)); err != nil {
		return err
	}
	if err = root.Remove(r.scope + ".json"); err != nil && !os.IsNotExist(err) {
		return err
	}
	return tx.Commit()
}
