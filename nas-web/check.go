// Einmal im Monat nachts: Sind beide Hälften des Spiegels gleich, und ist jede Datei noch so wie gespeichert?
// Zu jeder Datei wird eine Prüfsumme gemerkt. Ändert sich der Inhalt, ohne dass jemand gespeichert hat, ist sie beschädigt.
package main

import (
	"bufio"
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	checkFrom, checkTo = 1, 5                // Uhr
	checkGap           = 20 * 24 * time.Hour // so weit liegen zwei Durchläufe mindestens auseinander
	checkSave          = 10 * time.Minute    // so viel geht bei einem Stromausfall höchstens verloren
	mirrorBusy         = "laeuft"
)

type checkState struct {
	Month  string    `json:"monat"`   // zuletzt angestoßen, etwa 2027-01
	Mirror string    `json:"spiegel"` // laeuft, Zahl der verschiedenen Stellen oder leer
	Last   time.Time `json:"zuletzt"` // letzter ganzer Durchlauf
	Files  int       `json:"dateien"`
	Bad    []string  `json:"beschaedigt"` // Inhalt anders als die Prüfsumme
	Unread []string  `json:"unlesbar"`    // ließ sich nicht lesen, darüber sagt die Prüfsumme nichts
}

type fileSum struct {
	sum      [md5.Size]byte
	size, at int64 // Bytes, Zeit der letzten Änderung
	seen     int64 // zuletzt geprüft, Sekunden
}

type checker struct {
	a      *app
	file   string
	sysDir string
	now    func() time.Time
	slow   time.Duration

	mu          sync.Mutex // schützt alles darunter
	cancel      context.CancelFunc
	began       time.Time
	index, all  int
	done, total int64
	failed      string
}

func (c *checker) load() (map[string]fileSum, error) {
	sums := map[string]fileSum{}
	f, err := os.Open(c.file)
	if errors.Is(err, fs.ErrNotExist) {
		return sums, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		p := strings.SplitN(sc.Text(), " ", 5)
		if len(p) != 5 {
			continue // halbe Zeile
		}
		var s fileSum
		b, err := hex.DecodeString(p[0])
		s.size, _ = strconv.ParseInt(p[1], 10, 64)
		s.at, _ = strconv.ParseInt(p[2], 10, 64)
		s.seen, _ = strconv.ParseInt(p[3], 10, 64)
		name, nerr := strconv.Unquote(p[4])
		if err == nil && nerr == nil && copy(s.sum[:], b) == md5.Size {
			sums[name] = s
		}
	}
	return sums, sc.Err()
}

func (c *checker) store(sums map[string]fileSum) error {
	tmp := c.file + ".neu"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	for p, s := range sums {
		fmt.Fprintf(w, "%x %d %d %d %s\n", s.sum, s.size, s.at, s.seen, strconv.Quote(p))
	}
	err = errors.Join(w.Flush(), f.Sync())
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(tmp, c.file)
}

func (c *checker) running() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cancel != nil
}

// start prüft alles, was zuletzt vor since geprüft wurde. until leer heißt: ohne Pause bis zum Ende.
func (c *checker) start(since, until time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.cancel, c.failed = cancel, ""
	c.index, c.all, c.done, c.total = 0, 0, 0, 0
	go func() {
		err := c.run(ctx, since, until)
		cancel()
		c.mu.Lock()
		if c.cancel = nil; err != nil && !errors.Is(err, errStopped) {
			log.Printf("Prüfung: %v", err)
			c.failed = plain(err).Error()
		}
		c.mu.Unlock()
	}()
}

func (c *checker) stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cancel != nil {
		c.cancel()
	}
}

func (c *checker) run(ctx context.Context, since, until time.Time) error {
	sums, err := c.load()
	if err != nil {
		return err
	}
	last := c.a.dev.get().Check
	unread := map[string]bool{}
	for _, p := range last.Unread {
		unread[p] = true
	}
	there := map[string]bool{}
	var todo []saveItem
	var total int64
	closed, blind, err := c.a.internal(ctx, nil, func(f saveItem) {
		there[f.path] = true
		if s, ok := sums[f.path]; !ok || s.size != f.size || s.at != f.at.UnixNano() || s.seen <= since.Unix() || unread[f.path] {
			todo, total = append(todo, f), total+f.size
		}
	}, func(string) {})
	if err != nil {
		return err
	}
	if !blind {
		for p := range sums {
			if !there[p] {
				delete(sums, p)
			}
		}
	}
	slices.SortStableFunc(todo, func(x, y saveItem) int { return int(sums[x.path].seen/86400 - sums[y.path].seen/86400) }) // Ältestes zuerst
	for p := range unread {
		if !there[p] {
			delete(unread, p)
		}
	}
	for _, p := range closed {
		unread[p] = true
	}
	bad := map[string]bool{}
	// Frühere Befunde gelten, bis die Datei ersetzt, gelöscht oder abgehakt ist.
	for _, p := range last.Bad {
		if _, ok := sums[p]; ok && there[p] {
			bad[p] = true
		}
	}
	c.mu.Lock()
	c.began, c.all, c.total = time.Now(), len(todo), total
	c.mu.Unlock()
	report := func(done bool) error {
		if err := c.store(sums); err != nil {
			return err
		}
		return c.a.dev.change(func(s *settings) {
			if s.Check.Bad, s.Check.Unread = sortedKeys(bad), sortedKeys(unread); done {
				s.Check.Last, s.Check.Files = c.now(), len(there)
			}
		})
	}
	saved := time.Now()
	for i, f := range todo {
		if ctx.Err() != nil || (!until.IsZero() && c.now().After(until)) {
			return errors.Join(report(false), errStopped)
		}
		c.mu.Lock()
		c.index = i + 1
		start := c.done
		c.mu.Unlock()
		sum, at, err := c.hash(ctx, f.path)
		old, known := sums[f.path]
		known = known && old.size == f.size && old.at == f.at.UnixNano()
		if err == nil && known && sum != old.sum && at.Equal(f.at) {
			sum, at, err = c.hash(ctx, f.path) // ein zweites Mal von der Platte: Lag es nur an der Übertragung?
		}
		switch {
		case ctx.Err() != nil:
			return errors.Join(report(false), errStopped)
		case errors.Is(err, fs.ErrNotExist) || (err == nil && !at.Equal(f.at)):
			// gerade gelöscht oder geändert, beim nächsten Mal wieder
		case err != nil:
			log.Printf("Prüfung %s: %v", f.path, err)
			unread[f.path] = true
		case known && sum != old.sum:
			log.Printf("Prüfung %s: Inhalt hat sich von selbst geändert", f.path)
			bad[f.path] = true
			delete(unread, f.path)
			old.seen = c.now().Unix()
			sums[f.path] = old // die richtige Prüfsumme bleibt
		default:
			delete(bad, f.path)
			delete(unread, f.path)
			sums[f.path] = fileSum{sum, f.size, f.at.UnixNano(), c.now().Unix()}
		}
		c.mu.Lock()
		c.done = start + f.size
		c.mu.Unlock()
		if time.Since(saved) > checkSave {
			if err := report(false); err != nil {
				return err
			}
			saved = time.Now()
		}
	}
	if err := report(true); err != nil {
		return err
	}
	text := plural(len(there), "Datei", "Dateien") + " geprüft"
	if len(bad) > 0 {
		text += ", " + plural(len(bad), "ist", "sind") + " beschädigt"
	}
	if len(unread) > 0 {
		text += ", " + plural(len(unread), "ließ", "ließen") + " sich nicht lesen"
	}
	if len(bad)+len(unread) == 0 {
		text += ", alles in Ordnung"
	}
	c.a.mon.note(text)
	return nil
}

func (c *checker) hash(ctx context.Context, p string) (sum [md5.Size]byte, at time.Time, err error) {
	f, err := c.a.data.Open(p)
	if err != nil {
		return sum, at, err
	}
	defer f.Close()
	dropCache(f) // von der Platte lesen, nicht aus dem Arbeitsspeicher
	h := md5.New()
	_, err = io.CopyBuffer(h, meter{f, ctx, c.slow, func(n int64) {
		c.mu.Lock()
		c.done += n
		c.mu.Unlock()
	}}, make([]byte, 256<<10))
	if err != nil {
		return sum, at, err
	}
	info, err := f.Stat()
	if err != nil {
		return sum, at, err
	}
	dropCache(f) // der Speicher gehört denen, die gerade arbeiten
	return [md5.Size]byte(h.Sum(nil)), info.ModTime(), nil
}

// watch läuft nachts, zuerst der Spiegel, danach die Dateien. Reicht eine Nacht nicht, geht es in der nächsten weiter.
func (c *checker) watch() {
	c.tidy()
	for ; ; time.Sleep(10 * time.Minute) {
		c.step(readRaid())
	}
}

// tidy streicht Befunde ohne Prüfsumme. Bis zum 31.12.2026 galt auch als beschädigt, was sich nur nicht öffnen ließ.
func (c *checker) tidy() {
	if len(c.a.dev.get().Check.Bad) == 0 {
		return
	}
	sums, err := c.load()
	if err != nil {
		log.Printf("Prüfung: %v", err)
		return
	}
	c.change(func(s *checkState) {
		s.Bad = slices.DeleteFunc(slices.Clone(s.Bad), func(p string) bool { _, ok := sums[p]; return !ok })
	})
}

func (c *checker) step(raids []raid) {
	now, s := c.now(), c.a.dev.get().Check
	busy := slices.ContainsFunc(raids, func(r raid) bool { return r.Doing != "" })
	if s.Mirror == mirrorBusy && !busy {
		c.mirrorDone()
		return
	}
	if busy || c.running() || now.Hour() < checkFrom || now.Hour() >= checkTo {
		return
	}
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	if s.Month != month.Format("2006-01") {
		whole := len(raids) > 0 && !slices.ContainsFunc(raids, func(r raid) bool { return r.Bad() })
		if whole {
			whole = c.mirrorStart()
		}
		c.change(func(s *checkState) {
			if s.Month, s.Mirror = month.Format("2006-01"), ""; whole {
				s.Mirror = mirrorBusy
			}
		})
		return
	}
	until := time.Date(now.Year(), now.Month(), now.Day(), checkTo, 0, 0, 0, now.Location())
	if s.Last.Before(month) && now.Sub(s.Last) > checkGap {
		c.start(month, until)
	} else if len(s.Unread) > 0 && now.Sub(s.Last) > 12*time.Hour {
		c.start(time.Time{}, until) // nächste Nacht noch einmal, dazu nur, was neu ist
	}
}

func (c *checker) change(f func(*checkState)) {
	if err := c.a.dev.change(func(s *settings) { f(&s.Check) }); err != nil {
		log.Printf("Prüfung: %v", err)
	}
}

func (c *checker) mirrors(name string) []string {
	list, _ := filepath.Glob(filepath.Join(c.sysDir, "md*", "md", name))
	return list
}

func (c *checker) mirrorStart() bool {
	ok := false
	for _, f := range c.mirrors("sync_action") {
		if err := os.WriteFile(f, []byte("check"), 0o644); err != nil {
			log.Printf("Spiegel prüfen: %v", err)
			continue
		}
		ok = true
	}
	return ok
}

func (c *checker) mirrorDone() {
	n := 0
	for _, f := range c.mirrors("mismatch_cnt") {
		b, _ := os.ReadFile(f)
		k, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		n += k
	}
	c.change(func(s *checkState) { s.Mirror = strconv.Itoa(n) })
	if n == 0 {
		c.a.mon.note("Spiegel geprüft, beide Platten sind gleich")
	} else {
		c.a.mon.note(fmt.Sprintf("Spiegel geprüft, %d Stellen sind verschieden", n))
	}
}

func checkProblems(s checkState) (list []string) {
	if len(s.Bad) > 0 {
		list = append(list, plural(len(s.Bad), "Datei ist", "Dateien sind")+" beschädigt: "+few(s.Bad)+". Hol dir die gute Fassung aus der Sicherung, Näheres unter „System“.")
	}
	if len(s.Unread) > 0 {
		list = append(list, plural(len(s.Unread), "Datei lässt", "Dateien lassen")+" sich nicht lesen: "+few(s.Unread)+". Das NAS versucht es nächste Nacht noch einmal. Ersetze oder lösche bis dahin nichts.")
	}
	return list
}

type checkView struct {
	checkState
	Now, Text, Mirrored, Failed string
	Running                     bool
	Percent                     int
}

func (c *checker) view(now time.Time) checkView {
	v := checkView{checkState: c.a.dev.get().Check, Now: "Noch nie", Percent: -1}
	if !v.Last.IsZero() {
		v.Now = "Zuletzt " + ago(v.Last, now)
		v.Text = plural(v.Files, "Datei", "Dateien") + " geprüft. "
	}
	if len(v.Unread) > 0 {
		v.Now = plural(len(v.Unread), "Datei", "Dateien") + " nicht lesbar"
	}
	if len(v.Bad) > 0 {
		v.Now = plural(len(v.Bad), "Datei", "Dateien") + " beschädigt"
	}
	switch v.Mirror {
	case "":
	case mirrorBusy:
		v.Mirrored = "Der Spiegel wird gerade verglichen."
	case "0":
		v.Mirrored = "Beide Hälften des Spiegels sind gleich."
	default:
		v.Mirrored = "Der Spiegel ist an " + v.Mirror + " Stellen verschieden. Ob eine Datei betroffen ist, zeigt die Prüfung der Dateien."
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if v.Running, v.Failed = c.cancel != nil, c.failed; v.Running {
		v.Now, v.Text = "Läuft", "Die Dateien werden gezählt …"
		if c.index > 0 {
			v.Percent, v.Text = progress(now, c.began, c.index, c.all, c.done, c.total)
			v.Now = fmt.Sprintf("Läuft, %d %%", v.Percent)
		}
	}
	return v
}

func (a *app) checkAction(w http.ResponseWriter, r *http.Request) {
	to, msg := url.URL{Path: "/system", Fragment: "pruefung"}, ""
	var err error
	switch r.PostFormValue("aktion") {
	case "pruefen":
		a.checker.start(a.checker.now(), time.Time{})
		msg = "Die Prüfung läuft. Du kannst das NAS dabei normal benutzen, es ist nur etwas langsamer."
	case "stopp":
		a.checker.stop()
		msg = "Prüfung angehalten."
	case "erledigt":
		if a.checker.running() {
			err = errors.New("warte, bis die Prüfung fertig ist, oder halte sie an")
			break
		}
		var sums map[string]fileSum
		if sums, err = a.checker.load(); err == nil {
			for _, p := range a.dev.get().Check.Bad {
				delete(sums, p) // gilt ab jetzt so, wie sie ist
			}
			err = errors.Join(a.checker.store(sums), a.dev.change(func(s *settings) { s.Check.Bad = nil }))
			msg = "Abgehakt."
		}
	default:
		err = errors.New("unbekannte Aktion")
	}
	back(w, r, to, msg, err)
}
