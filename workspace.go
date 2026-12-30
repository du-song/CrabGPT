package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const maxFile = 16 << 20

// Serialise assignment of file numbers across foreground and background jobs.
var workspaceWrites sync.Mutex

// Numbered filenames are the durable index.
// No message, tool output or filename is treated as a path.
type savedFile struct {
	id                 int
	name, disk, origin string
	date               time.Time
	size               int64
}

func (d *desk) workspace() string {
	if d.shared != "" {
		return d.shared
	}
	return filepath.Join(filepath.Dir(d.path), "workspaces", strings.TrimSuffix(filepath.Base(d.path), ".json"))
}
func safeFilename(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	name = strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("._- ()", r) {
			return r
		}
		return '_'
	}, name)
	name = strings.Trim(name, ". ")
	if name == "" {
		return "Attachment.bin"
	}
	ext := filepath.Ext(name)
	if len(ext) > 18 {
		ext = ""
	}
	base := strings.TrimSuffix(name, ext)
	if len(base) > 130 {
		base = base[:130]
		base = strings.ToValidUTF8(base, "")
	}
	return base + ext
}

var entryName = regexp.MustCompile(`^([0-9]{9})-(in|out)-(.+)$`)

func workspaceSection(origin string) string {
	if origin == "in" {
		return "uploads"
	}
	return "outputs"
}

// Walk only fixed directories below the private state directory. Never follow
// links in workspace components, even if someone placed one there manually.
func (d *desk) section(section string, create bool) (*os.Root, error) {
	if d.path == "" {
		return nil, os.ErrInvalid
	}
	dir, err := os.OpenRoot(filepath.Dir(d.path))
	if err != nil {
		return nil, err
	}
	parts := []string{"workspaces", filepath.Base(d.workspace())}
	if section != "" {
		parts = append(parts, section)
	}
	for _, part := range parts {
		if create {
			if err = dir.Mkdir(part, 0700); err != nil && !os.IsExist(err) {
				dir.Close()
				return nil, err
			}
		}
		info, err := dir.Lstat(part)
		if err != nil {
			dir.Close()
			return nil, err
		}
		if !info.IsDir() {
			dir.Close()
			return nil, os.ErrInvalid
		}
		next, err := dir.OpenRoot(part)
		dir.Close()
		if err != nil {
			return nil, err
		}
		dir = next
	}
	return dir, nil
}
func (d *desk) catalog() ([]savedFile, error) {
	var files []savedFile
	// Include the original flat layout without moving any existing files.
	for _, section := range []string{"", "uploads", "outputs"} {
		dir, err := d.section(section, false)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		entries, err := fs.ReadDir(dir.FS(), ".")
		if err != nil {
			dir.Close()
			return nil, err
		}
		for _, e := range entries {
			parts := entryName.FindStringSubmatch(e.Name())
			if parts == nil || e.Type()&os.ModeSymlink != 0 || (section != "" && workspaceSection(parts[2]) != section) {
				continue
			}
			id, _ := strconv.Atoi(parts[1])
			info, err := dir.Lstat(e.Name())
			if err != nil || !info.Mode().IsRegular() || info.Size() > maxFile || info.Size() == 0 {
				continue
			}
			files = append(files, savedFile{id, parts[3], filepath.Join(section, e.Name()), parts[2], info.ModTime(), info.Size()})
		}
		dir.Close()
	}
	slices.SortFunc(files, func(a, b savedFile) int { return b.id - a.id })
	return files, nil
}
func (d *desk) openFile(f savedFile) (attachment, error) {
	base := filepath.Base(f.disk)
	section := ""
	if base != f.disk {
		section = workspaceSection(f.origin)
	}
	if !entryName.MatchString(base) || filepath.Join(section, base) != f.disk {
		return attachment{}, errors.New("unknown file")
	}
	root, err := d.section(section, false)
	if err != nil {
		return attachment{}, err
	}
	defer root.Close()
	st, err := root.Lstat(base)
	if err != nil || !st.Mode().IsRegular() {
		return attachment{}, errors.New("not a workspace file")
	}
	src, err := root.Open(base)
	if err != nil {
		return attachment{}, err
	}
	defer src.Close()
	data, err := io.ReadAll(io.LimitReader(src, maxFile+1))
	if err != nil || len(data) == 0 || len(data) > maxFile {
		return attachment{}, errors.New("cannot read saved file")
	}
	return attachment{f.name, data}, nil
}
func (d *desk) storeFile(f attachment, origin string) (savedFile, error) {
	workspaceWrites.Lock()
	defer workspaceWrites.Unlock()
	if len(f.data) == 0 || len(f.data) > maxFile || (origin != "in" && origin != "out") {
		return savedFile{}, errors.New("invalid file")
	}
	files, err := d.catalog()
	if err != nil {
		return savedFile{}, err
	}
	name := safeFilename(f.name)
	id := 1
	if len(files) > 0 {
		id = files[0].id + 1
	}
	// Quoting an attachment or requesting a resend shouldn't create a new copy.
	for _, old := range files {
		if old.name == name && old.size == int64(len(f.data)) && old.origin == origin {
			if prev, err := d.openFile(old); err == nil && bytes.Equal(prev.data, f.data) {
				return old, nil
			}
			break
		}
	}
	section := workspaceSection(origin)
	dst := savedFile{id, name, filepath.Join(section, fmt.Sprintf("%09d-%s-%s", id, origin, name)), origin, time.Now(), int64(len(f.data))}
	dir, err := d.section(section, true)
	if err != nil {
		return savedFile{}, err
	}
	defer dir.Close()
	pending := ".pending-" + rand.Text()
	tmp, err := dir.OpenFile(pending, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return savedFile{}, err
	}
	defer dir.Remove(pending)
	_, err = tmp.Write(f.data)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return savedFile{}, err
	}
	// Publish atomically without overwriting any existing version.
	if err = dir.Link(pending, filepath.Base(dst.disk)); err != nil {
		return savedFile{}, err
	}
	return dst, nil
}
func (f savedFile) label() string {
	source := "uploaded"
	if f.origin == "out" {
		source = "created"
	}
	return fmt.Sprintf("#%d %s · %s %s", f.id, f.name, source, f.date.Format("2006-01-02"))
}
func fileList(all []savedFile, filter string) string {
	example := ""
	var lines []string
	for _, f := range all {
		if filter != "" && !strings.Contains(strings.ToLower(f.name), strings.ToLower(filter)) {
			continue
		}
		if len(lines) == 18 {
			lines = append(lines, "Ask for a particular filename or file type to narrow the list.")
			break
		}
		if example == "" {
			example = strconv.Itoa(f.id)
		}
		lines = append(lines, f.label())
	}
	if len(lines) == 0 {
		return "No matching files in this chat."
	}
	return "Files in this chat, newest first\n" + strings.Join(lines, "\n") + "\nSay “send me file #" + example + "” or ask a question about a file."
}
func photoKind(kind string) bool { return kind == "png" || kind == "jpeg" || kind == "jpg" }
func matchesType(f savedFile, kind string) bool {
	ext := fileKind(f.name)
	switch kind {
	case "file", "":
		return true
	case "photo", "image", "picture":
		return photoKind(ext)
	case "sheet", "spreadsheet", "excel":
		return ext == "xlsx" || ext == "csv" || ext == "tsv"
	case "document", "doc":
		return ext == "docx" || ext == "pdf" || ext == "txt" || ext == "md"
	case "generated":
		return f.origin == "out"
	case "uploaded":
		return f.origin == "in"
	}
	return ext == kind
}
func chooseFile(all []savedFile, ref string) (savedFile, string) {
	ref = strings.ToLower(strings.TrimSpace(ref))
	if id, err := strconv.Atoi(strings.TrimPrefix(ref, "#")); err == nil {
		for _, f := range all {
			if f.id == id {
				return f, ""
			}
		}
	} else if ref == "latest" || strings.HasPrefix(ref, "latest ") {
		kind := strings.TrimPrefix(strings.TrimPrefix(ref, "latest"), " ")
		for _, f := range all {
			if matchesType(f, kind) {
				return f, ""
			}
		}
	} else if ref != "" {
		var found []savedFile
		for _, f := range all {
			if strings.EqualFold(f.name, ref) {
				return f, ""
			}
			if strings.Contains(strings.ToLower(f.name), ref) {
				found = append(found, f)
			}
		}
		if len(found) == 1 {
			return found[0], ""
		}
		if len(found) > 1 {
			return savedFile{}, "Which file do you mean?\n" + fileList(found, "")
		}
	}
	return savedFile{}, "I couldn’t find that file.\n" + fileList(all, "")
}

func extractFile(ctx context.Context, f attachment) (string, string) {
	kind := fileKind(f.name)
	switch kind {
	case "docx", "xlsx", "pdf", "pptx", "csv", "tsv", "txt", "md", "json":
	case "js", "go", "py", "ts", "xml", "log", "yaml", "yml", "html", "sql", "css", "sh", "rs", "java", "c", "cpp", "toml", "jsonl":
		kind = "txt"
	default:
		return "", "I saved the file. You can download it or read its bytes with JavaScript."
	}
	data, err := fileOperation(ctx, "read", kind, f.data)
	if err != nil {
		if kind == "pdf" {
			return "", "I couldn’t read this PDF. Try an unlocked copy or send the page as a photo."
		}
		return "", "I saved the file but couldn’t extract text. For a scan, send the page as a photo."
	}
	return string(data), ""
}

// Resolve every reference against this chat before reading any content.
func (d *desk) resolve(cmd string, refs []string, attached *savedFile) ([]savedFile, string) {
	if attached != nil {
		return []savedFile{*attached}, ""
	}
	if len(refs) == 0 {
		switch cmd {
		case "/download":
			refs = []string{"latest"}
		case "/edit":
			refs = []string{"latest photo"}
		case "/read":
			if d.activeID != 0 {
				refs = []string{strconv.Itoa(d.activeID)}
			} else {
				refs = []string{"latest"}
			}
		}
	}
	if len(refs) == 0 {
		return nil, ""
	}
	all, err := d.catalog()
	if err != nil {
		return nil, "Couldn’t list this chat’s files."
	}
	var selected []savedFile
	for _, ref := range refs {
		if ref == "active" {
			if d.activeID == 0 {
				return nil, "There’s no file open. Which saved file should I use?"
			}
			ref = strconv.Itoa(d.activeID)
		}
		f, msg := chooseFile(all, ref)
		if msg != "" && cmd == "/edit" && ref == "latest photo" {
			return nil, "Send a photo with the changes you want, or name a saved photo."
		}
		if msg != "" {
			return nil, msg
		}
		selected = append(selected, f)
	}
	return selected, ""
}

// Files are data only. Never send an extracted document back to the action selector.
func (d *desk) activate(ctx context.Context, chosen []savedFile) ([]byte, string) {
	d.activeID = 0
	d.document = ""
	d.lastAnswer = ""
	var docs []string
	var photo []byte
	total := int64(0)
	for _, f := range chosen {
		total += f.size
		if total > maxFile {
			return nil, "Choose up to 16 MiB of files at once."
		}
		a, err := d.openFile(f)
		if err != nil {
			return nil, "Couldn’t open that file."
		}
		if photoKind(fileKind(a.name)) {
			if len(photo) > 0 {
				return nil, "Please choose one photo at a time."
			}
			if _, _, err = inspectPhoto(a.data); err != nil {
				return nil, "I can only view regular JPEG and PNG photos."
			}
			photo = a.data
		} else {
			text, msg := extractFile(ctx, a)
			if msg != "" {
				return nil, msg
			}
			docs = append(docs, fmt.Sprintf("File #%d (%s)\n%s", f.id, f.name, text))
		}
	}
	if len(chosen) == 1 {
		d.activeID = chosen[0].id
	}
	d.document = strings.Join(docs, "\n\n")
	if len([]rune(d.document)) > 81000 {
		d.document = ""
		d.activeID = 0
		return nil, "Too much text to read together. Select fewer files or use JavaScript."
	}
	return photo, ""
}
