// Sicherung auf eine USB-Platte: ein Abbild der Ordner, dazu alles Ersetzte und Gelöschte nach Datum.
// Geschrieben wird nur in den Ordner NAS-Sicherung. Gelöscht wird auf der Platte nie etwas.
package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"runtime"
	"slices"
	"strings"
	"time"
)

const (
	saveDir     = "NAS-Sicherung"
	saveNow     = saveDir + "/Aktuell"
	saveOld     = saveDir + "/Alte Stände"
	savePart    = saveDir + "/.teil"
	saveReserve = 100 << 20
	saveDue     = 35 * 24 * time.Hour // danach erinnert das NAS
)

const saveReadme = "Sicherung vom NAS\r\n\r\n" +
	"Aktuell: So sahen die Ordner bei der letzten Sicherung aus.\r\n" +
	"Alte Stände: Was seitdem geändert oder gelöscht wurde, nach Datum.\r\n\r\n" +
	"Alles sind normale Dateien. Du kannst sie an jedem PC öffnen und zurückkopieren.\r\n" +
	"Wird der Platz knapp, darfst du alte Ordner unter \"Alte Stände\" löschen.\r\n"

type backupDisk struct {
	UUID   string    `json:"uuid"`
	Name   string    `json:"name"`
	Since  time.Time `json:"seit"`
	Last   time.Time `json:"zuletzt"` // letzter ganzer Durchlauf
	Missed int       `json:"fehlen"`  // so viele Dateien gingen dabei nicht
}

func (s settings) backup(uuid string) (backupDisk, bool) {
	i := slices.IndexFunc(s.Backups, func(b backupDisk) bool { return uuid != "" && b.UUID == uuid })
	if i < 0 {
		return backupDisk{}, false
	}
	return s.Backups[i], true
}

// saving: Dieser Auftrag sichert. Mit einer Auswahl holt er Dateien von der Sicherungsplatte zurück.
func (j *usbJob) saving() bool { return j.save && len(j.picks) == 0 }

func usbOpenRW(d usbDev) (bigRoot, func() error, error) {
	if err := os.MkdirAll(usbMount, 0o700); err != nil {
		return bigRoot{}, nil, err
	}
	cmd := func(name string, args ...string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute) // Aushängen schreibt den letzten Rest
		defer cancel()
		return run(ctx, "", name, args...)
	}
	if err := cmd("mount", "-t", d.FS, "-o", rwOpts(d.FS, 0, 0), "--", d.Dev, usbMount); err != nil {
		return bigRoot{}, nil, err
	}
	leave := func() error {
		err := cmd("umount", usbMount)
		if err != nil {
			cmd("umount", "-l", usbMount)
		}
		return err
	}
	root, err := openRoot(usbMount)
	if err != nil {
		return bigRoot{}, nil, errors.Join(err, leave())
	}
	return root, func() error { root.Close(); return leave() }, nil
}

type saveItem struct {
	path string // so, wie es auf seiner Platte heißt
	size int64
	at   time.Time
}

func sameTime(a, b time.Time) bool { return a.Sub(b).Abs() <= 2*time.Second } // FAT kennt nur gerade Sekunden

// saveTake lässt weg, was Systeme selbst anlegen, den Papierkorb und halbe Dateien. Andere versteckte Dateien kommen mit.
func saveTake(e fs.DirEntry) bool {
	name := strings.ToLower(e.Name())
	if slices.Contains(usbJunk, name) || slices.Contains([]string{trashDir, extTrash, uploadDir, path.Base(usbPart0)}, name) {
		return false
	}
	return e.IsDir() || e.Type().IsRegular()
}

// internal geht alles durch, was auf den internen Platten liegt. bad sind Dateien und Ordner, die sich nicht lesen lassen.
func (a *app) internal(ctx context.Context, skip []string, file func(saveItem), dir func(string)) (bad []string, blind bool, err error) {
	err = fs.WalkDir(a.data.FS(), ".", func(p string, e fs.DirEntry, err error) error {
		switch {
		case ctx.Err() != nil:
			return errStopped
		case errors.Is(err, fs.ErrNotExist) && p != ".":
			return nil // inzwischen gelöscht oder verschoben
		case err != nil && p == ".":
			return errors.New("die Ordner auf dem NAS lassen sich nicht lesen")
		case err != nil:
			log.Printf("%s: %v", p, err)
			bad, blind = append(bad, p), true
			return nil
		case p == ".":
			return nil
		}
		if _, ext := a.stores.find(p); !saveTake(e) || (e.IsDir() && (ext || slices.Contains(skip, p))) {
			if e.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if e.IsDir() {
			dir(p)
			return nil
		}
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			bad = append(bad, p)
			return nil
		}
		file(saveItem{p, info.Size(), info.ModTime()})
		return nil
	})
	return bad, blind, err
}

func (u *usbCopier) saveAll(ctx context.Context, j *usbJob, dst bigRoot) error {
	a, set := u.a, u.a.dev.get()
	key := func(p string) string { return p }
	if !strings.HasPrefix(j.FS, "ext") {
		key = strings.ToLower // exFAT, NTFS und FAT unterscheiden Groß- und Kleinschreibung nicht
	}
	var m misses
	have, dirs := map[string]saveItem{}, map[string]string{}
	bad, blind, err := a.internal(ctx, set.BackupSkip, func(f saveItem) {
		if _, twice := have[key(f.path)]; twice {
			m.add(f.path, errors.New("heißt wie eine andere Datei, nur groß oder klein geschrieben"))
			return
		}
		have[key(f.path)] = f
	}, func(p string) { dirs[key(p)] = p })
	if err != nil {
		return err
	}
	for _, p := range bad {
		m.add(p, errors.New("lässt sich auf dem NAS nicht lesen"))
	}
	if len(have) == 0 {
		return errors.New("auf dem NAS ist nichts zu sichern")
	}

	// Was liegt schon auf der Platte?
	if err := dst.MkdirAll(saveNow, 0o755); err != nil {
		return err
	}
	saved, savedDirs := map[string]saveItem{}, []string{}
	err = fs.WalkDir(dst.FS(), saveNow, func(p string, e fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return errStopped
		}
		if err != nil {
			return errors.New("die Sicherungsplatte lässt sich nicht ganz lesen, prüfe sie am PC auf Fehler")
		}
		if p == saveNow {
			return nil
		}
		rel := strings.TrimPrefix(p, saveNow+"/")
		if e.IsDir() {
			savedDirs = append(savedDirs, rel)
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		saved[key(rel)] = saveItem{rel, info.Size(), info.ModTime()}
		return nil
	})
	if err != nil {
		return err
	}

	// Ohne Sicherung gelassene und externe Ordner bleiben auf der Platte, wie sie sind.
	left := func(rel string) bool {
		top, _, _ := strings.Cut(rel, "/")
		return a.stores.has(top) || slices.ContainsFunc(set.BackupSkip, func(s string) bool { return strings.EqualFold(s, top) })
	}
	type mark struct {
		name string
		size int64
	}
	gone := map[string]saveItem{}
	byName := map[mark][]string{}
	if !blind { // war ein Ordner nicht lesbar, gilt nichts als gelöscht
		for k, f := range saved {
			if _, ok := have[k]; !ok && !left(f.path) {
				gone[k] = f
				n := mark{path.Base(k), f.size}
				byName[n] = append(byName[n], k)
			}
		}
	}
	var todo []saveItem
	var moved [][2]string
	var total int64
	same := 0
	for _, k := range sortedKeys(have) {
		f := have[k]
		old, there := saved[k]
		if there && old.size == f.size && sameTime(old.at, f.at) {
			same++
			continue
		}
		if !there {
			// Umbenannte und verschobene Ordner werden auch auf der Platte nur verschoben.
			n := mark{path.Base(k), f.size}
			if i := slices.IndexFunc(byName[n], func(o string) bool { return sameTime(gone[o].at, f.at) }); i >= 0 {
				from := byName[n][i]
				moved = append(moved, [2]string{gone[from].path, f.path})
				byName[n] = slices.Delete(byName[n], i, i+1)
				delete(gone, from)
				continue
			}
		}
		todo, total = append(todo, f), total+f.size
	}
	u.mu.Lock()
	j.files, j.total, j.skipped, j.began = len(todo), total, same, time.Now()
	u.mu.Unlock()
	if free := u.room(); uint64(total)+saveReserve > free {
		return fmt.Errorf("zu wenig Platz auf der Platte: Nötig sind %s, frei sind %s. Es wurde nichts gesichert. Unter „System“, „Sicherung“ kannst du Ordner weglassen", humanSize(total), humanSize(free))
	}

	bin := path.Join(saveOld, u.now().Format("2006-01-02 1504"))
	aside := func(rel string) error { // legt einen alten Stand beiseite
		to := path.Join(bin, rel)
		for n := 2; present(dst, to); n++ {
			to = path.Join(bin, fmt.Sprintf("%s (%d)", rel, n))
		}
		if err := dst.MkdirAll(path.Dir(to), 0o755); err != nil {
			return err
		}
		return dst.Rename(path.Join(saveNow, rel), to)
	}
	row := 0 // Fehler hintereinander
	for _, k := range sortedKeys(gone) {
		if row >= usbMaxBad {
			return fmt.Errorf("auf der Platte lässt sich nichts ändern, zuletzt „%s“: %w", path.Base(gone[k].path), plain(m.why))
		}
		if err := aside(gone[k].path); err != nil {
			m.add(gone[k].path, err)
			row++
		} else {
			row = 0
		}
	}
	empty := func() {
		for _, d := range slices.Backward(savedDirs) {
			if dirs[key(d)] == "" && !left(d) {
				dst.Remove(path.Join(saveNow, d)) // klappt nur, wenn er leer ist
			}
		}
	}
	empty()
	for _, k := range sortedKeys(dirs) {
		if err := dst.MkdirAll(path.Join(saveNow, dirs[k]), 0o755); err != nil {
			m.add(dirs[k], err)
		}
	}
	for _, pair := range moved {
		if ctx.Err() != nil {
			return errStopped
		}
		if err := dst.Rename(path.Join(saveNow, pair[0]), path.Join(saveNow, pair[1])); err != nil {
			m.add(pair[1], err)
			continue
		}
		u.mu.Lock()
		j.moved++
		u.mu.Unlock()
	}
	empty()

	row = 0
	for i, f := range todo {
		if ctx.Err() != nil {
			return errStopped
		}
		u.mu.Lock()
		j.current, j.index = f.path, i+1
		start, pulled := j.done, j.gone
		u.mu.Unlock()
		if pulled || row >= usbMaxBad {
			return errors.New("die Platte wurde abgezogen oder ist defekt. Steck sie wieder ein, dann geht es weiter")
		}
		old, replace := saved[key(f.path)]
		err := u.saveFile(ctx, j, dst, f, func() error {
			if replace {
				return aside(old.path)
			}
			return nil
		})
		u.mu.Lock()
		j.done = start + f.size
		if err == nil {
			j.count++
		}
		u.mu.Unlock()
		switch {
		case err == nil:
			row = 0
		case ctx.Err() != nil:
			return errStopped
		case errors.Is(err, errVanished):
		case strings.Contains(plain(err).Error(), "voll"):
			return errors.New("die Platte ist voll. Lösche am PC alte Ordner unter „" + saveOld + "“ oder nimm eine größere")
		default:
			m.add(f.path, err)
			row++
		}
	}
	dst.WriteFile(path.Join(saveDir, "Lies mich.txt"), []byte("\ufeff"+saveReadme), 0o644)
	u.mu.Lock()
	for _, n := range m.names {
		j.bad = append(j.bad, n)
	}
	j.why = m.why
	u.mu.Unlock()
	return a.dev.change(func(s *settings) {
		s.Backups = slices.Clone(s.Backups)
		for i := range s.Backups {
			if s.Backups[i].UUID == j.UUID {
				s.Backups[i].Last, s.Backups[i].Missed = u.now(), len(m.names)
			}
		}
	})
}

func sortedKeys[V any](m map[string]V) []string {
	list := make([]string, 0, len(m))
	for k := range m {
		list = append(list, k)
	}
	slices.Sort(list)
	return list
}

var errVanished = errors.New("inzwischen gelöscht")

// saveFile kopiert, liest die Kopie von der Platte zurück und vergleicht. Erst dann ersetzt sie den alten Stand.
func (u *usbCopier) saveFile(ctx context.Context, j *usbJob, dst bigRoot, f saveItem, aside func() error) error {
	in, err := u.a.data.Open(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		return errVanished
	}
	if err != nil {
		return err
	}
	defer in.Close()
	dst.Remove(savePart)
	out, err := dst.OpenFile(savePart, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	defer dst.Remove(savePart)
	defer out.Close()
	buf, sum := make([]byte, 256<<10), md5.New()
	n, err := io.CopyBuffer(struct{ io.Writer }{io.MultiWriter(out, sum)}, meter{in, ctx, u.slow, func(n int64) {
		u.mu.Lock()
		j.done += n
		u.mu.Unlock()
	}}, buf)
	if err != nil {
		return err
	}
	if n != f.size {
		return errors.New("wurde während der Sicherung geändert")
	}
	if err := out.Sync(); err != nil {
		return err
	}
	dropCache(out) // sonst käme die Prüfung aus dem Arbeitsspeicher
	if _, err := out.Seek(0, io.SeekStart); err != nil {
		return err
	}
	back := md5.New()
	if _, err := io.CopyBuffer(back, struct{ io.Reader }{out}, buf); err != nil {
		return err
	}
	if !bytes.Equal(back.Sum(nil), sum.Sum(nil)) {
		return errors.New("kam auf der Platte anders an")
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := dst.Chtimes(savePart, f.at, f.at); err != nil {
		return err
	}
	if err := aside(); err != nil {
		return err
	}
	return dst.Rename(savePart, path.Join(saveNow, f.path))
}

// dropCache wirft eine geschriebene Datei aus dem Arbeitsspeicher. Gelesen wird sie danach wirklich von der Platte.
func dropCache(f *os.File) { fadviseDrop(f, runtime.GOARCH) }

func ago(t, now time.Time) string {
	day := func(t time.Time) time.Time {
		y, m, d := t.Date()
		return time.Date(y, m, d, 12, 0, 0, 0, time.UTC)
	}
	switch n := int(day(now).Sub(day(t.In(now.Location()))).Hours() / 24); n {
	case 0:
		return "heute um " + t.In(now.Location()).Format("15:04")
	case 1:
		return "gestern"
	default:
		return fmt.Sprintf("vor %d Tagen", n)
	}
}

// last ist die jüngste ganze Sicherung über alle Platten.
func (s settings) lastBackup() (last time.Time) {
	for _, b := range s.Backups {
		if b.Last.After(last) {
			last = b.Last
		}
	}
	return last
}

func backupProblems(s settings, now time.Time) []string {
	last := s.lastBackup()
	for _, b := range s.Backups {
		if b.Since.After(last) {
			last = b.Since // frisch eingerichtet
		}
	}
	if len(s.Backups) == 0 || now.Sub(last) < saveDue {
		return nil
	}
	return []string{fmt.Sprintf("Die letzte Sicherung ist %d Tage her. Steck die Sicherungsplatte an.", int(now.Sub(last).Hours()/24))}
}

type backupView struct {
	Now   string // kurz für die Zeile
	Late  bool
	Disks []struct{ UUID, Name, Text string }
	Dirs  []struct {
		Name string
		On   bool
	}
}

func (a *app) backupView(now time.Time) backupView {
	s := a.dev.get()
	v := backupView{Now: "Nicht eingerichtet", Late: len(backupProblems(s, now)) > 0}
	if len(s.Backups) > 0 {
		v.Now = "Noch keine"
		if last := s.lastBackup(); !last.IsZero() {
			v.Now = "Zuletzt " + ago(last, now)
		}
	}
	for _, b := range s.Backups {
		text := "Noch keine ganze Sicherung"
		if !b.Last.IsZero() {
			text = "Zuletzt " + ago(b.Last, now)
			if b.Missed > 0 {
				text += ", " + plural(b.Missed, "Datei fehlt", "Dateien fehlen") + " darin"
			}
		}
		v.Disks = append(v.Disks, struct{ UUID, Name, Text string }{b.UUID, b.Name, text})
	}
	for _, name := range a.places() {
		if _, ext := a.stores.find(name); !ext {
			v.Dirs = append(v.Dirs, struct {
				Name string
				On   bool
			}{name, !slices.Contains(s.BackupSkip, name)})
		}
	}
	return v
}

func (a *app) backupSettings(w http.ResponseWriter, r *http.Request) {
	to := url.URL{Path: "/system"}
	if id := r.PostFormValue("vergessen"); id != "" {
		err := a.dev.change(func(s *settings) {
			s.Backups = slices.DeleteFunc(slices.Clone(s.Backups), func(b backupDisk) bool { return b.UUID == id })
		})
		a.usb.unsave(id)
		back(w, r, to, "Diese Platte wird nicht mehr für die Sicherung verwendet. Was darauf ist, bleibt.", err)
		return
	}
	r.ParseForm()
	var skip []string
	for _, d := range a.backupView(time.Now()).Dirs {
		if !slices.Contains(r.PostForm["ordner"], d.Name) {
			skip = append(skip, d.Name)
		}
	}
	back(w, r, to, "Gespeichert. Das gilt ab der nächsten Sicherung.", a.dev.change(func(s *settings) { s.BackupSkip = skip }))
}

// unsave erwartet die Sperre mu nicht.
func (u *usbCopier) unsave(uuid string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, j := range u.jobs {
		if j.UUID == uuid && !j.busy() {
			j.save, j.phase, j.picks = false, "bereit", nil
		}
	}
}

func (j *usbJob) saveView(v usbView, now time.Time) usbView {
	v.Saving = true
	pull := ""
	if !j.gone {
		pull = " Du kannst die Platte jetzt abziehen."
	}
	did := plural(j.count, "Datei", "Dateien") + " gesichert"
	if j.moved > 0 {
		did += fmt.Sprintf(", %d verschoben", j.moved)
	}
	if j.skipped > 0 {
		did += fmt.Sprintf(", %d schon da", j.skipped)
	}
	switch j.phase {
	case "bereit":
		v.Title, v.Text = "Sicherungsplatte „"+j.Name+"“ steckt", "Noch keine ganze Sicherung darauf."
		if !j.last.IsZero() {
			v.Text = "Letzte Sicherung " + ago(j.last, now) + "."
		}
	case "wartet":
		v.Title, v.Text = "Sicherung auf „"+j.Name+"“ wartet", "Ist dran, sobald der andere Stick fertig ist."
	case "laeuft":
		v.Title, v.Text = "Sichere auf „"+j.Name+"“", "NAS und Platte werden verglichen …"
		if j.index > 0 {
			v.Percent, v.Text = progress(now, j.began, j.index, j.files, j.done, j.total)
			v.Detail = path.Base(j.current)
		}
	case "fertig":
		v.Title, v.Text = "Sicherung fertig", did+"."+pull
		if j.count+j.moved == 0 {
			v.Text = "Alles war schon gesichert." + pull
		}
	case "gestoppt":
		v.Title, v.Text = "Sicherung angehalten", did+". Beim nächsten Mal geht es hier weiter."+pull
	case "fehler":
		v.Title, v.Text = "Sicherung nicht vollständig", did+". Problem: "+j.text+"."
	}
	return v
}
