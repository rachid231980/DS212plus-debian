// Verschieben, einzeln oder als Auswahl. Auf derselben Platte ist das nur ein neuer Name.
// Auf eine andere Platte wird im Hintergrund kopiert, das Original verschwindet erst danach.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"path"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

const moveKey = "verschieben-"

type picked struct {
	path string
	dir  bool
}

// misses sammelt, was bei einer Auswahl nicht ging, mit dem ersten Grund.
type misses struct {
	names []string
	why   error
}

func (m *misses) add(p string, err error) {
	log.Printf("%s: %v", p, err)
	m.names = append(m.names, path.Base(p))
	if m.why == nil {
		m.why = plain(err)
	}
}

// plain sagt die häufigsten Fehler des Systems verständlich.
func plain(err error) error {
	for _, x := range []struct {
		is   error
		text string
	}{
		{syscall.ENOSPC, "die Platte ist voll"},
		{syscall.EINVAL, "mit diesem Namen geht es auf dieser Platte nicht"},
		{syscall.EFBIG, "zu groß für das Format dieser Platte, FAT32 kann höchstens 4 GB"},
		{syscall.EROFS, "die Platte lässt sich gerade nur lesen"},
		{syscall.EIO, "Lesefehler oder Schreibfehler, prüfe die Platte"},
		{fs.ErrNotExist, "nicht gefunden"},
		{fs.ErrExist, "gibt es dort schon"},
	} {
		if errors.Is(err, x.is) {
			return errors.New(x.text)
		}
	}
	return err
}

// text ist leer, wenn alles ging.
func (m misses) text(what string) string {
	if m.why == nil {
		return ""
	}
	return " " + what + ": " + few(m.names) + " (" + m.why.Error() + ")."
}

// err ist der Fehler, wenn gar nichts ging.
func (m misses) err(what string) error {
	if len(m.names) == 1 {
		return m.why
	}
	return errors.New(strings.TrimSpace(m.text(what)))
}

// chosen prüft die Einträge eines Formulars. Was in einem ebenfalls gewählten Ordner liegt, geht mit ihm mit.
func (a *app) chosen(r *http.Request) (list []picked, m misses) {
	r.ParseForm()
	set := map[string]bool{}
	for _, p := range r.PostForm["pfad"] {
		set[cleanPath(p)] = true
	}
	if len(set) == 0 {
		m.add("Auswahl", errors.New("es ist nichts ausgewählt"))
	}
next:
	for p := range set {
		for dir := path.Dir(p); dir != "."; dir = path.Dir(dir) {
			if set[dir] {
				continue next
			}
		}
		if it, err := a.item(p); err != nil {
			m.add(p, err)
		} else {
			list = append(list, it)
		}
	}
	slices.SortFunc(list, func(x, y picked) int { return natural(fold(x.path), fold(y.path)) })
	return list, m
}

// describe nennt einen Eintrag beim Namen und zählt mehrere.
func describe(list []picked) string {
	if len(list) == 1 {
		return "„" + path.Base(list[0].path) + "“"
	}
	dirs := 0
	for _, it := range list {
		if it.dir {
			dirs++
		}
	}
	return amount(dirs, len(list)-dirs, " und ")
}

func lie(n int) string {
	if n == 1 {
		return " liegt "
	}
	return " liegen "
}

// listURL führt zurück zu der Ansicht, in der gewählt wurde, auch zu einer Suche.
func listURL(r *http.Request, dir string) url.URL {
	if v := r.PostFormValue("von"); v != "" {
		dir = cleanPath(v)
	}
	return findURL(dir, r.PostFormValue("suche"))
}

func findURL(dir, term string) url.URL {
	to := folderURL(dir)
	if term != "" {
		q := to.Query()
		q.Set("suche", term)
		to.RawQuery = q.Encode()
	}
	return to
}

// shift gibt auf derselben Platte einen neuen Ort oder Namen. Erwartet die Sperre moveMu.
func (a *app) shift(from, to string) error {
	if err := a.free(to); err != nil {
		return err
	}
	err := a.data.Rename(from, to)
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("nicht gefunden")
	}
	return err
}

// follow zieht Aussehen und Fernseher nach, wenn ein Ordner umgezogen ist.
func (a *app) follow(from, to string) error {
	return errors.Join(a.looks.move(from, to), a.tvMove(from, to))
}

// moveTarget prüft das Ziel und legt darin den gewünschten neuen Ordner an.
func (a *app) moveTarget(dir, fresh string) (string, error) {
	info, err := a.data.Lstat(dir)
	if err != nil || hidden(dir) || !info.IsDir() {
		return "", errors.New("den Zielordner gibt es nicht mehr")
	}
	if _, err := a.volume(dir); err != nil || fresh == "" {
		return dir, err
	}
	if err := validName(fresh); err != nil {
		return "", err
	}
	full := path.Join(dir, fresh)
	if err := a.free(full); err != nil {
		return "", err
	}
	if err := a.data.Mkdir(full, 0o775); err != nil {
		return "", err
	}
	a.samba.own(a.data, full)
	return full, nil
}

func (a *app) move(w http.ResponseWriter, r *http.Request) {
	items, bad := a.chosen(r)
	to, fresh := listURL(r, "."), strings.TrimSpace(r.PostFormValue("neu"))
	if len(items) == 0 {
		back(w, r, to, "", bad.err("Nicht verschoben"))
		return
	}
	target, err := a.moveTarget(cleanPath(r.PostFormValue("ziel")), fresh)
	if err != nil {
		back(w, r, to, "", err)
		return
	}
	// Was im Netzlaufwerk gelöscht wurde, liegt noch in der Freigabe und ginge sonst unbemerkt mit.
	if slices.ContainsFunc(items, func(it picked) bool { return it.dir && !strings.Contains(it.path, "/") }) {
		a.collect()
	}
	var done, far []picked
	var pairs [][2]string
	var late error
	vol, _ := a.volume(target)
	a.moveMu.Lock()
	for _, it := range items {
		dest := path.Join(target, path.Base(it.path))
		from, err := a.volume(it.path)
		switch {
		case err != nil:
		case it.dir && under(target, it.path):
			err = errors.New("ein Ordner kann nicht in sich selbst liegen")
		case from != vol && a.stores.has(dest):
			err = errors.New(path.Base(dest) + " gibt es hier schon, als externe Platte")
		case from != vol:
			far = append(far, it)
			continue
		default:
			err = a.shift(it.path, dest)
		}
		if err != nil {
			bad.add(it.path, err)
			continue
		}
		done, pairs = append(done, it), append(pairs, [2]string{it.path, dest})
		if it.dir {
			late = errors.Join(late, a.follow(it.path, dest))
		}
	}
	a.moveMu.Unlock()
	if len(far) > 0 {
		a.mover.start(far, target)
	}
	name := "„" + path.Base(target) + "“"
	if target == "." {
		name = "„Alle Dateien“"
	}
	msg := ""
	if len(done) > 0 {
		msg = describe(done) + lie(len(done)) + "jetzt in " + name + "."
		a.mon.note(describe(done) + " nach " + name + " verschoben")
		q := to.Query()
		q.Set("zurueck", a.mover.remember(pairs))
		to.RawQuery = q.Encode()
	}
	if len(far) > 0 {
		msg += " Auf die andere Platte wird jetzt kopiert, das läuft auch ohne diese Seite weiter."
	}
	switch {
	case len(done)+len(far) == 0:
		if fresh != "" {
			a.data.Remove(target) // nur, wenn er leer ist
		}
		err = bad.err("Nicht verschoben")
	case late != nil:
		err = fmt.Errorf("Verschoben, aber: %w", late)
	default:
		err = nil
	}
	back(w, r, to, strings.TrimSpace(msg+bad.text("Nicht verschoben")), err)
}

func (a *app) moveBack(w http.ResponseWriter, r *http.Request) {
	pairs := a.mover.recall(r.PostFormValue("id"))
	var bad misses
	var late error
	if pairs == nil {
		bad.add("Verschieben", errors.New("das lässt sich nicht mehr rückgängig machen"))
	}
	a.moveMu.Lock()
	for _, p := range pairs {
		info, err := a.data.Lstat(p[1])
		if err == nil {
			err = a.shift(p[1], p[0])
		} else {
			err = errors.New("nicht gefunden")
		}
		if err != nil {
			bad.add(p[1], err)
		} else if info.IsDir() {
			late = errors.Join(late, a.follow(p[1], p[0]))
		}
	}
	a.moveMu.Unlock()
	if n := len(pairs) - len(bad.names); pairs == nil || n == 0 {
		late = bad.err("Nicht zurückgelegt")
	} else {
		a.mon.note("Verschieben rückgängig gemacht")
	}
	back(w, r, here(r), "Wieder am alten Ort."+bad.text("Nicht zurückgelegt"), late)
}

// picker ist die Ordnerwahl im Dialog „Verschieben“.
type picker struct {
	Path, Name string
	Crumbs     []crumb
	Dirs       []entry
	Free       string // nur auf externen Platten
}

func (a *app) folders(w http.ResponseWriter, r *http.Request) {
	dir := cleanPath(r.URL.Query().Get("pfad"))
	all, err := fs.ReadDir(a.data.FS(), dir)
	vol, verr := a.volume(dir)
	if err != nil || verr != nil || hidden(dir) {
		dir, vol = ".", ""
		all, _ = fs.ReadDir(a.data.FS(), dir)
	}
	p := picker{Path: dir}
	p.Name, p.Crumbs = crumbs(dir)
	if vol != "" {
		disk := a.stores.usage(vol)
		p.Free = humanSize(disk.Free())
	}
	var list []found
	for _, e := range all {
		if e.IsDir() && shown(e) && !(dir == "." && a.stores.away(e.Name())) {
			list = append(list, found{DirEntry: e, path: path.Join(dir, e.Name())})
		}
	}
	users := a.samba.snapshot().Users
	for _, f := range sortFound(list, "name") {
		_, usb := a.stores.find(f.path)
		p.Dirs = append(p.Dirs, entry{Name: f.Name(), Path: f.path, USB: usb, Look: a.look(f.path, users)})
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := a.pages["files"].ExecuteTemplate(w, "pick", p); err != nil {
		log.Printf("Ordnerwahl: %v", err)
	}
}

type moveJob struct {
	key, target   string
	items         []picked // noch nicht ganz verschoben
	phase         string   // wartet, laeuft, fertig, gestoppt, fehler
	text, current string
	cancel        context.CancelFunc
	began         time.Time
	total, done   int64
	files, index  int
	count         int // verschoben
}

func (j *moveJob) busy() bool { return j.phase == "laeuft" || j.phase == "wartet" }

type mover struct {
	a    *app
	work sync.Mutex // immer nur ein Auftrag gleichzeitig

	mu     sync.Mutex // schützt alles darunter samt Inhalt der Aufträge
	jobs   []*moveJob
	undoID string
	undo   [][2]string // das letzte Verschieben auf derselben Platte

	free func(vol string) uint64
	slow time.Duration // nur Demo: Pause je Block
}

func newMover(a *app) *mover {
	return &mover{a: a, free: func(vol string) uint64 {
		if vol == "" {
			return a.usb.free()
		}
		disk := a.stores.usage(vol)
		return disk.Free()
	}}
}

func (m *mover) remember(pairs [][2]string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.undoID, m.undo = rand.Text(), pairs
	return m.undoID
}

func (m *mover) known(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return id != "" && id == m.undoID
}

func (m *mover) recall(id string) [][2]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if id == "" || id != m.undoID {
		return nil
	}
	pairs := m.undo
	m.undoID, m.undo = "", nil
	return pairs
}

// uses: Ein Auftrag liest oder schreibt gerade auf dieser externen Platte.
func (m *mover) uses(vol string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.ContainsFunc(m.jobs, func(j *moveJob) bool {
		return j.busy() && (under(j.target, vol) || slices.ContainsFunc(j.items, func(it picked) bool { return under(it.path, vol) }))
	})
}

func (m *mover) start(items []picked, target string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.jobs = slices.DeleteFunc(m.jobs, func(j *moveJob) bool { return !j.busy() })
	j := &moveJob{key: moveKey + rand.Text(), items: items, target: target}
	m.jobs = append(m.jobs, j)
	m.launch(j)
}

// launch erwartet die Sperre mu.
func (m *mover) launch(j *moveJob) {
	ctx, cancel := context.WithCancel(context.Background())
	*j = moveJob{key: j.key, items: j.items, target: j.target, phase: "wartet", cancel: cancel}
	go func() {
		defer cancel()
		m.work.Lock()
		defer m.work.Unlock()
		m.run(ctx, j)
	}()
}

func (m *mover) action(key, do string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := slices.IndexFunc(m.jobs, func(j *moveJob) bool { return j.key == key })
	if i < 0 {
		return errors.New("diesen Auftrag gibt es nicht mehr")
	}
	j := m.jobs[i]
	switch {
	case do == "stopp":
		j.cancel()
	case do == "kopieren" && !j.busy():
		m.launch(j)
	case do == "schliessen" && !j.busy():
		m.jobs = slices.Delete(m.jobs, i, i+1)
	case do != "kopieren" && do != "schliessen":
		return errors.New("unbekannte Aktion")
	}
	return nil
}

func (m *mover) run(ctx context.Context, j *moveJob) {
	m.mu.Lock()
	j.phase = "laeuft"
	m.mu.Unlock()
	bad, err := m.moveAll(ctx, j)
	if err == nil && bad.why != nil {
		err = errors.New(strings.TrimSuffix(strings.TrimSpace(bad.text("Nicht verschoben")), "."))
	}
	m.mu.Lock()
	switch {
	case ctx.Err() != nil:
		j.phase = "gestoppt"
	case err != nil:
		j.phase, j.text = "fehler", err.Error()
	default:
		j.phase = "fertig"
	}
	v := j.view(time.Now())
	m.mu.Unlock()
	m.a.mon.note(v.Title + ". " + v.Text)
}

type moveFile struct {
	from, to string
	size     int64
	at       time.Time
}

var errTaken = errors.New("gibt es dort schon mit anderem Inhalt")

func (m *mover) moveAll(ctx context.Context, j *moveJob) (bad misses, err error) {
	type tree struct {
		picked
		dirs, files []moveFile
	}
	a := m.a
	vol, err := a.volume(j.target)
	if err != nil {
		return bad, err
	}
	var todo []tree
	var total, need int64
	files := 0
	for _, it := range j.items {
		t := tree{picked: it}
		if _, err := a.volume(it.path); err != nil {
			return bad, err
		}
		fs.WalkDir(a.data.FS(), it.path, func(p string, e fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return fs.SkipAll
			}
			var info fs.FileInfo
			if err == nil {
				info, err = e.Info()
			}
			if err == nil && !e.IsDir() && !e.Type().IsRegular() {
				err = errors.New("Links und Sonderdateien bleiben liegen")
			}
			if err != nil {
				bad.add(p, err)
				return nil
			}
			f := moveFile{from: p, to: path.Join(j.target, strings.TrimPrefix(p, strings.TrimPrefix(path.Dir(it.path)+"/", "./"))), size: info.Size(), at: info.ModTime()}
			if e.IsDir() {
				t.dirs = append(t.dirs, f)
				return nil
			}
			t.files, files, total = append(t.files, f), files+1, total+f.size
			if there, err := a.data.Lstat(f.to); err != nil || there.Size() != f.size {
				need += f.size
			}
			return nil
		})
		todo = append(todo, t)
	}
	m.mu.Lock()
	j.files, j.total, j.began = files, total, time.Now()
	m.mu.Unlock()
	if free := m.free(vol); need > 0 && uint64(need)+usbReserve > free {
		return misses{}, fmt.Errorf("zu wenig Platz: Nötig sind %s und %s Reserve, frei sind %s. Es wurde nichts verschoben", humanSize(need), humanSize(usbReserve), humanSize(free))
	}
	row := 0 // Fehler hintereinander
	for _, t := range todo {
		if err := m.mkdirs(t.dirs); err != nil {
			bad.add(t.path, err)
			continue
		}
		for _, f := range t.files {
			if ctx.Err() != nil {
				return bad, errStopped
			}
			m.mu.Lock()
			j.current = f.from
			j.index++
			start := j.done
			m.mu.Unlock()
			err := m.moveFile(ctx, j, vol, f)
			m.mu.Lock()
			j.done = start + f.size
			if err == nil {
				j.count++
			}
			m.mu.Unlock()
			if err == nil || errors.Is(err, errTaken) {
				row = 0
			} else {
				row++
			}
			if err == nil {
				continue
			}
			if ctx.Err() != nil {
				return bad, errStopped
			}
			bad.add(f.from, err)
			for _, p := range []string{f.from, j.target} {
				if _, err := a.volume(p); err != nil {
					return bad, err
				}
			}
			if errors.Is(err, syscall.ENOSPC) {
				return bad, errors.New("die Platte ist voll")
			}
			if row >= usbMaxBad {
				return bad, fmt.Errorf("mehrere Dateien hintereinander gingen nicht, zuletzt „%s“: %w", path.Base(f.from), plain(err))
			}
		}
		for _, d := range slices.Backward(t.dirs) {
			a.data.Chtimes(d.to, d.at, d.at)
			a.data.Remove(d.from) // klappt nur, wenn er leer ist
		}
		if !present(a.data, t.path) {
			if t.dir {
				if err := a.follow(t.path, path.Join(j.target, path.Base(t.path))); err != nil {
					bad.add(t.path, err)
				}
			}
			m.mu.Lock()
			j.items = slices.DeleteFunc(slices.Clone(j.items), func(it picked) bool { return it.path == t.path })
			m.mu.Unlock()
		}
	}
	return bad, nil
}

// mkdirs legt nur unterhalb des Ziels an. Fehlt die externe Platte, entsteht so nichts auf den internen.
func (m *mover) mkdirs(dirs []moveFile) error {
	for _, d := range dirs {
		if info, err := m.a.data.Lstat(d.to); err == nil && info.IsDir() {
			continue // Teil von einem angehaltenen Auftrag oder gleicher Ordner
		}
		if err := m.a.data.Mkdir(d.to, 0o775); err != nil {
			return err
		}
		m.a.samba.own(m.a.data, d.to)
		if err := m.a.settle(d.to); err != nil {
			return err
		}
	}
	return nil
}

// moveFile entfernt das Original erst, wenn die Kopie mit ihrem Namen sicher auf der Platte liegt.
func (m *mover) moveFile(ctx context.Context, j *moveJob, vol string, f moveFile) error {
	a := m.a
	in, err := a.data.Open(f.from)
	if err != nil {
		return err
	}
	src := meter{in, ctx, m.slow, func(n int64) {
		m.mu.Lock()
		j.done += n
		m.mu.Unlock()
	}}
	var tmp string
	if there, lerr := a.data.Lstat(f.to); lerr == nil {
		// Von einem unterbrochenen Auftrag kann die Kopie schon da sein.
		if err = errTaken; there.Mode().IsRegular() && there.Size() == f.size {
			if err = a.same(src, f.to); err == nil {
				err = a.settle(f.to)
			}
		}
	} else if tmp, err = a.part(vol); err == nil {
		err = a.place(tmp, f.to, src, f.size, f.at)
	}
	in.Close()
	if err != nil {
		return err
	}
	if _, err := a.volume(f.to); err != nil {
		return err
	}
	if there, err := a.data.Lstat(f.to); err != nil || there.Size() != f.size {
		return errors.New("die Kopie ist nicht vollständig")
	}
	if now, err := a.data.Lstat(f.from); err != nil || now.Size() != f.size || !now.ModTime().Equal(f.at) {
		if tmp != "" {
			a.data.Remove(f.to)
		}
		return errors.New("wurde während des Verschiebens geändert")
	}
	return a.data.Remove(f.from)
}

// same vergleicht jedes Byte, denn danach wird das Original entfernt.
func (a *app) same(src io.Reader, name string) error {
	f, err := a.data.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	x, y := make([]byte, 256<<10), make([]byte, 256<<10)
	for {
		n, err := io.ReadFull(src, x)
		k, _ := io.ReadFull(f, y)
		if n != k || !bytes.Equal(x[:n], y[:k]) {
			return errTaken
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// settle schreibt p und seinen Namen im Ordner fest. Ohne das könnte nach einem Stromausfall beides fehlen, Original und Kopie.
// Auch p selbst: FAT32 trägt die Größe nach dem Umbenennen erst dann in den Ordner ein.
func (a *app) settle(p string) error {
	for _, name := range []string{p, path.Dir(p)} {
		f, err := a.data.Open(name)
		if err != nil {
			return err
		}
		err = f.Sync()
		f.Close()
		if err != nil && runtime.GOOS != "windows" { // Windows kann das nicht bei nur gelesenen Dateien und Ordnern
			return err
		}
	}
	return nil
}

func (m *mover) views() []usbView {
	m.mu.Lock()
	defer m.mu.Unlock()
	var list []usbView
	for _, j := range m.jobs {
		list = append(list, j.view(time.Now()))
	}
	return list
}

func (j *moveJob) view(now time.Time) usbView {
	name := "„" + path.Base(j.target) + "“"
	if j.target == "." {
		name = "„Alle Dateien“"
	}
	v := usbView{Key: j.key, Phase: j.phase, Percent: -1, Move: true}
	if j.count > 0 {
		v.Target = j.target
	}
	moved := plural(j.count, "Datei", "Dateien") + " verschoben."
	const rest = " Der Rest liegt noch am alten Ort."
	switch j.phase {
	case "wartet":
		v.Title, v.Text = "Verschieben nach "+name+" wartet", "Ist dran, sobald der andere Auftrag fertig ist."
	case "laeuft":
		v.Title, v.Text = "Verschiebe nach "+name, "Die Dateien werden gezählt …"
		if j.index > 0 {
			v.Percent, v.Text = progress(now, j.began, j.index, j.files, j.done, j.total)
			v.Detail = path.Base(j.current)
		}
	case "fertig":
		v.Title, v.Text = "Fertig verschoben nach "+name, moved
	case "gestoppt":
		v.Title, v.Text, v.Here = "Angehalten: Verschieben nach "+name, moved+rest, true
	case "fehler":
		v.Title, v.Text, v.Here = "Nicht alles nach "+name+" verschoben", moved+" Problem: "+j.text+"."+rest, true
	}
	return v
}

// cards sind alle Karten oben auf der Seite: USB-Sticks und laufendes Verschieben.
func (a *app) cards() []usbView { return append(a.usb.views(), a.mover.views()...) }
