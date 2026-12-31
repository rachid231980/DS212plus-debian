package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"os"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"
)

// cleanPath macht aus einer Eingabe einen Pfad relativ zum Datenordner.
// Den eigentlichen Schutz vor Ausbrüchen (auch über Links) übernimmt os.Root.
func cleanPath(p string) string {
	p = strings.TrimPrefix(path.Clean("/"+p), "/")
	if p == "" {
		return "."
	}
	return p
}

// unseen: Versteckte Einträge und Systemordner von Linux, Windows und DSM erscheinen nirgends.
func unseen(name string) bool {
	return strings.HasPrefix(name, ".") || slices.Contains(systemDirs, strings.ToLower(name))
}

var systemDirs = []string{"lost+found", "@eadir", "#recycle", "$recycle.bin", "system volume information"}

// hidden: Was darin liegt, ist über die Dateiseite auch nicht erreichbar, zum Beispiel der Papierkorb.
func hidden(p string) bool { return p != "." && slices.ContainsFunc(strings.Split(p, "/"), unseen) }

var errName = errors.New("dieser Name geht nicht: kein Punkt am Anfang oder Ende und keines der Zeichen \\ / : * ? \" < > |")

func validName(name string) error {
	if name == "" || unseen(name) || strings.HasSuffix(name, ".") || strings.TrimSpace(name) != name ||
		len(name) > 255 || strings.ContainsAny(name, "\\/:*?\"<>|") || strings.ContainsFunc(name, unicode.IsControl) {
		return errName
	}
	return nil
}

var imageTypes = map[string]string{".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png", ".gif": "image/gif", ".webp": "image/webp"}

func imageType(name string) string { return imageTypes[strings.ToLower(path.Ext(name))] }

func humanSize(v any) string {
	var n float64
	switch x := v.(type) {
	case int64:
		n = float64(x)
	case uint64:
		n = float64(x)
	}
	units := []string{"B", "KB", "MB", "GB", "TB"}
	i := 0
	for n >= 1024 && i < len(units)-1 {
		n /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%.0f B", n)
	}
	s := strings.TrimSuffix(fmt.Sprintf("%.1f", n), ".0")
	return strings.Replace(s, ".", ",", 1) + " " + units[i]
}

func (a *app) download(w http.ResponseWriter, r *http.Request) {
	name := cleanPath(r.URL.Query().Get("pfad"))
	// Erst Stat: das Öffnen einer FIFO würde sonst hängen bleiben.
	info, err := a.data.Stat(name)
	if err != nil || hidden(name) || !info.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	f, err := a.data.Open(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	// Nur Bilder werden im Browser gezeigt. Alles andere kommt als Download,
	// damit hochgeladenes HTML nie ausgeführt wird.
	show, ctype := "attachment", "application/octet-stream"
	if t := imageType(info.Name()); t != "" && r.URL.Query().Has("ansehen") {
		show, ctype = "inline", t
	}
	w.Header().Set("Content-Disposition", mime.FormatMediaType(show, map[string]string{"filename": info.Name()}))
	w.Header().Set("Content-Type", ctype)
	http.ServeContent(w, r, "", info.ModTime(), f)
}

// upload schreibt direkt auf die Platte, ohne die Datei im RAM zu halten.
func (a *app) upload(w http.ResponseWriter, r *http.Request) {
	dir := cleanPath(r.URL.Query().Get("pfad"))
	to := folderURL(dir)
	mr, err := r.MultipartReader()
	if hidden(dir) {
		err = errors.New("Ordner nicht gefunden")
	}
	if err != nil {
		back(w, r, to, "", err)
		return
	}
	n := 0
	var have, bad []string // schon da, Name nicht möglich
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			back(w, r, to, "", fmt.Errorf("Übertragung abgebrochen, %s gespeichert", plural(n, "Datei", "Dateien")))
			return
		}
		name := part.FileName() // liefert nur den Dateinamen ohne Ordner
		if name == "" {
			continue
		}
		// Eine doppelte Datei hält die anderen nicht auf.
		switch err := a.saveFile(path.Join(dir, name), name, part); {
		case err == nil:
			n++
		case errors.Is(err, fs.ErrExist):
			have = append(have, name)
		case errors.Is(err, errName):
			bad = append(bad, name)
		default:
			back(w, r, to, "", fmt.Errorf("%w. Vorher gespeichert: %s", err, plural(n, "Datei", "Dateien")))
			return
		}
	}
	msg := plural(n, "Datei", "Dateien") + " hochgeladen."
	if n > 0 {
		a.mon.note(plural(n, "Datei", "Dateien") + " hochgeladen")
	}
	if len(have) > 0 {
		msg += " Schon vorhanden und nicht überschrieben: " + few(have) + "."
	}
	switch {
	case len(bad) > 0:
		err = fmt.Errorf("%s Wegen des Namens nicht möglich: %s", msg, few(bad))
	case n == 0 && len(have) > 0:
		err = errors.New("Nichts Neues hochgeladen. Schon vorhanden und nicht überschrieben: " + few(have))
	case n+len(have) == 0:
		err = errors.New("keine Datei ausgewählt")
	}
	back(w, r, to, msg, err)
}

// few nennt höchstens drei Namen.
func few(names []string) string {
	s := strings.Join(names[:min(3, len(names))], ", ")
	if more := len(names) - 3; more > 0 {
		s += fmt.Sprintf(" und %d weitere", more)
	}
	return s
}

// Halbe Dateien liegen hier und werden beim Start des Programms weggeräumt.
const uploadDir = ".hochladen"

// part ist ein freier Name für eine halbe Datei, auf derselben Platte wie das Ziel.
func (a *app) part(vol string) (string, error) {
	dir := path.Join(vol, uploadDir)
	if err := a.data.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	return path.Join(dir, rand.Text()), nil
}

// place schreibt src ganz auf die Platte. Erst dann bekommt die Datei ihren Namen, überschrieben wird nie.
func (a *app) place(tmp, to string, src io.Reader, size int64, at time.Time) error {
	out, err := a.data.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o664)
	if err != nil {
		return err
	}
	defer a.data.Remove(tmp)
	n, err := io.CopyBuffer(struct{ io.Writer }{out}, src, make([]byte, 256<<10))
	if err == nil && n != size {
		err = readErr{errors.New("Datei ist kürzer oder länger als angegeben")}
	}
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = a.data.Chtimes(tmp, at, at)
	}
	if err != nil {
		return err
	}
	a.samba.own(a.data, tmp)
	a.moveMu.Lock()
	defer a.moveMu.Unlock()
	if present(a.data, to) {
		return fs.ErrExist
	}
	if err := a.data.Rename(tmp, to); err != nil {
		return err
	}
	return a.settle(to)
}

// meter meldet Lesefehler getrennt von Schreibfehlern, zählt mit und lässt sich anhalten.
type meter struct {
	r    io.Reader
	ctx  context.Context
	slow time.Duration
	add  func(n int64)
}

func (m meter) Read(b []byte) (int, error) {
	if m.ctx.Err() != nil {
		return 0, errStopped
	}
	time.Sleep(m.slow)
	n, err := m.r.Read(b)
	m.add(int64(n))
	if err != nil && err != io.EOF {
		err = readErr{err}
	}
	return n, err
}

// saveFile überschreibt nie. Unter dem richtigen Namen erscheint die Datei erst, wenn sie ganz auf der Platte ist.
func (a *app) saveFile(full, name string, src io.Reader) error {
	if err := validName(name); err != nil {
		return err
	}
	if _, err := a.data.Lstat(full); err == nil {
		return fs.ErrExist
	}
	failed := func(err error) error {
		log.Printf("Hochladen %s: %v", full, err)
		return fmt.Errorf("%s nicht gespeichert (Abbruch oder Platte voll)", name)
	}
	vol, err := a.volume(full)
	if err != nil {
		return err
	}
	tmp, err := a.part(vol)
	if err != nil {
		return failed(err)
	}
	f, err := a.data.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o664)
	if err != nil {
		return failed(err)
	}
	defer a.data.Remove(tmp)
	_, err = io.Copy(f, src)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return failed(err)
	}
	a.samba.own(a.data, tmp)
	// Link statt Rename: schlägt fehl, wenn der Name inzwischen vergeben ist.
	err = a.data.Link(tmp, full)
	if err != nil && vol != "" && !errors.Is(err, fs.ErrExist) {
		// exFAT und FAT kennen keine Links.
		a.moveMu.Lock()
		defer a.moveMu.Unlock()
		if _, err := a.data.Lstat(full); err == nil {
			return fs.ErrExist
		}
		err = a.data.Rename(tmp, full)
	}
	if err == nil {
		err = a.settle(full) // Nach „hochgeladen“ wird das Foto vielleicht am Handy gelöscht.
	}
	if errors.Is(err, fs.ErrExist) {
		return fs.ErrExist
	}
	if err != nil {
		return failed(err)
	}
	return nil
}
