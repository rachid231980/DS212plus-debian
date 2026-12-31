// Im Netzlaufwerk Gelöschtes einsammeln und Altes aus dem Papierkorb entfernen.
package main

import (
	"errors"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Samba legt Gelöschtes in <Freigabe>/.papierkorb/<alter Weg> ab. Im Netzwerk ist der Ordner unsichtbar.
const recycleConf = "   veto files = /" + trashDir + "/" + extTrash + "/" + uploadDir + "/lost+found/\n" +
	"   hide files = /@eaDir/#recycle/$RECYCLE.BIN/System Volume Information/\n" +
	"   vfs objects = recycle\n" +
	"   recycle:repository = " + trashDir + "\n" +
	"   recycle:keeptree = yes\n" +
	"   recycle:versions = yes\n" +
	"   recycle:directory_mode = 0700\n" +
	"   recycle:exclude = *.tmp, ~$*, ._*, .DS_Store, Thumbs.db\n"

var (
	copyRe    = regexp.MustCompile(`^Copy #\d+ of (.+)$`) // so benennt Samba gleiche Namen
	trashDays = []int{0, 7, 30, 90}                       // 0 = nie
	// Ältere Zeiten stammen von einer falsch gehenden Uhr, darauf ist kein Verlass.
	clockValid = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
)

func (a *app) collect() {
	a.trashMu.Lock()
	defer a.trashMu.Unlock()
	for _, folder := range a.places() {
		bin := path.Join(folder, trashDir)
		if info, err := a.data.Lstat(bin); err == nil && info.IsDir() {
			a.sweep(bin, folder)
		}
	}
}

// sweep holt jede Datei einzeln. Wurde ihr ganzer Ordner gelöscht, bleibt er als ein Eintrag zusammen.
func (a *app) sweep(bin, orig string) {
	list, _ := fs.ReadDir(a.data.FS(), bin)
	for _, e := range list {
		from, name := path.Join(bin, e.Name()), e.Name()
		if e.IsDir() {
			if info, err := a.data.Lstat(path.Join(orig, name)); err == nil && info.IsDir() {
				a.sweep(from, path.Join(orig, name))
				a.data.Remove(from) // klappt nur, wenn er leer ist
				continue
			}
		} else if !e.Type().IsRegular() {
			continue
		} else if m := copyRe.FindStringSubmatch(name); m != nil {
			name = m[1]
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		// Zeit des Löschens. Unglaubwürdig alte Zeiten zählen ab jetzt, damit nichts sofort verschwindet.
		at := changed(info)
		if age := time.Since(at); age < 0 || age > 7*24*time.Hour {
			at = time.Now()
		}
		if err := a.toTrash(from, orig, name, a.trashID(at)); err != nil {
			log.Printf("Papierkorb %s: %v", from, err)
		}
	}
}

// trashID ist die Zeit in Nanosekunden, bei Gleichstand die nächste freie.
func (a *app) trashID(at time.Time) string {
	for n := at.UnixNano(); ; n++ {
		id := strconv.FormatInt(n, 10)
		if !slices.ContainsFunc(a.trashes(), func(vol string) bool { return present(a.data, path.Join(trashOf(vol), id)) }) {
			return id
		}
	}
}

// purge löscht endgültig, was länger als days Tage im Papierkorb liegt.
func (a *app) purge(days int, now time.Time) int {
	if days <= 0 {
		return 0
	}
	a.trashMu.Lock()
	defer a.trashMu.Unlock()
	gone := 0
	for _, vol := range a.trashes() {
		list, _ := fs.ReadDir(a.data.FS(), trashOf(vol))
		for _, e := range list {
			n, err := strconv.ParseInt(e.Name(), 10, 64)
			at := time.Unix(0, n)
			if err != nil || !trashRe.MatchString(e.Name()) || at.Before(clockValid) || now.Sub(at) < time.Duration(days)*24*time.Hour {
				continue
			}
			if err := a.data.RemoveAll(path.Join(trashOf(vol), e.Name())); err != nil {
				log.Printf("Papierkorb %s: %v", e.Name(), err)
				continue
			}
			gone++
		}
	}
	if gone > 0 {
		a.mon.note(strconv.Itoa(gone) + " alte Einträge aus dem Papierkorb gelöscht")
	}
	return gone
}

func present(root bigRoot, p string) bool {
	_, err := root.Lstat(p)
	return err == nil
}

// tidy läuft einmal am Tag.
func (a *app) tidy() {
	for ; ; time.Sleep(24 * time.Hour) {
		a.collect()
		a.purge(a.dev.get().TrashDays, time.Now())
	}
}

func (a *app) trashKeep(w http.ResponseWriter, r *http.Request) {
	days, err := strconv.Atoi(r.PostFormValue("tage"))
	if err != nil || !slices.Contains(trashDays, days) {
		err = errors.New("unbekannte Frist")
	} else {
		err = a.dev.change(func(s *settings) { s.TrashDays = days })
	}
	back(w, r, url.URL{Path: "/papierkorb"}, "Frist gespeichert.", err)
}

type trashPage struct {
	Items      []trashItem
	Total, Old int // Old = nicht mehr angezeigte
	Days       int
	Times      []int
}

const trashShown = 200

func (a *app) trash(w http.ResponseWriter, r *http.Request) {
	a.collect()
	p := trashPage{Days: a.dev.get().TrashDays, Times: trashDays}
	var list []os.DirEntry
	for _, vol := range a.trashes() {
		some, _ := fs.ReadDir(a.data.FS(), trashOf(vol))
		list = append(list, some...)
	}
	list = slices.DeleteFunc(list, func(e os.DirEntry) bool { return !trashRe.MatchString(e.Name()) })
	slices.SortFunc(list, func(x, y os.DirEntry) int { return strings.Compare(y.Name(), x.Name()) }) // neueste zuerst
	for _, e := range list[:min(trashShown, len(list))] {
		if it, err := a.trashItem(e.Name()); err == nil {
			p.Items = append(p.Items, it)
		}
	}
	p.Old = max(0, len(list)-trashShown)
	p.Total = len(p.Items) + p.Old
	a.render(w, r, "trash", "Papierkorb", p)
}
