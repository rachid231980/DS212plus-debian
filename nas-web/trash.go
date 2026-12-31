// Ordner anlegen, umbenennen und löschen. Gelöschtes kommt zuerst in den Papierkorb.
package main

import (
	"errors"
	"io/fs"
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

// Aufbau: .papierkorb/<Zeit>/herkunft (alter Ordner) und .papierkorb/<Zeit>/inhalt/<Name>.
// Der Ordner liegt neben den Freigaben und ist im Netzwerk nicht sichtbar. Externe Platten haben je einen eigenen.
const trashDir = ".papierkorb"

var trashRe = regexp.MustCompile(`^[0-9]{10,20}$`)

func folderURL(dir string) url.URL {
	return url.URL{Path: "/dateien", RawQuery: url.Values{"pfad": {dir}}.Encode()}
}

// item prüft, dass es um eine sichtbare Datei oder einen Ordner geht, der keine Freigabe ist.
func (a *app) item(p string) (picked, error) {
	p = cleanPath(p)
	info, err := a.data.Lstat(p)
	if p == "." || hidden(p) || err != nil || !(info.IsDir() || info.Mode().IsRegular()) {
		return picked{}, errors.New("nicht gefunden")
	}
	if _, ok := a.stores.find(p); ok {
		return picked{}, errors.New("dieser Ordner ist eine externe Platte, entferne sie sicher oder verwende sie nicht mehr als Speicher")
	}
	if _, err := a.volume(p); err != nil {
		return picked{}, err
	}
	if a.samba.isShare(p) {
		return picked{}, errors.New("dieser Ordner ist im Netzwerk freigegeben, nimm zuerst unter „Freigaben“ allen den Zugriff")
	}
	return picked{p, info.IsDir()}, nil
}

func (a *app) free(p string) error {
	if a.stores.has(p) {
		return errors.New(path.Base(p) + " gibt es hier schon, als externe Platte")
	}
	if _, err := a.volume(p); err != nil {
		return err
	}
	if _, err := a.data.Lstat(p); err == nil {
		return errors.New(path.Base(p) + " gibt es hier schon")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (a *app) folderAdd(w http.ResponseWriter, r *http.Request) {
	dir, name := cleanPath(r.PostFormValue("pfad")), strings.TrimSpace(r.PostFormValue("name"))
	err := validName(name)
	if err == nil && hidden(dir) {
		err = errors.New("nicht gefunden")
	}
	if err == nil {
		full := path.Join(dir, name)
		if err = a.free(full); err == nil {
			if err = a.data.Mkdir(full, 0o775); err == nil {
				a.samba.own(a.data, full)
				a.mon.note("Ordner „" + name + "“ angelegt")
			}
		}
	}
	back(w, r, folderURL(dir), "Ordner „"+name+"“ angelegt.", err)
}

func (a *app) rename(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PostFormValue("name"))
	old, err := a.item(r.PostFormValue("pfad"))
	dir := path.Dir(cleanPath(r.PostFormValue("pfad")))
	if err == nil {
		err = validName(name)
	}
	if err == nil {
		a.moveMu.Lock()
		if err = a.shift(old.path, path.Join(dir, name)); err == nil && old.dir {
			err = a.follow(old.path, path.Join(dir, name))
		}
		a.moveMu.Unlock()
	}
	back(w, r, listURL(r, dir), "Umbenannt in „"+name+"“.", err)
}

func (a *app) remove(w http.ResponseWriter, r *http.Request) {
	items, bad := a.chosen(r)
	to := listURL(r, path.Dir(cleanPath(r.PostFormValue("pfad"))))
	boxes := map[string]string{} // je Ordner ein Eintrag im Papierkorb
	var ids []string
	var done []picked
	var late error
	for _, it := range items {
		from := path.Dir(it.path)
		id, ok := boxes[from]
		if !ok {
			id = a.trashID(time.Now())
		}
		if err := a.toTrash(it.path, from, path.Base(it.path), id); err != nil {
			bad.add(it.path, err)
			continue
		}
		if done = append(done, it); !ok {
			boxes[from], ids = id, append(ids, id)
		}
		if it.dir {
			late = errors.Join(late, a.tvMove(it.path, ""))
		}
	}
	if len(done) == 0 {
		back(w, r, to, "", bad.err("Nicht gelöscht"))
		return
	}
	a.mon.note(describe(done) + " in den Papierkorb gelegt")
	q := to.Query()
	q.Set("rueckgaengig", strings.Join(ids, ","))
	to.RawQuery = q.Encode()
	back(w, r, to, describe(done)+lie(len(done))+"im Papierkorb."+bad.text("Nicht gelöscht"), late)
}

// toTrash verschiebt p in den Papierkorb und merkt sich, aus welchem Ordner und unter welchem Namen es kam.
// Zusammen Gelöschtes aus einem Ordner bekommt dieselbe id.
func (a *app) toTrash(p, from, name, id string) error {
	vol, err := a.volume(p)
	if err != nil {
		return err
	}
	from = cleanPath(strings.TrimPrefix(from, vol)) // so stimmt er auch, wenn die Platte einmal anders heißt
	box := path.Join(trashOf(vol), id)
	if err := a.data.MkdirAll(path.Join(box, "inhalt"), 0o700); err != nil {
		return err
	}
	err = a.data.WriteFile(path.Join(box, "herkunft"), []byte(from), 0o600)
	if err == nil {
		err = a.data.Rename(p, path.Join(box, "inhalt", name))
	}
	if err != nil {
		a.dropBox(box)
	}
	return err
}

// dropBox räumt nur eine leere Hülle weg, nie Inhalt.
func (a *app) dropBox(box string) {
	if a.data.Remove(path.Join(box, "inhalt")) == nil {
		a.data.Remove(path.Join(box, "herkunft"))
		a.data.Remove(box)
	}
}

func trashOf(vol string) string {
	if vol == "" {
		return trashDir
	}
	return path.Join(vol, extTrash)
}

// trashes sind alle Papierkörbe, die gerade erreichbar sind: vol ist leer oder eine externe Platte.
func (a *app) trashes() []string { return append([]string{""}, a.stores.onlineNames()...) }

type trashItem struct {
	ID, Name, From, Date string
	Dir                  bool
	Names                []string // alles, was zusammen gelöscht wurde
	vol                  string
}

func (a *app) trashItem(id string) (trashItem, error) {
	missing := errors.New("nicht im Papierkorb gefunden")
	if !trashRe.MatchString(id) {
		return trashItem{}, missing
	}
	n, _ := strconv.ParseInt(id, 10, 64)
	for _, vol := range a.trashes() {
		box := path.Join(trashOf(vol), id)
		from, err := a.data.ReadFile(path.Join(box, "herkunft"))
		list, err2 := fs.ReadDir(a.data.FS(), path.Join(box, "inhalt"))
		if err == nil && err2 == nil && len(list) > 0 {
			var names []string
			for _, e := range list {
				names = append(names, e.Name())
			}
			slices.SortFunc(names, func(x, y string) int { return natural(fold(x), fold(y)) })
			return trashItem{ID: id, Name: names[0], Names: names, From: path.Join(vol, cleanPath(string(from))), Dir: len(list) == 1 && list[0].IsDir(),
				Date: time.Unix(0, n).Format("02.01.2006 15:04"), vol: vol}, nil
		}
	}
	return trashItem{}, missing
}

// More: so viele wurden außer dem ersten noch zusammen gelöscht.
func (it trashItem) More() int { return len(it.Names) - 1 }

// restore nimmt einen oder mehrere Einträge, mit name nur eine Datei daraus.
func (a *app) restore(w http.ResponseWriter, r *http.Request) {
	a.trashMu.Lock()
	defer a.trashMu.Unlock()
	only := r.PostFormValue("name")
	var bad misses
	var done []picked
	to := folderURL(".")
	for id := range strings.SplitSeq(r.PostFormValue("id"), ",") {
		it, err := a.trashItem(id)
		if err != nil {
			bad.add("Eintrag", err)
			continue
		}
		// Gibt es den alten Ordner nicht mehr, kommt es nach ganz oben, auf derselben Platte.
		dir := it.From
		if info, err := a.data.Stat(dir); err != nil || !info.IsDir() {
			dir = path.Clean(it.vol)
		}
		to = folderURL(dir)
		box := path.Join(trashOf(it.vol), it.ID)
		for _, name := range it.Names {
			if only != "" && name != only {
				continue
			}
			from := path.Join(box, "inhalt", name)
			info, err := a.data.Lstat(from)
			if err == nil {
				a.moveMu.Lock()
				err = a.shift(from, path.Join(dir, name))
				a.moveMu.Unlock()
			}
			if err != nil {
				bad.add(name, err)
				continue
			}
			done = append(done, picked{path.Join(dir, name), info.IsDir()})
		}
		a.dropBox(box)
	}
	if only != "" || len(done) == 0 {
		to = url.URL{Path: "/papierkorb"}
	} else if r.PostFormValue("hier") != "" {
		to = here(r)
	}
	if len(done) == 0 {
		back(w, r, to, "", bad.err("Nicht wiederhergestellt"))
		return
	}
	a.mon.note(describe(done) + " wiederhergestellt")
	is := " ist"
	if len(done) > 1 {
		is = " sind"
	}
	back(w, r, to, describe(done)+is+" wieder da."+bad.text("Nicht wiederhergestellt"), nil)
}

// emptyTrash löscht endgültig.
func (a *app) emptyTrash(w http.ResponseWriter, r *http.Request) {
	err := errors.New("bitte zuerst bestätigen")
	if r.PostFormValue("sicher") == "ja" {
		a.trashMu.Lock()
		defer a.trashMu.Unlock()
		err = nil
		for _, vol := range a.trashes() {
			if e := a.data.RemoveAll(trashOf(vol)); !errors.Is(e, os.ErrNotExist) {
				err = errors.Join(err, e)
			}
		}
		if err == nil {
			a.mon.note("Papierkorb geleert")
		}
	}
	back(w, r, url.URL{Path: "/papierkorb"}, "Der Papierkorb ist leer.", err)
}
