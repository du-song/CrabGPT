package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
)

type workspaceEntry struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
	Path string `json:"path"`
	Size int64  `json:"size"`
}

func (f savedFile) virtualPath() string { return workspaceSection(f.origin) + "/" + f.name }

type jsWorkspace struct {
	desk      *desk
	snapshot  []savedFile
	pending   []attachment
	readBytes int64
	written   int
}

func (w *jsWorkspace) entries() []workspaceEntry {
	var list []workspaceEntry
	for _, f := range w.snapshot {
		list = append(list, workspaceEntry{f.id, f.name, f.virtualPath(), f.size})
	}
	return list
}

type fileRequest struct {
	Op, Ref, Name string
	Data          []byte
}

func (w *jsWorkspace) handle(ctx context.Context, q fileRequest) any {
	fail := func(msg string) any { return map[string]string{"error": msg} }
	if w.desk == nil || ctx.Err() != nil {
		return fail("No workspace available")
	}
	switch q.Op {
	case "read":
		// Exact, catalogued names and IDs only. Never resolve an arbitrary path.
		for _, f := range w.snapshot {
			id := strconv.Itoa(f.id)
			if q.Ref != id && q.Ref != "#"+id && q.Ref != f.name && q.Ref != f.virtualPath() {
				continue
			}
			if w.readBytes+f.size > 64<<20 {
				return fail("Read limit of 64 MiB per run reached")
			}
			w.readBytes += f.size
			inputs, msg := w.desk.codeFiles(ctx, []savedFile{f})
			if msg != "" {
				return fail(msg)
			}
			return inputs[0]
		}
		return fail("File not found in this chat")
	case "write", "table", "chart":
		name := strings.TrimPrefix(q.Name, "outputs/")
		if name == "" || name != safeFilename(name) || strings.ContainsAny(name, "/\\") || strings.HasPrefix(name, ".") {
			return fail("Use a simple filename in outputs/")
		}
		if len(w.pending) >= 8 || len(q.Data) == 0 || len(q.Data) > maxFile-w.written {
			return fail("Use 1–8 nonempty files totaling at most 16 MiB")
		}
		for _, p := range w.pending {
			if p.name == name {
				return fail("Choose a different filename for each output in a run")
			}
		}
		if q.Op == "chart" {
			if fileKind(name) != "png" || len(q.Data) > 64<<10 {
				return fail("Use a PNG filename and a small data series")
			}
			data, err := fileOperation(ctx, "chart", "png", q.Data)
			if err != nil || len(data) > maxFile-w.written {
				return fail("Choose bar or line and supply 1–40 label and number pairs")
			}
			q.Data = data
		}
		if q.Op == "table" {
			kind := fileKind(name)
			if (kind != "xlsx" && kind != "csv") || len(q.Data) > 1<<20 {
				return fail("Use an XLSX or CSV table up to 1 MiB of JSON rows")
			}
			data, err := fileOperation(ctx, "write", kind, q.Data)
			if err != nil || len(data) > maxFile-w.written {
				return fail("Could not format the table. Use simple rows with a heading row first.")
			}
			q.Data = data
		}
		w.pending = append(w.pending, attachment{name, q.Data})
		w.written += len(q.Data)
		return map[string]string{"name": "outputs/" + name}
	default:
		return fail("Unknown workspace operation")
	}
}

func sendFrame(dst io.Writer, data []byte) error {
	if len(data) > 32<<20 {
		return errors.New("frame too large")
	}
	if err := binary.Write(dst, binary.BigEndian, uint32(len(data))); err != nil {
		return err
	}
	_, err := dst.Write(data)
	return err
}

// Treat all bytes from the JS process as untrusted, including malformed frames.
// Bound the number and total size of requests as well as the child lifetime.
func (w *jsWorkspace) exchange(ctx context.Context, cmd *exec.Cmd, initial []byte) error {
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	defer out.Close()
	if err = cmd.Start(); err != nil {
		return err
	}
	if err = sendFrame(in, initial); err == nil {
		budget := uint32(24 << 20)
		for n := 0; ; n++ {
			var size uint32
			err = binary.Read(out, binary.BigEndian, &size)
			if err == io.EOF {
				err = nil
				break
			}
			if err != nil {
				break
			}
			if n >= 128 || size == 0 || size > budget {
				err = errors.New("workspace request limit reached")
				break
			}
			budget -= size
			frame := make([]byte, size)
			if _, err = io.ReadFull(out, frame); err != nil {
				break
			}
			var q fileRequest
			if err = json.Unmarshal(frame, &q); err != nil {
				break
			}
			var answer []byte
			answer, err = json.Marshal(w.handle(ctx, q))
			if err != nil {
				break
			}
			if err = sendFrame(in, answer); err != nil {
				break
			}
		}
	}
	if err != nil {
		_ = cmd.Process.Kill()
	}
	in.Close()
	waitErr := cmd.Wait()
	if err != nil {
		return err
	}
	return waitErr
}

// Publish outputs only after the child exits successfully. A later file with
// the same display name gets its own number, preserving the previous contents.
func (w *jsWorkspace) publish(text string) result {
	if len(w.pending) == 0 {
		return say(text)
	}
	var names []string
	var last attachment
	for _, f := range w.pending {
		saved, err := w.desk.storeFile(f, "out")
		if err != nil {
			names = append(names, "Couldn't save "+f.name)
			continue
		}
		names = append(names, fmt.Sprintf("Saved #%d %s", saved.id, saved.name))
		last = f
		w.desk.activeID = saved.id
		w.desk.document = ""
		w.desk.download = f
	}
	if text != "" {
		names = append(names, short(text, 2000))
	}
	return result{text: strings.Join(names, "\n"), file: last, resend: true}
}
