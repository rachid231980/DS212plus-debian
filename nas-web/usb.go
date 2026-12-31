// USB-Kopierer: Beim Einstecken landet alles in Import/<Datum>. Vom Stick wird nur gelesen.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	importDir  = "Import"
	usbPart0   = importDir + "/.usb-teil" // halbe Datei, nach einem Stromausfall beim nächsten Mal ersetzt
	usbMount   = "/run/nas-web/usb"
	usbReserve = 1 << 30 // so viel bleibt auf dem NAS frei
	usbMaxBad  = 5       // so viele unlesbare Dateien hintereinander: Stick weg oder kaputt
	usbNoName  = "USB-Stick"
	usbShow    = 500 // so viele Einträge zeigt die Auswahl je Ordner
)

// Nur gängige Dateisysteme, mit Optionen, bei denen wirklich nichts auf den Stick geschrieben wird.
// noload/norecovery: sonst würde das Journal auch beim Nur-Lesen-Einhängen nachgetragen.
var usbFS = map[string]string{
	"vfat": ",utf8,tz=UTC", "exfat": "", "ntfs": "", "hfsplus": "",
	"ext2": "", "ext3": ",noload", "ext4": ",noload",
}

// Was Windows, macOS, Android, Linux und DSM (Vorschaubilder, Papierkorb) selbst anlegen.
var usbJunk = []string{"system volume information", "$recycle.bin", "recycler", "lost.dir", "lost+found", "found.000", "thumbs.db", "desktop.ini",
	"@eadir", "@tmp", "#recycle", "#snapshot",
	".trashes", ".spotlight-v100", ".fseventsd", ".temporaryitems", ".ds_store", ".android_secure"}

type usbDev struct {
	Key, Dev, Name, UUID, FS string
	Size                     uint64
}

type usbSkip struct {
	UUID string `json:"uuid"`
	Name string `json:"name"`
}

type usbJob struct {
	usbDev
	phase         string // bereit, wartet, laeuft, fertig, gestoppt, fehler, fremd
	text, current string
	hidden, gone  bool // ausgeblendet, abgezogen
	cancel        context.CancelFunc
	began         time.Time // Beginn des Kopierens
	total, done   int64     // Bytes
	files, count  int       // zu kopieren, kopiert
	index         int       // laufende Datei
	skipped       int       // schon früher kopiert
	left          int       // versteckte und besondere Dateien
	bad           []string  // nicht lesbar
	target        string
	picks         []string // nur diese Ordner und Dateien, leer = alles
	save          bool     // Sicherungsplatte
	last          time.Time
	moved         int   // auf der Sicherungsplatte nur verschoben
	why           error // erster Grund, warum etwas in der Sicherung fehlt
}

func (j *usbJob) busy() bool { return j.phase == "laeuft" || j.phase == "wartet" }

type usbCopier struct {
	mu   sync.Mutex // schützt jobs samt Inhalt
	work sync.Mutex // immer nur ein Stick gleichzeitig
	jobs []*usbJob
	a    *app
	log  string // Merkliste der schon kopierten Dateien

	list  func() ([]usbDev, error)
	mount func(usbDev) (fs.FS, func(), error)
	open  func(usbDev) (bigRoot, func() error, error) // zum Schreiben, nur für die Sicherung
	free  func() uint64
	room  func() uint64 // freier Platz auf der Sicherungsplatte
	now   func() time.Time
	slow  time.Duration // nur Demo: Pause je Block
}

func newUSB(a *app, logFile string) *usbCopier {
	return &usbCopier{a: a, log: logFile, list: usbList, mount: usbOpen, open: usbOpenRW, now: time.Now,
		room: func() uint64 { return diskUsage(usbMount).Free() },
		free: func() uint64 { return diskUsage(a.dataDir).Free() }}
}

// usbSig ändert sich, wenn ein Stick oder eine Speicherkarte kommt oder geht. Liest nur sysfs, weckt also keine Platte.
func usbSig() string {
	var b strings.Builder
	for _, d := range blockDevs() {
		if d.USB {
			dir := "/sys/block/" + filepath.Base(d.Dev)
			parts, _ := filepath.Glob(dir + "/sd*")
			size, _ := os.ReadFile(dir + "/size")
			fmt.Fprintf(&b, "%s %s %s %d\n", d.Dev, size, diskSeq(d.Dev), len(parts))
		}
	}
	return b.String()
}

// diskSeq zählt bei jedem Einstecken hoch, auch wenn der Name gleich bleibt.
func diskSeq(dev string) string {
	b, _ := os.ReadFile("/sys/block/" + filepath.Base(dev) + "/diskseq")
	return strings.TrimSpace(string(b))
}

func usbList() ([]usbDev, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	exec.CommandContext(ctx, "udevadm", "settle", "--timeout=10").Run()
	out, err := exec.CommandContext(ctx, "lsblk", "-J", "-b", "-o", lsblkCols).Output()
	if err != nil {
		return nil, fmt.Errorf("lsblk: %w", err)
	}
	return parseLsblk(out, diskSeq)
}

// Nur mit NAME stehen die Partitionen unter ihrer Platte, sonst liefert lsblk eine flache Liste.
const lsblkCols = "NAME,PATH,TYPE,TRAN,FSTYPE,LABEL,UUID,SIZE,MOUNTPOINT,PARTTYPE"

type lsblkDev struct {
	Path, Type, Tran, FSType, Label, UUID, Mountpoint, PartType string
	Size                                                        uint64
	Children                                                    []lsblkDev
}

const efiPart = "c12a7328-f81f-11d2-ba4b-00a0c93ec93b"

// parseLsblk liefert USB-Speicher, den Debian nicht selbst benutzt. Ist ein Teil davon eingehängt
// (Startstick, fest eingerichtete Sicherungsplatte), bleibt das ganze Gerät außen vor.
func parseLsblk(out []byte, seq func(string) string) ([]usbDev, error) {
	var r struct{ BlockDevices []lsblkDev }
	if err := json.Unmarshal(out, &r); err != nil {
		return nil, err
	}
	var used func(d lsblkDev) bool
	used = func(d lsblkDev) bool { return d.Mountpoint != "" || slices.ContainsFunc(d.Children, used) }
	var list []usbDev
	for _, disk := range r.BlockDevices {
		if disk.Type == "part" {
			return nil, errors.New("lsblk liefert keinen Baum")
		}
		if disk.Tran != "usb" || disk.Type != "disk" || disk.Size == 0 || used(disk) {
			continue
		}
		parts := disk.Children
		if len(parts) == 0 {
			parts = []lsblkDev{disk} // Dateisystem ohne Partition
		}
		for _, p := range parts {
			// Kleine Bereiche ohne Dateisystem (reserviert) und der Startbereich sind keine Daten.
			if strings.EqualFold(p.PartType, efiPart) || (p.FSType == "" && len(parts) > 1) {
				continue
			}
			name := strings.TrimSpace(p.Label)
			if name == "" {
				name = usbNoName
			}
			list = append(list, usbDev{Key: p.Path + "#" + seq(disk.Path), Dev: p.Path, Name: name, UUID: p.UUID, FS: p.FSType, Size: p.Size})
		}
	}
	return list, nil
}

func mountArgs(d usbDev) []string {
	return []string{"-t", d.FS, "-o", "ro,nosuid,nodev,noexec" + usbFS[d.FS], "--", d.Dev, usbMount}
}

func usbOpen(d usbDev) (fs.FS, func(), error) {
	if err := os.MkdirAll(usbMount, 0o700); err != nil {
		return nil, nil, err
	}
	cmd := func(name string, args ...string) error {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		return run(ctx, "", name, args...)
	}
	if err := cmd("mount", mountArgs(d)...); err != nil {
		return nil, nil, err
	}
	leave := func() {
		if cmd("umount", usbMount) != nil {
			cmd("umount", "-l", usbMount)
		}
	}
	root, err := openRoot(usbMount) // Links auf dem Stick führen nicht hinaus
	if err != nil {
		leave()
		return nil, nil, err
	}
	return root.FS(), func() { root.Close(); leave() }, nil
}

// watch startet Kopien nur beim Einstecken. Was beim Start schon steckt, wartet auf einen Klick.
func (u *usbCopier) watch() {
	last := usbSig()
	u.scan(false)
	for {
		time.Sleep(3 * time.Second)
		if s := usbSig(); s != last {
			last = s
			u.scan(true)
		}
	}
}

func (u *usbCopier) scan(plugged bool) {
	devs, err := u.list()
	if err != nil {
		log.Printf("USB: %v", err)
		return
	}
	u.a.stores.sync(devs)
	set := u.a.dev.get()
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, j := range u.jobs {
		j.gone = !slices.ContainsFunc(devs, func(d usbDev) bool { return d.Key == j.Key })
	}
	// Ergebnisse bleiben nach dem Abziehen stehen, bis der nächste Stick kommt.
	fresh := slices.ContainsFunc(devs, func(d usbDev) bool { return u.find(d.Key) == nil })
	u.jobs = slices.DeleteFunc(u.jobs, func(j *usbJob) bool {
		return j.gone && !j.busy() && (fresh || j.hidden || j.phase == "bereit" || j.phase == "fremd")
	})
	for _, d := range devs {
		if slices.ContainsFunc(set.Stores, func(s store) bool { return s.UUID == d.UUID }) {
			continue
		}
		if u.find(d.Key) != nil || (d.UUID != "" && slices.ContainsFunc(set.USBSkip, func(s usbSkip) bool { return s.UUID == d.UUID })) {
			continue
		}
		b, save := set.backup(d.UUID)
		j := &usbJob{usbDev: d, phase: "bereit", save: save, last: b.Last}
		u.jobs = append(u.jobs, j)
		if _, ok := usbFS[d.FS]; !ok {
			j.phase = "fremd"
		} else if plugged && (save || !set.USBOff && d.Size < usbAsk) {
			u.start(j, false, nil)
		}
	}
}

// find und start erwarten die Sperre mu.
func (u *usbCopier) find(key string) *usbJob {
	if i := slices.IndexFunc(u.jobs, func(j *usbJob) bool { return j.Key == key }); i >= 0 {
		return u.jobs[i]
	}
	return nil
}

// take liefert ein Gerät, das gerade nicht kopiert wird.
func (u *usbCopier) take(key string) (usbDev, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	j := u.find(key)
	switch {
	case j == nil || j.gone:
		return usbDev{}, errors.New("diese Platte steckt nicht mehr, steck sie wieder ein")
	case j.busy():
		return usbDev{}, errors.New("halte zuerst das Kopieren an")
	}
	return j.usbDev, nil
}

func (u *usbCopier) drop(key string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.jobs = slices.DeleteFunc(u.jobs, func(j *usbJob) bool { return j.Key == key })
}

func (u *usbCopier) start(j *usbJob, all bool, picks []string) {
	ctx, cancel := context.WithCancel(context.Background())
	*j = usbJob{usbDev: j.usbDev, gone: j.gone, phase: "wartet", cancel: cancel, picks: picks, save: j.save, last: j.last}
	go func() {
		defer cancel()
		u.work.Lock()
		defer u.work.Unlock()
		u.run(ctx, j, all)
	}()
}

var errStopped = errors.New("angehalten")

func (u *usbCopier) run(ctx context.Context, j *usbJob, all bool) {
	u.mu.Lock()
	j.phase = "laeuft"
	u.mu.Unlock()
	err := ctx.Err()
	saving := j.saving()
	if err == nil && saving {
		if dst, leave, oerr := u.open(j.usbDev); oerr != nil {
			log.Printf("Sicherung: %v", oerr)
			err = errors.New("die Platte lässt sich nicht beschreiben, prüfe sie am PC auf Fehler")
		} else {
			err = u.saveAll(ctx, j, dst)
			if lerr := leave(); lerr != nil && err == nil {
				log.Printf("Sicherung: %v", lerr)
				err = errors.New("die Platte ließ sich nicht sauber trennen, warte eine Minute mit dem Abziehen")
			}
		}
	} else if err == nil {
		var src fs.FS
		var leave func()
		if src, leave, err = u.mount(j.usbDev); err != nil {
			log.Printf("USB: %v", err)
			err = errors.New("der Stick lässt sich nicht lesen")
		} else {
			err = u.copyAll(ctx, j, src, all)
			leave() // erst aushängen, dann „Fertig“ melden
		}
	}
	u.mu.Lock()
	name, count := j.Name, j.count
	switch {
	case ctx.Err() != nil:
		j.phase = "gestoppt"
	case err != nil:
		j.phase, j.text = "fehler", err.Error()
	case len(j.bad) > 0 && saving:
		j.phase = "fehler"
		j.text = fmt.Sprintf("%s in der Sicherung: %s (%v)", plural(len(j.bad), "Datei fehlt", "Dateien fehlen"), few(j.bad), j.why)
	case len(j.bad) > 0:
		j.phase = "fehler"
		j.text = fmt.Sprintf("%s nicht lesbar: %s", plural(len(j.bad), "Datei", "Dateien"), strings.Join(j.bad[:min(3, len(j.bad))], ", "))
	default:
		j.phase = "fertig"
	}
	phase, text := j.phase, j.text
	if saving {
		b, _ := u.a.dev.get().backup(j.UUID)
		j.last = b.Last
		v := j.view(time.Now())
		u.mu.Unlock()
		u.a.mon.note(v.Title + ". " + strings.TrimSuffix(v.Text, " Du kannst die Platte jetzt abziehen."))
		return
	}
	u.mu.Unlock()
	switch phase {
	case "fertig":
		u.a.mon.note(plural(count, "Datei", "Dateien") + " von „" + name + "“ kopiert")
	case "gestoppt":
		u.a.mon.note("Kopieren von „" + name + "“ angehalten")
	default:
		u.a.mon.note("Kopieren von „" + name + "“ nicht vollständig: " + text)
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

type usbFile struct {
	path string
	size int64
	time time.Time
	id   string
}

// usbTake sagt, ob etwas kopiert wird. junk ist, was Systeme selbst anlegen und niemand vermisst.
// In .picasaoriginals legt Picasa die Originale bearbeiteter Fotos ab, sie müssen mit.
func usbTake(e fs.DirEntry) (take, junk bool) {
	name := strings.ToLower(e.Name())
	junk = slices.Contains(usbJunk, name) || strings.HasPrefix(name, "._")
	return !junk && (!strings.HasPrefix(name, ".") || name == ".picasaoriginals") && (e.IsDir() || e.Type().IsRegular()), junk
}

func (u *usbCopier) copyAll(ctx context.Context, j *usbJob, src fs.FS, all bool) error {
	seen, err := u.loadLog()
	if err != nil {
		return err
	}
	var todo []usbFile
	var total int64
	skipped, left := 0, 0
	var bad []string
	visit := func(p string, e fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return errStopped
		}
		if err != nil {
			if p == "." {
				return errors.New("der Stick lässt sich nicht lesen")
			}
			bad = append(bad, p)
			return nil
		}
		if p == "." {
			return nil
		}
		if take, junk := usbTake(e); !take {
			if !junk {
				left++
			}
			if e.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if e.IsDir() {
			return nil
		}
		info, err := e.Info()
		if err != nil {
			bad = append(bad, p)
			return nil
		}
		f := usbFile{path: p, size: info.Size(), time: usbTime(j.FS, info.ModTime())}
		f.id = usbID(j.UUID, f)
		if seen[f.id] && !all {
			skipped++
			return nil
		}
		todo, total = append(todo, f), total+f.size
		return nil
	}
	roots := j.picks
	if len(roots) == 0 {
		roots = []string{"."}
	}
	for _, root := range roots {
		if err := fs.WalkDir(src, root, visit); err != nil {
			return err
		}
	}
	target := u.target()
	u.mu.Lock()
	j.files, j.total, j.skipped, j.left, j.bad, j.target, j.began = len(todo), total, skipped, left, bad, target, time.Now()
	u.mu.Unlock()
	if len(todo) == 0 {
		return nil
	}
	if free := u.free(); uint64(total)+usbReserve > free {
		return fmt.Errorf("zu wenig Platz: Nötig sind %s und %s Reserve, frei sind %s. Es wurde nichts kopiert", humanSize(total), humanSize(usbReserve), humanSize(free))
	}
	w, err := os.OpenFile(u.log, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer w.Close()
	row := 0 // unlesbare hintereinander
	for i, f := range todo {
		if ctx.Err() != nil {
			return errStopped
		}
		u.mu.Lock()
		j.current, j.index = f.path, i+1
		start, gone := j.done, j.gone
		u.mu.Unlock()
		if gone || row >= usbMaxBad {
			return errors.New("der Stick wurde abgezogen oder ist defekt. Steck ihn wieder ein, dann geht es weiter")
		}
		isNew, err := u.copyFile(ctx, j, src, target, f)
		var re readErr
		switch {
		case err == nil:
			row = 0
			fmt.Fprintln(w, f.id)
		case ctx.Err() != nil:
			return errStopped
		case errors.As(err, &re):
			log.Printf("USB: %s: %v", f.path, err)
			row++
		default:
			return fmt.Errorf("das NAS konnte „%s“ nicht speichern: %w", path.Base(f.path), err)
		}
		u.mu.Lock()
		j.done = start + f.size
		switch {
		case err != nil:
			j.bad = append(j.bad, f.path)
		case isNew:
			j.count++
		default:
			j.skipped++
		}
		u.mu.Unlock()
	}
	return nil
}

// FAT speichert Ortszeit ohne Zone. Fest so gelesen, bleibt die Zeit im Sommer und Winter gleich.
func usbTime(fsType string, t time.Time) time.Time {
	if fsType == "vfat" {
		t = t.UTC()
		return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.Local)
	}
	return t
}

func usbID(uuid string, f usbFile) string {
	h := fnv.New128a()
	fmt.Fprintf(h, "%s\x00%s\x00%d\x00%d", uuid, f.path, f.size, f.time.Unix())
	return fmt.Sprintf("%x", h.Sum(nil))
}

func (u *usbCopier) loadLog() (map[string]bool, error) {
	seen := map[string]bool{}
	f, err := os.Open(u.log)
	if errors.Is(err, fs.ErrNotExist) {
		return seen, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		seen[sc.Text()] = true
	}
	return seen, sc.Err()
}

type readErr struct{ error }

// copyFile überschreibt nie. false heißt: Genau diese Datei liegt schon dort.
func (u *usbCopier) copyFile(ctx context.Context, j *usbJob, src fs.FS, target string, f usbFile) (bool, error) {
	data := u.a.data
	rel := strings.TrimPrefix(f.path, saveNow+"/") // aus der Sicherung zurück: ohne deren Ordner davor
	dir := path.Join(target, path.Dir(rel))
	if err := u.mkdir(dir); err != nil {
		return false, err
	}
	to, ext := path.Join(target, rel), path.Ext(rel)
	for n := 2; ; n++ {
		info, err := data.Lstat(to)
		if errors.Is(err, fs.ErrNotExist) {
			break
		}
		if err != nil {
			return false, err
		}
		if d := info.ModTime().Sub(f.time).Abs(); info.Mode().IsRegular() && info.Size() == f.size && d < 2*time.Second {
			return false, nil
		}
		to = path.Join(target, strings.TrimSuffix(rel, ext)+" ("+strconv.Itoa(n)+")"+ext)
	}
	in, err := src.Open(f.path)
	if err != nil {
		return false, readErr{err}
	}
	defer in.Close()
	data.Remove(usbPart0)
	err = u.a.place(usbPart0, to, meter{in, ctx, u.slow, func(n int64) {
		u.mu.Lock()
		j.done += n
		u.mu.Unlock()
	}}, f.size, f.time)
	return err == nil, err
}

func (u *usbCopier) mkdir(dir string) error {
	cur := ""
	for _, part := range strings.Split(dir, "/") {
		cur = path.Join(cur, part)
		err := u.a.data.Mkdir(cur, 0o775)
		if err == nil {
			u.a.samba.own(u.a.data, cur)
		} else if info, serr := u.a.data.Stat(cur); serr != nil || !info.IsDir() {
			return err
		}
	}
	return nil
}

// usbView ist ein Stick, wie ihn die Seite zeigt.
type usbView struct {
	Key, Phase, Name, Title, Text, Detail, Target string
	Percent                                       int // -1 = noch unbekannt
	Again, CanSkip, Here                          bool
	Pick                                          bool   // einzelne Ordner wählbar
	Move                                          bool   // Verschieben auf eine andere Platte
	Store                                         string // Vorschlag für den Ordner, leer = geht nicht als Speicher
	Save, Saving                                  bool   // Sicherungsplatte, sichert gerade oder zuletzt
}

func (u *usbCopier) views() []usbView {
	u.mu.Lock()
	defer u.mu.Unlock()
	var list []usbView
	for _, j := range u.jobs {
		if !j.hidden {
			list = append(list, j.view(time.Now()))
		}
	}
	return list
}

func (j *usbJob) view(now time.Time) usbView {
	v := usbView{Key: j.Key, Phase: j.phase, Name: j.Name, Percent: -1, Here: !j.gone, CanSkip: j.UUID != "" && !j.gone}
	if j.count > 0 {
		v.Target = j.target
	}
	v.Pick = !j.gone && !j.busy() && j.phase != "fremd"
	if v.Save = j.save && j.phase != "fremd"; v.Save {
		v.CanSkip = false
		if j.saving() {
			return j.saveView(v, now)
		}
	}
	if v.CanSkip && !j.busy() && j.phase != "fertig" && slices.Contains(storeFS, j.FS) {
		v.Store = storeName(j.Name)
	}
	copied := plural(j.count, "Datei", "Dateien") + " kopiert"
	if j.skipped > 0 {
		copied += fmt.Sprintf(", %d schon früher kopiert", j.skipped)
	}
	if j.left > 0 {
		copied += fmt.Sprintf(", %d versteckte ausgelassen", j.left)
	}
	pull := ""
	if !j.gone {
		pull = " Du kannst ihn jetzt abziehen."
	}
	switch j.phase {
	case "bereit":
		v.Title, v.Text = "„"+j.Name+"“ steckt", "Soll alles nach „Import“ kopiert werden?"
		if v.Store != "" {
			v.Text = humanSize(j.Size) + ". Auf das NAS kopieren oder als externen Speicher verwenden?"
		}
	case "wartet":
		v.Title, v.Text = "„"+j.Name+"“ wartet", "Ist dran, sobald der andere Stick fertig ist."
	case "laeuft":
		v.Title, v.Text = "Kopiere von „"+j.Name+"“", "Der Stick wird durchgesehen …"
		if j.index > 0 {
			v.Percent, v.Text = progress(now, j.began, j.index, j.files, j.done, j.total)
			v.Detail = path.Base(j.current)
		}
	case "fertig":
		v.Title, v.Text = "Fertig mit „"+j.Name+"“", copied+"."+pull
		if len(j.picks) > 0 {
			v.Title = "Fertig mit der Auswahl von „" + j.Name + "“"
		}
		if j.count == 0 {
			v.Title, v.Text = "Nichts Neues auf „"+j.Name+"“", copied+"."+pull
			if j.skipped == 0 {
				v.Text = "Es sind keine Dateien darauf." + pull
				if len(j.picks) > 0 {
					v.Text = "In der Auswahl sind keine Dateien." + pull
				}
			}
		}
		v.Again = j.skipped > 0 && !j.gone
	case "gestoppt":
		v.Title, v.Text = "Angehalten: „"+j.Name+"“", copied+"."+pull
	case "fehler":
		v.Title, v.Text = "Nicht alles von „"+j.Name+"“ kopiert", copied+". Problem: "+j.text+"."
	case "fremd":
		v.Title, v.Text = "„"+j.Name+"“ kann das NAS nicht lesen", "Der Stick ist leer, verschlüsselt oder ungewöhnlich formatiert. Gut lesbar sind FAT32, exFAT und NTFS."
	}
	return v
}

// progress beschreibt den Stand einer laufenden Kopie.
func progress(now, began time.Time, index, files int, done, total int64) (percent int, text string) {
	text = fmt.Sprintf("Datei %d von %d, %s von %s", index, files, humanSize(done), humanSize(total))
	if sec := now.Sub(began).Seconds(); sec > 5 && done > 0 {
		text += ", " + remaining(sec*float64(total-done)/float64(done))
	}
	return min(int(100*float64(done)/float64(max(total, 1))), 99), text
}

func remaining(sec float64) string {
	switch {
	case sec < 60:
		return "weniger als 1 Min."
	case sec < 90*60:
		return fmt.Sprintf("noch etwa %.0f Min.", sec/60)
	}
	return fmt.Sprintf("noch etwa %.0f Std.", sec/3600)
}

// usbState liefert nur die Karte, usb.js holt sie alle paar Sekunden.
func (a *app) usbState(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	a.pages["system"].ExecuteTemplate(w, "usb", a.cards())
}

// here ist die Seite, von der das Formular kam.
func here(r *http.Request) url.URL {
	if from, err := url.Parse(r.Referer()); err == nil {
		if from.Path == "/dateien" {
			return findURL(cleanPath(from.Query().Get("pfad")), from.Query().Get("suche"))
		}
		if slices.Contains([]string{"/zentrale", "/freigaben", "/system", "/papierkorb"}, from.Path) {
			return url.URL{Path: from.Path}
		}
	}
	return folderURL(".")
}

func (a *app) usbAction(w http.ResponseWriter, r *http.Request) {
	to := here(r)
	key, do := r.PostFormValue("stick"), r.PostFormValue("aktion")
	var err error
	if strings.HasPrefix(key, moveKey) {
		err = a.mover.action(key, do)
	} else {
		err = a.usb.action(key, do, r.PostForm["pfad"]...)
	}
	if err != nil {
		if do == "auswahl" {
			to = url.URL{Path: "/usb/auswahl", RawQuery: url.Values{"stick": {key}, "pfad": {r.PostFormValue("von")}}.Encode()}
		}
		back(w, r, to, "", err)
		return
	}
	http.Redirect(w, r, to.String(), http.StatusSeeOther)
}

// usbPick ist die Seite, auf der man einzelne Ordner und Dateien eines Geräts ankreuzt.
type usbPick struct {
	Key, Device, Path, Name, Target string
	Crumbs                          []crumb
	Entries                         []entry
	Cut                             bool // es gibt mehr als usbShow Einträge
}

func (a *app) usbPickPage(w http.ResponseWriter, r *http.Request) {
	p, err := a.usb.browse(r.URL.Query().Get("stick"), cleanPath(r.URL.Query().Get("pfad")))
	if err != nil {
		back(w, r, folderURL("."), "", err)
		return
	}
	a.render(w, r, "auswahl", "Ordner auswählen", p)
}

// browse hängt das Gerät kurz ein und liest genau einen Ordner.
func (u *usbCopier) browse(key, dir string) (usbPick, error) {
	d, err := u.take(key)
	if err != nil {
		return usbPick{}, err
	}
	if _, ok := usbFS[d.FS]; !ok {
		return usbPick{}, errors.New("diesen Stick kann das NAS nicht lesen")
	}
	if !u.work.TryLock() {
		return usbPick{}, errors.New("gerade wird von einem anderen Gerät kopiert, danach kannst du auswählen")
	}
	defer u.work.Unlock()
	src, leave, err := u.mount(d)
	if err != nil {
		log.Printf("USB: %v", err)
		return usbPick{}, errors.New("der Stick lässt sich nicht lesen")
	}
	defer leave()
	all, err := fs.ReadDir(src, dir)
	if err != nil {
		log.Printf("USB: %v", err)
		return usbPick{}, errors.New("dieser Ordner lässt sich nicht lesen")
	}
	p := usbPick{Key: key, Device: d.Name, Path: dir, Target: u.target()}
	if p.Name, p.Crumbs = crumbs(dir); dir == "." {
		p.Name = d.Name
	}
	var list []found
	for _, e := range all {
		if take, _ := usbTake(e); take {
			list = append(list, found{DirEntry: e, path: path.Join(dir, e.Name())})
		}
	}
	if list = sortFound(list, "name"); len(list) > usbShow {
		list, p.Cut = list[:usbShow], true
	}
	for _, f := range list {
		en := entry{Name: f.Name(), Path: f.path, Dir: f.IsDir()}
		if !en.Dir {
			_, en.Icon = fileKind(en.Name)
			if info, err := f.Info(); err == nil {
				en.Size = info.Size()
			}
		}
		p.Entries = append(p.Entries, en)
	}
	return p, nil
}

func (u *usbCopier) target() string { return path.Join(importDir, u.now().Format("2006-01-02")) }

func (u *usbCopier) action(key, do string, picks ...string) error {
	if u.a.demo && do == "demo" {
		return u.demoPlug()
	}
	if u.a.demo && do == "demo-platte" {
		return u.demoDisk()
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	j := u.find(key)
	if j == nil {
		return errors.New("dieser Stick steckt nicht mehr")
	}
	switch do {
	case "kopieren", "alles", "auswahl", "sichern", "sicherung":
		if do == "sichern" || do == "sicherung" {
			picks = nil
		} else if do != "auswahl" {
			picks = j.picks // „Weiter kopieren“ bleibt bei der Auswahl
		} else if len(picks) == 0 {
			return errors.New("kreuze zuerst an, was kopiert werden soll")
		} else if slices.ContainsFunc(picks, func(p string) bool { return p == "." || !fs.ValidPath(p) }) {
			return errors.New("diese Auswahl gibt es nicht")
		}
		if j.busy() {
			return nil // Doppelklick
		}
		if j.gone {
			return errors.New("der Stick steckt nicht mehr, steck ihn wieder ein")
		}
		if j.phase == "fremd" {
			return errors.New("diesen Stick kann das NAS nicht lesen")
		}
		if do == "sicherung" && !j.save {
			if j.UUID == "" || !slices.Contains(storeFS, j.FS) {
				return errors.New("diese Platte geht nicht für die Sicherung, dafür braucht sie exFAT, NTFS, FAT32 oder ext4")
			}
			if err := u.a.dev.change(func(s *settings) {
				s.Backups = append(slices.Clone(s.Backups), backupDisk{UUID: j.UUID, Name: j.Name, Since: u.now()})
			}); err != nil {
				return err
			}
			j.save = true
		}
		if do == "sichern" && !j.save {
			return errors.New("diese Platte ist nicht für die Sicherung eingerichtet")
		}
		u.start(j, do == "alles" || (j.save && len(picks) > 0), picks)
	case "stopp":
		if j.cancel != nil {
			j.cancel()
		}
	case "schliessen":
		if !j.busy() {
			j.hidden = true
		}
	case "nie":
		if j.UUID == "" {
			return errors.New("dieser Stick hat keine Kennung, das NAS kann ihn sich nicht merken")
		}
		if err := u.a.dev.change(func(s *settings) {
			s.USBSkip = append(slices.Clone(s.USBSkip), usbSkip{j.UUID, j.Name})
		}); err != nil {
			return err
		}
		if j.cancel != nil {
			j.cancel()
		}
		j.hidden = true
	default:
		return errors.New("unbekannte Aktion")
	}
	return nil
}

func (a *app) usbSettings(w http.ResponseWriter, r *http.Request) {
	msg := "Einstellungen gespeichert."
	err := a.dev.change(func(s *settings) {
		if id := r.PostFormValue("wieder"); id != "" {
			s.USBSkip = slices.DeleteFunc(slices.Clone(s.USBSkip), func(x usbSkip) bool { return x.UUID == id })
			msg = "Beim nächsten Einstecken wird das Gerät wieder beachtet."
			return
		}
		s.USBOff = r.PostFormValue("auto") != "ja"
	})
	back(w, r, url.URL{Path: "/system"}, msg, err)
}

// demoPlug tut so, als würde ein Stick eingesteckt. Kopiert werden erfundene Dateien.
func (u *usbCopier) demoPlug() error {
	dir := filepath.Join(filepath.Dir(u.log), "beispiel-stick")
	at := time.Date(2026, 12, 24, 18, 0, 0, 0, time.Local)
	for i := range 12 {
		p := filepath.Join(dir, "DCIM", fmt.Sprintf("Weihnachten-%02d.mp4", i+1))
		if _, err := os.Stat(p); err == nil {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, make([]byte, 2<<20), 0o644); err != nil {
			return err
		}
		os.Chtimes(p, at, at.Add(time.Duration(i)*time.Minute))
	}
	dev := usbDev{Key: "demo#" + strconv.FormatInt(time.Now().UnixNano(), 10), Name: "KAMERA", UUID: "DEMO-0001", FS: "exfat"}
	u.list = func() ([]usbDev, error) { return []usbDev{dev}, nil }
	u.mount = func(usbDev) (fs.FS, func(), error) { return os.DirFS(dir), func() {}, nil }
	u.free = func() uint64 { return 1 << 40 }
	u.slow = 120 * time.Millisecond
	u.scan(true)
	return nil
}

// demoDisk tut so, als würde eine große USB-Platte eingesteckt.
func (u *usbCopier) demoDisk() error {
	const id = "DEMO-0002"
	dir := u.a.stores.demoDir
	if _, err := os.Stat(dir); err != nil && !slices.ContainsFunc(u.a.stores.list(), func(s store) bool { return s.UUID == id && u.a.stores.online(s.Name) }) {
		for _, f := range []string{"Sommerfest.mp4", "Zeltlager.mkv", "Serien/Folge 1.mkv", "Serien/Folge 2.mkv"} {
			p := filepath.Join(dir, filepath.FromSlash(f))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(p, make([]byte, 3<<20), 0o644); err != nil {
				return err
			}
		}
	}
	dev := usbDev{Key: "demo#" + strconv.FormatInt(time.Now().UnixNano(), 10), Name: "FILME", UUID: id, FS: "ext4", Size: 2000e9}
	u.list = func() ([]usbDev, error) { return []usbDev{dev}, nil }
	u.mount = func(usbDev) (fs.FS, func(), error) { return os.DirFS(dir), func() {}, nil }
	u.open = func(usbDev) (bigRoot, func() error, error) {
		r, err := openRoot(dir)
		return r, r.Close, err
	}
	u.room = func() uint64 { return 1 << 40 }
	u.slow = 5 * time.Millisecond
	u.scan(true)
	return nil
}
