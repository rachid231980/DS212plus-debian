// Externe USB-Platten als fester Speicher: Jede wird ein eigener Ordner in der obersten Ebene.
// Erkannt wird sie an der Kennung ihres Dateisystems, nicht am Anschluss.
package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	extTrash = ".nas-papierkorb" // je Platte, denn Verschieben geht nur innerhalb einer Platte. In .papierkorb legt Samba ab.
	usbAsk   = 200e9             // ab dieser Größe (Bytes) wird nie von selbst kopiert
)

var storeFS = []string{"ext2", "ext3", "ext4", "exfat", "vfat", "ntfs"}

type store struct {
	UUID string `json:"uuid"`
	Name string `json:"name"`               // Ordner
	Out  bool   `json:"entfernt,omitempty"` // sicher entfernt, fehlt also mit Absicht
}

type mounted struct{ RO, Gone bool }

type stores struct {
	a       *app
	demoDir string
	op      sync.Mutex // immer nur ein Ein- oder Aushängen, kann dauern

	mu      sync.Mutex // schützt alles bis zur Leerzeile, nie lange gehalten
	here    map[string]usbDev
	ejected map[string]bool // steckt noch, soll aber nicht von selbst zurückkommen
	closing map[string]bool
	live    map[string]bool // zuletzt gemeldeter Stand
	since   map[string]time.Time
	failed  map[string]bool

	stopRights func()
	attach     func(d usbDev, name string) error
	detach     func(name string, lazy bool) error
	mounts     func() map[string]mounted
	usage      func(name string) usage
	grace      time.Duration // so lange darf eine Platte nach dem Start fehlen
	pause      time.Duration
}

func newStores(a *app, demoDir string) *stores {
	st := &stores{a: a, demoDir: demoDir, here: map[string]usbDev{}, ejected: map[string]bool{}, closing: map[string]bool{},
		live: map[string]bool{}, since: map[string]time.Time{}, failed: map[string]bool{},
		stopRights: func() {}, grace: 2 * time.Minute, pause: 500 * time.Millisecond}
	at := func(name string) string { return filepath.Join(a.dataDir, name) }
	st.usage = func(name string) usage { return diskUsage(at(name)) }
	if a.demo {
		// Einhängen heißt hier: den Beispielordner in den Datenordner schieben.
		st.attach = func(_ usbDev, name string) error { return os.Rename(demoDir, at(name)) }
		st.detach = func(name string, _ bool) error { return os.Rename(at(name), demoDir) }
		st.mounts = func() map[string]mounted {
			on := map[string]mounted{}
			for _, s := range st.list() {
				if info, err := os.Stat(at(s.Name)); err == nil && info.IsDir() {
					on[s.Name] = mounted{}
				}
			}
			return on
		}
		st.usage = func(string) usage { return usage{Total: 1862 << 30, Used: 512 << 30} }
		return st
	}
	// Ein- und ausgehängt wird für das ganze System. In diesem Dienst selbst (PrivateTmp) sähen Samba und minidlna nichts davon.
	cmd := func(name string, args ...string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		return run(ctx, "", name, args...)
	}
	st.attach = func(d usbDev, name string) error {
		uid, gid, err := dataOwner()
		if err != nil {
			return err
		}
		return cmd("systemd-mount", storeArgs(d, at(name), uid, gid)...)
	}
	st.detach = func(name string, lazy bool) error {
		args := []string{"--target", "1", "--mount", "--", "umount"}
		if lazy {
			args = append(args, "-l")
		}
		return cmd("nsenter", append(args, "--", at(name))...)
	}
	st.mounts = func() map[string]mounted {
		b, _ := os.ReadFile("/proc/self/mountinfo")
		return parseMounts(string(b), a.dataDir, func(dev string) bool {
			_, err := os.Stat("/sys/dev/block/" + dev)
			return err != nil
		})
	}
	return st
}

func dataOwner() (uid, gid int, err error) {
	u, err := user.Lookup(dataUser)
	if err != nil {
		return 0, 0, err
	}
	uid, _ = strconv.Atoi(u.Uid)
	gid, _ = strconv.Atoi(u.Gid)
	return uid, gid, nil
}

func storeArgs(d usbDev, dir string, uid, gid int) []string {
	return []string{"--quiet", "--collect", "--automount=no", "--fsck=no", "--type=" + d.FS, "--options=" + rwOpts(d.FS, uid, gid), "--", d.Dev, dir}
}

func rwOpts(fsType string, uid, gid int) string {
	opt := "rw,noatime,nosuid,nodev,noexec"
	if strings.HasPrefix(fsType, "ext") {
		opt += ",errors=remount-ro"
	} else {
		opt += fmt.Sprintf(",uid=%d,gid=%d,umask=0002", uid, gid) // diese Formate kennen keine Besitzer
	}
	switch fsType {
	case "vfat":
		opt += ",utf8"
	case "ntfs":
		opt += ",windows_names" // sonst entstehen Namen, die Windows nicht öffnen kann
	}
	return opt
}

var mountEsc = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)

// parseMounts nennt, was direkt unter dir eingehängt ist. Gone: Das Gerät dahinter ist abgezogen.
func parseMounts(info, dir string, gone func(dev string) bool) map[string]mounted {
	on := map[string]mounted{}
	for _, line := range strings.Split(info, "\n") {
		f := strings.Fields(line)
		if len(f) < 10 {
			continue
		}
		name, ok := strings.CutPrefix(mountEsc.Replace(f[4]), strings.TrimRight(dir, "/")+"/")
		if !ok || strings.Contains(name, "/") {
			continue
		}
		ro := func(opts string) bool { return slices.Contains(strings.Split(opts, ","), "ro") }
		on[name] = mounted{RO: ro(f[5]) || ro(f[len(f)-1]), Gone: gone(f[2])}
	}
	return on
}

func (st *stores) list() []store { return st.a.dev.get().Stores }

// has vergleicht wie Samba und Windows ohne Groß- und Kleinschreibung.
func (st *stores) has(name string) bool {
	return slices.ContainsFunc(st.list(), func(s store) bool { return strings.EqualFold(s.Name, name) })
}

func (st *stores) find(name string) (store, bool) {
	list := st.list()
	if i := slices.IndexFunc(list, func(s store) bool { return s.Name == name }); i >= 0 {
		return list[i], true
	}
	return store{}, false
}

func (st *stores) online(name string) bool {
	st.mu.Lock()
	closing := st.closing[name]
	st.mu.Unlock()
	m, on := st.mounts()[name]
	return on && !m.Gone && !closing
}

// away: Der Ordner liegt auf einer externen Platte, die gerade nicht da ist.
func (st *stores) away(name string) bool {
	_, ok := st.find(name)
	return ok && !st.online(name)
}

func (st *stores) onlineNames() []string {
	var list []string
	for _, s := range st.list() {
		if st.online(s.Name) {
			list = append(list, s.Name)
		}
	}
	return list
}

// volume nennt die externe Platte, auf der p liegt. Leer heißt: interne Platten.
// Der Fehler verhindert, dass ohne die Platte etwas auf den internen Platten landet.
func (a *app) volume(p string) (string, error) {
	top, _, _ := strings.Cut(p, "/")
	if _, ok := a.stores.find(top); !ok {
		return "", nil
	}
	if !a.stores.online(top) {
		return "", errors.New("„" + top + "“ liegt auf einer externen Platte, die gerade nicht angeschlossen ist")
	}
	return top, nil
}

// sync gleicht die eingerichteten Platten mit dem ab, was steckt. devs sind die nicht eingehängten.
func (st *stores) sync(devs []usbDev) {
	st.op.Lock()
	defer st.op.Unlock()
	here := map[string]usbDev{}
	for _, d := range devs {
		if d.UUID != "" {
			here[d.UUID] = d
		}
	}
	for _, s := range st.list() {
		m, on := st.mounts()[s.Name]
		if on && m.Gone {
			st.stopRights()
			if err := st.detach(s.Name, true); err != nil {
				log.Printf("Externe Platte %s: %v", s.Name, err)
			}
			on = false
		}
		st.mu.Lock()
		was, known := st.live[s.Name]
		d, plugged := here[s.UUID]
		skip := st.ejected[d.Key]
		st.mu.Unlock()
		if !on && was {
			st.a.mon.note("„" + s.Name + "“ wurde abgezogen, ohne sicher entfernt zu werden")
		}
		if !on && plugged && !skip {
			if err := st.connect(d, s); err == nil {
				delete(here, s.UUID)
				st.a.mon.note("„" + s.Name + "“ angeschlossen")
				continue
			}
		}
		if !known || on != was {
			st.changed(s.Name, on, false)
		}
	}
	st.mu.Lock()
	st.here = here
	st.mu.Unlock()
}

// connect erwartet die Sperre op.
func (st *stores) connect(d usbDev, s store) error {
	a := st.a
	var err error
	if _, lerr := a.data.Lstat(s.Name); lerr == nil && a.data.Remove(s.Name) != nil {
		// Liegt hier schon etwas auf den internen Platten, bleibt es sichtbar, statt verdeckt zu werden.
		err = a.data.Rename(s.Name, s.Name+" (intern)")
	}
	if err == nil {
		err = st.attach(d, s.Name)
	}
	if _, on := st.mounts()[s.Name]; err == nil && !on {
		// Ohne diese Prüfung landete alles Weitere im leeren Ordner auf den internen Platten.
		err = errors.Join(errors.New("eingehängt, aber für diesen Dienst nicht sichtbar"), st.detach(s.Name, false))
	}
	st.mu.Lock()
	st.failed[s.Name] = err != nil
	if err == nil {
		delete(st.ejected, d.Key)
		delete(st.here, s.UUID)
	}
	st.mu.Unlock()
	if err != nil {
		log.Printf("Externe Platte %s: %v", s.Name, err)
		a.data.Remove(s.Name) // leerer Einhängepunkt
		return errors.New("diese Platte lässt sich nicht öffnen, prüfe sie am PC auf Fehler")
	}
	if s.Out {
		if err := st.setOut(s.Name, false); err != nil {
			log.Printf("Einstellungen: %v", err)
		}
	}
	a.data.RemoveAll(path.Join(s.Name, uploadDir))
	if strings.HasPrefix(d.FS, "ext") {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		st.stopRights = func() { cancel(); <-done }
		go func() {
			defer close(done)
			a.fixRights(ctx, s.Name)
		}()
	}
	st.changed(s.Name, true, true)
	return nil
}

func (st *stores) setOut(name string, out bool) error {
	return st.a.dev.change(func(s *settings) {
		s.Stores = slices.Clone(s.Stores)
		for i := range s.Stores {
			if s.Stores[i].Name == name {
				s.Stores[i].Out = out
			}
		}
	})
}

func (st *stores) mark(name string, on bool) {
	if !on {
		st.a.data.Remove(name) // leerer Einhängepunkt, sonst sähe der Ordner benutzbar aus
	}
	st.mu.Lock()
	st.live[name], st.since[name] = on, time.Now()
	st.mu.Unlock()
}

// changed bringt auch Samba und Fernseher auf den neuen Stand. fresh: Der Inhalt kann sich geändert haben.
func (st *stores) changed(name string, on, fresh bool) {
	st.mark(name, on)
	if err := errors.Join(st.a.samba.refresh(name, !on), st.a.tvStore(name, fresh)); err != nil {
		log.Printf("Externe Platte %s: %v", name, err)
	}
}

func (st *stores) setClosing(name string, v bool) {
	st.mu.Lock()
	st.closing[name] = v
	st.mu.Unlock()
}

// eject erwartet die Sperre op. Zuerst lassen alle anderen los, dann wird ausgehängt. Das schreibt auch den letzten Rest.
func (st *stores) eject(s store) error {
	if !st.online(s.Name) {
		return errors.New("„" + s.Name + "“ ist nicht angeschlossen")
	}
	st.setClosing(s.Name, true)
	defer st.setClosing(s.Name, false)
	if st.a.mover.uses(s.Name) {
		return errors.New("gerade wird noch etwas verschoben. Warte, bis es fertig ist, oder halte es an")
	}
	st.stopRights()
	if err := errors.Join(st.a.samba.refresh(s.Name, true), st.a.tvStore(s.Name, false)); err != nil {
		log.Printf("Externe Platte %s: %v", s.Name, err)
	}
	st.a.data.Remove(path.Join(s.Name, uploadDir))
	var err error
	for range 10 {
		if err = st.detach(s.Name, false); err == nil {
			break
		}
		time.Sleep(st.pause)
	}
	if err != nil {
		log.Printf("Externe Platte %s: %v", s.Name, err)
		st.setClosing(s.Name, false)
		st.changed(s.Name, true, false)
		return errors.New("„" + s.Name + "“ wird gerade noch benutzt. Beende laufende Filme, Kopien und Downloads und versuche es noch einmal")
	}
	st.mark(s.Name, false)
	if devs, err := st.a.usb.list(); err == nil {
		st.mu.Lock()
		for _, d := range devs {
			if d.UUID == s.UUID {
				st.here[d.UUID], st.ejected[d.Key] = d, true
			}
		}
		st.mu.Unlock()
	}
	return st.setOut(s.Name, true)
}

func (st *stores) adopt(d usbDev, name string) error {
	st.op.Lock()
	defer st.op.Unlock()
	switch {
	case !slices.Contains(storeFS, d.FS) || d.UUID == "":
		return errors.New("diese Platte geht nicht als Speicher, dafür braucht sie exFAT, NTFS, FAT32 oder ext4")
	case slices.ContainsFunc(st.list(), func(s store) bool { return s.UUID == d.UUID }):
		return errors.New("diese Platte ist schon eingerichtet")
	case slices.ContainsFunc(st.a.dev.get().Backups, func(b backupDisk) bool { return b.UUID == d.UUID }):
		return errors.New("diese Platte ist für die Sicherung eingerichtet. Unter „System“ kannst du das ändern")
	case validName(name) != nil:
		return errName
	case !shareable(name) || netName(name) != name:
		return errors.New("dieser Name geht nicht, nimm nur Buchstaben, Ziffern, Leerzeichen und Striche")
	}
	if err := st.a.free(name); err != nil {
		return err
	}
	s := store{UUID: d.UUID, Name: name}
	drop := func(x store) bool { return x.UUID == d.UUID }
	if err := st.a.dev.change(func(set *settings) { set.Stores = append(slices.Clone(set.Stores), s) }); err != nil {
		return err
	}
	if err := st.connect(d, s); err != nil {
		return errors.Join(err, st.a.dev.change(func(set *settings) { set.Stores = slices.DeleteFunc(slices.Clone(set.Stores), drop) }))
	}
	return nil
}

// forget vergisst die Platte samt Rechten. Die Dateien darauf bleiben.
func (st *stores) forget(name string) error {
	st.op.Lock()
	defer st.op.Unlock()
	s, ok := st.find(name)
	if !ok {
		return errors.New("diese externe Platte ist nicht eingerichtet")
	}
	if st.online(name) {
		if err := st.eject(s); err != nil {
			return err
		}
	}
	if err := errors.Join(st.a.samba.drop(name), st.a.tvMove(name, "")); err != nil {
		return err
	}
	st.mu.Lock()
	delete(st.ejected, st.here[s.UUID].Key)
	delete(st.live, name)
	delete(st.failed, name)
	st.mu.Unlock()
	return st.a.dev.change(func(set *settings) {
		set.Stores = slices.DeleteFunc(slices.Clone(set.Stores), func(x store) bool { return x.UUID == s.UUID })
	})
}

type storeView struct {
	Name, Text    string
	Away, Plugged bool // Plugged: steckt, ist aber getrennt
	Disk          usage
}

func (st *stores) views() []storeView {
	var list []storeView
	for _, s := range st.list() {
		v := storeView{Name: s.Name, Away: !st.online(s.Name)}
		st.mu.Lock()
		_, v.Plugged = st.here[s.UUID]
		failed := st.failed[s.Name]
		st.mu.Unlock()
		switch {
		case !v.Away:
			v.Disk = st.usage(s.Name)
			v.Text = humanSize(v.Disk.Free()) + " frei von " + humanSize(v.Disk.Total)
		case failed && v.Plugged:
			v.Text = "Nicht lesbar"
		case s.Out:
			v.Text = "Sicher entfernt"
		default:
			v.Text = "Nicht angeschlossen"
		}
		list = append(list, v)
	}
	return list
}

func (st *stores) problems(now time.Time) []string {
	var list []string
	on := st.mounts()
	for _, s := range st.list() {
		st.mu.Lock()
		_, plugged := st.here[s.UUID]
		since, known := st.since[s.Name]
		failed, closing := st.failed[s.Name], st.closing[s.Name]
		st.mu.Unlock()
		m, up := on[s.Name]
		switch {
		case closing:
		case up && !m.Gone && m.RO:
			list = append(list, "„"+s.Name+"“ lässt sich nur lesen. Die externe Platte hat Fehler oder wurde am PC nicht sauber getrennt. Prüfe sie dort.")
		case up && !m.Gone:
		case failed && plugged:
			list = append(list, "Die externe Platte für „"+s.Name+"“ lässt sich nicht öffnen. Prüfe sie am PC auf Fehler.")
		case !s.Out && known && now.Sub(since) > st.grace:
			list = append(list, "Die externe Platte mit „"+s.Name+"“ fehlt. Prüfe Kabel und Netzteil.")
		}
	}
	return list
}

// fixRights: Auf einer Platte vom alten NAS gehören Dateien fremden Benutzern.
// Geändert wird nur, was Samba sonst nicht schreiben oder der Fernseher nicht lesen könnte.
func (a *app) fixRights(ctx context.Context, name string) {
	uid, gid, err := dataOwner()
	if err != nil {
		return
	}
	root, err := a.data.OpenRoot(name)
	if err != nil {
		return
	}
	defer root.Close()
	n := 0
	fs.WalkDir(root.FS(), ".", func(p string, e fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return nil
		}
		if p != "." && e.IsDir() && unseen(e.Name()) {
			return fs.SkipDir
		}
		info, err := e.Info()
		if err != nil || !(e.IsDir() || e.Type().IsRegular()) || !foreign(info, uid) {
			return nil
		}
		add := fs.FileMode(0o644)
		if e.IsDir() {
			add = 0o755
		}
		if err := errors.Join(root.Chown(p, uid, gid), root.Chmod(p, info.Mode().Perm()|add)); err != nil {
			log.Printf("Rechte %s/%s: %v", name, p, err)
			return nil
		}
		n++
		return nil
	})
	if n > 0 {
		log.Printf("Rechte auf %s angepasst: %d", name, n)
	}
}

// storeName schlägt einen Ordnernamen vor. Namen ohne Buchstaben hat DSM vergeben (Versionsnummern).
func storeName(label string) string {
	if !shareable(label) || netName(label) != label || !strings.ContainsFunc(label, unicode.IsLetter) || label == usbNoName {
		return "Externe Platte"
	}
	return label
}

func (a *app) storeAction(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PostFormValue("name"))
	st, home := a.stores, folderURL(".")
	switch r.PostFormValue("aktion") {
	case "verwenden":
		d, err := a.usb.take(r.PostFormValue("stick"))
		if err == nil {
			err = st.adopt(d, name)
		}
		if err != nil {
			back(w, r, here(r), "", err)
			return
		}
		a.usb.drop(d.Key)
		a.mon.note("„" + name + "“ als externer Speicher eingerichtet")
		back(w, r, folderURL(name), "„"+name+"“ ist eingerichtet. Wer den Ordner im Netzwerk sieht, stellst du unter „Freigaben“ ein.", nil)
	case "trennen":
		s, ok := st.find(name)
		err := errors.New("diese externe Platte ist nicht eingerichtet")
		if ok {
			st.op.Lock()
			err = st.eject(s)
			st.op.Unlock()
		}
		if err != nil {
			back(w, r, folderURL(name), "", err)
			return
		}
		a.mon.note("„" + name + "“ sicher entfernt")
		back(w, r, home, "„"+name+"“ ist sicher entfernt. Du kannst die Platte jetzt abziehen.", nil)
	case "verbinden":
		s, ok := st.find(name)
		st.op.Lock()
		st.mu.Lock()
		d, plugged := st.here[s.UUID]
		st.mu.Unlock()
		err := errors.New("die Platte steckt nicht mehr, steck sie wieder ein")
		if ok && plugged {
			err = st.connect(d, s)
		}
		st.op.Unlock()
		back(w, r, folderURL(name), "„"+name+"“ ist wieder da.", err)
	case "vergessen":
		err := errors.New("bitte zuerst bestätigen")
		if r.PostFormValue("sicher") == "ja" {
			err = st.forget(name)
		}
		if err != nil {
			back(w, r, folderURL(name), "", err)
			return
		}
		a.mon.note("„" + name + "“ wird nicht mehr als Speicher verwendet")
		a.usb.scan(false)
		back(w, r, home, "„"+name+"“ ist kein Speicher mehr. Die Dateien auf der Platte sind noch da.", nil)
	default:
		back(w, r, url.URL{Path: "/dateien"}, "", errors.New("unbekannte Aktion"))
	}
}
