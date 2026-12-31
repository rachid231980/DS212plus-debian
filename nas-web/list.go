// Ordnerinhalt anzeigen: ganz oben Kacheln, in den Ordnern eine Liste mit Spalten, dazu Sortieren und Suchen.
package main

import (
	"cmp"
	"context"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	pageSize = 200
	findMax  = 300
	findTime = 10 * time.Second
)

type entry struct {
	Name, Path string
	Date, Time string
	Dir, Image bool
	Icon, Type string // nur Dateien
	USB, Away  bool   // externe Platte, gerade nicht da
	Shared     string // Benutzer, die den Ordner im Netzwerk sehen
	TV         string // siehe tvState
	Look, Own  look   // sichtbares und selbst gewähltes Aussehen
	Size       int64
	Count      string // nur Kacheln
	In         string // nur Suche: Ordner, in dem der Treffer liegt
}

type crumb struct{ Name, Path string }

type column struct {
	ID, Name, Next string // Next: Sortierung nach dem Antippen
	Active, Desc   bool
}

type listing struct {
	Path, Name     string
	Crumbs         []crumb
	Tiles, Entries []entry
	Info           string // Anzahl oder Ergebnis der Suche
	Cols           []column
	Find, Sort     string
	Prev, Next     int        // Seitenzahl, 0 = keine
	Store          *storeView // externe Platte, wenn dies ihr Ordner ist
}

// Spalten und ihre erste Richtung: Neues und Großes steht nach dem ersten Antippen oben.
var columns = []column{{ID: "name", Name: "Name"}, {ID: "datum", Name: "Geändert", Desc: true}, {ID: "typ", Name: "Typ"}, {ID: "groesse", Name: "Größe", Desc: true}}

// sorting liest die Sortierung aus der Adresse, sonst die zuletzt gewählte. Ein Minus davor heißt absteigend.
func sorting(w http.ResponseWriter, r *http.Request) string {
	valid := func(s string) bool {
		return slices.ContainsFunc(columns, func(c column) bool { return c.ID == strings.TrimPrefix(s, "-") })
	}
	if s := r.URL.Query().Get("sort"); valid(s) {
		http.SetCookie(w, &http.Cookie{Name: "sortierung", Value: s, Path: "/dateien", MaxAge: 365 * 24 * 3600, HttpOnly: true, Secure: r.TLS != nil, SameSite: http.SameSiteStrictMode})
		return s
	}
	if c, err := r.Cookie("sortierung"); err == nil && valid(c.Value) {
		return c.Value
	}
	return "name"
}

func sortColumns(order string) []column {
	list := slices.Clone(columns)
	for i, c := range list {
		list[i].Next = c.ID
		if c.Desc {
			list[i].Next = "-" + c.ID
		}
		if strings.TrimPrefix(order, "-") == c.ID {
			list[i].Active, list[i].Desc = true, order[0] == '-'
			list[i].Next = "-" + c.ID
			if list[i].Desc {
				list[i].Next = c.ID
			}
		}
	}
	return list
}

var foldRunes = strings.NewReplacer("ä", "a", "ö", "o", "ü", "u", "ß", "ss", "é", "e", "è", "e", "ê", "e", "ë", "e", "à", "a", "â", "a", "ç", "c", "ô", "o", "î", "i", "ï", "i", "û", "u", "ù", "u")

// fold macht Namen vergleichbar: ohne Groß- und Kleinschreibung und ohne Akzente, auch in der zerlegten Schreibweise vom Mac.
func fold(s string) string {
	s = foldRunes.Replace(strings.ToLower(s))
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return r
	}, s)
}

// natural vergleicht Zahlen als Zahlen: „Folge 2“ kommt vor „Folge 10“.
func natural(a, b string) int {
	digits := func(s string) int {
		n := 0
		for n < len(s) && s[n] >= '0' && s[n] <= '9' {
			n++
		}
		return n
	}
	for a != "" && b != "" {
		if n, m := digits(a), digits(b); n > 0 && m > 0 {
			x, y := strings.TrimLeft(a[:n], "0"), strings.TrimLeft(b[:m], "0")
			if c := cmp.Or(cmp.Compare(len(x), len(y)), strings.Compare(x, y)); c != 0 {
				return c
			}
			a, b = a[n:], b[m:]
			continue
		}
		if a[0] != b[0] {
			return cmp.Compare(a[0], b[0])
		}
		a, b = a[1:], b[1:]
	}
	return cmp.Compare(len(a), len(b))
}

var fileKinds = []struct{ ext, name, icon string }{
	{"jpg jpeg png gif webp heic bmp tif tiff svg raw nef raf cr2 dng", "Bild", "image"},
	{"mp4 mkv avi mov m4v wmv mpg mpeg webm ts flv", "Video", "film"},
	{"mp3 flac wav m4a aac ogg wma", "Musik", "note"},
	{"pdf", "PDF", "file"},
	{"doc docx odt rtf pages txt md", "Text", "file"},
	{"xls xlsx ods csv numbers", "Tabelle", "file"},
	{"ppt pptx odp key", "Präsentation", "file"},
	{"zip rar 7z tar gz iso", "Archiv", "archive"},
	{"srt sub ass vtt", "Untertitel", "file"},
}

func fileKind(name string) (kind, icon string) {
	ext := strings.TrimPrefix(strings.ToLower(path.Ext(name)), ".")
	if ext == "" || len(ext) > 6 {
		return "Datei", "file"
	}
	for _, k := range fileKinds {
		if slices.Contains(strings.Fields(k.ext), ext) {
			return k.name, k.icon
		}
	}
	return strings.ToUpper(ext) + "-Datei", "file"
}

type found struct {
	fs.DirEntry
	path, key, kind string
	info            fs.FileInfo
}

// Links und Sonderdateien werden nicht angezeigt, versteckte auch nicht.
func shown(e fs.DirEntry) bool { return !unseen(e.Name()) && (e.IsDir() || e.Type().IsRegular()) }

// sortFound stellt Ordner immer nach oben und ordnet Gleiches nach dem Namen.
func sortFound(list []found, order string) []found {
	by, desc := strings.TrimPrefix(order, "-"), order[0] == '-'
	for i := range list {
		f := &list[i]
		f.key = fold(f.Name())
		switch by {
		case "typ":
			if !f.IsDir() {
				f.kind, _ = fileKind(f.Name())
			}
		case "datum", "groesse":
			f.info, _ = f.Info()
		}
	}
	list = slices.DeleteFunc(list, func(f found) bool { return f.info == nil && (by == "datum" || by == "groesse") }) // gerade gelöscht
	slices.SortFunc(list, func(a, b found) int {
		if a.IsDir() != b.IsDir() {
			if a.IsDir() {
				return -1
			}
			return 1
		}
		name := cmp.Or(natural(a.key, b.key), strings.Compare(a.Name(), b.Name()), strings.Compare(a.path, b.path))
		c := 0
		switch by {
		case "name":
			c, name = name, 0
		case "typ":
			c = strings.Compare(a.kind, b.kind)
		case "datum":
			c = a.info.ModTime().Compare(b.info.ModTime())
		case "groesse":
			if !a.IsDir() {
				c = cmp.Compare(a.info.Size(), b.info.Size())
			}
		}
		if desc {
			c = -c
		}
		return cmp.Or(c, name)
	})
	return list
}

// find sucht im Ordner und allen Unterordnern nach Namen, in denen jedes Wort vorkommt.
func (a *app) find(ctx context.Context, dir, term string) (list []found, info string) {
	ctx, cancel := context.WithTimeout(ctx, findTime)
	defer cancel()
	words := strings.Fields(fold(term))
	fs.WalkDir(a.data.FS(), dir, func(p string, e fs.DirEntry, err error) error {
		if ctx.Err() != nil || len(list) == findMax {
			return fs.SkipAll
		}
		if err != nil || p == dir {
			return nil // was nicht lesbar ist, fehlt in den Treffern
		}
		if !shown(e) {
			if e.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		name := fold(e.Name())
		if !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(name, w) }) {
			list = append(list, found{DirEntry: e, path: p})
		}
		return nil
	})
	switch what := " für „" + term + "“"; {
	case len(list) == findMax:
		return list, "Die ersten " + strconv.Itoa(findMax) + " Treffer" + what + ". Such genauer oder in einem Unterordner."
	case ctx.Err() != nil:
		return list, plural(len(list), "Treffer", "Treffer") + what + " nach 10 Sekunden, noch nicht alles durchsucht. Such in einem Unterordner."
	default:
		return list, plural(len(list), "Treffer", "Treffer") + what
	}
}

// thousands setzt Punkte: 12345 wird 12.345.
func thousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "." + s[i:]
	}
	return s
}

func countText(list []found) string {
	dirs := 0
	for _, f := range list {
		if f.IsDir() {
			dirs++
		}
	}
	return amount(dirs, len(list)-dirs, ", ")
}

func amount(dirs, files int, sep string) string {
	part := func(n int, one, many string) string {
		if n == 1 {
			return "1 " + one
		}
		return thousands(n) + " " + many
	}
	switch {
	case dirs == 0:
		return part(files, "Datei", "Dateien")
	case files == 0:
		return part(dirs, "Ordner", "Ordner")
	}
	return part(dirs, "Ordner", "Ordner") + sep + part(files, "Datei", "Dateien")
}

// crumbs nennt den Ordner und den Weg dorthin.
func crumbs(dir string) (name string, way []crumb) {
	if dir == "." {
		return "Alle Dateien", nil
	}
	acc := ""
	for _, part := range strings.Split(path.Dir(dir), "/") {
		if acc = path.Join(acc, part); acc != "." {
			way = append(way, crumb{part, acc})
		}
	}
	return path.Base(dir), way
}

func (a *app) files(w http.ResponseWriter, r *http.Request) {
	dir := cleanPath(r.URL.Query().Get("pfad"))
	var store *storeView
	views := a.stores.views()
	if i := slices.IndexFunc(views, func(v storeView) bool { return v.Name == dir }); i >= 0 {
		if store = &views[i]; store.Away {
			a.render(w, r, "files", dir, listing{Path: dir, Name: dir, Store: store})
			return
		}
	}
	all, err := fs.ReadDir(a.data.FS(), dir)
	if _, verr := a.volume(dir); err != nil || verr != nil || hidden(dir) {
		http.Error(w, "Ordner nicht gefunden", http.StatusNotFound)
		return
	}
	order := sorting(w, r)
	l := listing{Path: dir, Store: store, Sort: order, Find: strings.TrimSpace(r.URL.Query().Get("suche"))}
	l.Name, l.Crumbs = crumbs(dir)
	shares := a.samba.snapshot()
	tv := a.dev.get().TV
	show := func(f found) (entry, bool) {
		info := f.info
		if info == nil {
			if info, err = f.Info(); err != nil {
				return entry{}, false
			}
		}
		en := entry{Name: f.Name(), Path: f.path, Dir: f.IsDir(), Image: imageType(f.Name()) != "",
			Size: info.Size(), Date: info.ModTime().Format("02.01.2006"), Time: info.ModTime().Format("15:04")}
		if !en.Dir {
			en.Type, en.Icon = fileKind(en.Name)
			return en, true
		}
		if !strings.Contains(en.Path, "/") {
			en.Shared = shares.sharedWith(en.Name)
			en.USB = slices.ContainsFunc(views, func(v storeView) bool { return v.Name == en.Name })
		}
		en.TV = tvState(tv, en.Path)
		en.Look, en.Own = a.look(en.Path, shares.Users), a.looks.chosen(en.Path)
		return en, true
	}

	if l.Find != "" {
		list, info := a.find(r.Context(), dir, l.Find)
		l.Info, l.Cols = info, sortColumns(order)
		for _, f := range sortFound(list, order) {
			if en, ok := show(f); ok {
				if in := path.Dir(f.path); in != dir {
					en.In = strings.TrimPrefix(in, dir+"/")
				}
				l.Entries = append(l.Entries, en)
			}
		}
		a.render(w, r, "files", "Suche", l)
		return
	}

	var list []found
	for _, e := range all {
		if shown(e) {
			list = append(list, found{DirEntry: e, path: path.Join(dir, e.Name())})
		}
	}
	if dir == "." {
		order = "name" // Kacheln haben keine Spalten
	} else {
		l.Info, l.Cols = countText(list), sortColumns(order)
	}
	list = sortFound(list, order)
	if dir == "." {
		n := slices.IndexFunc(list, func(f found) bool { return !f.IsDir() })
		if n < 0 {
			n = len(list)
		}
		for _, f := range list[:n] {
			if en, ok := show(f); ok {
				en.Count = a.count(en.Path)
				l.Tiles = append(l.Tiles, en)
			}
		}
		list = list[n:]
		for _, v := range views {
			if v.Away {
				l.Tiles = append(l.Tiles, entry{Name: v.Name, Path: v.Name, Dir: true, USB: true, Away: true, Count: v.Text, Look: a.look(v.Name, shares.Users)})
			}
		}
		slices.SortStableFunc(l.Tiles, func(a, b entry) int { return natural(fold(a.Name), fold(b.Name)) })
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("seite"))
	page = max(1, min(page, (len(list)-1)/pageSize+1))
	if page > 1 {
		l.Prev = page - 1
	}
	if page*pageSize < len(list) {
		l.Next = page + 1
	}
	for _, f := range list[(page-1)*pageSize : min(page*pageSize, len(list))] {
		if en, ok := show(f); ok {
			l.Entries = append(l.Entries, en)
		}
	}
	a.render(w, r, "files", l.Name, l)
}

// Link baut die Adresse einer Ansicht dieses Ordners, page 0 heißt vorne.
func (l listing) Link(sort string, page int) string {
	q := url.Values{"pfad": {l.Path}, "sort": {sort}}
	if l.Find != "" {
		q.Set("suche", l.Find)
	}
	if page > 0 {
		q.Set("seite", strconv.Itoa(page))
	}
	return "/dateien?" + q.Encode()
}

// count zählt höchstens bis 1000, damit große Ordner die Seite nicht bremsen.
func (a *app) count(dir string) string {
	f, err := a.data.Open(dir)
	if err != nil {
		return ""
	}
	defer f.Close()
	names, _ := f.Readdirnames(1001)
	n := 0
	for _, name := range names {
		if !unseen(name) {
			n++
		}
	}
	switch {
	case n > 1000:
		return "über 1.000 Einträge"
	case n == 0:
		return "leer"
	}
	return plural(n, "Eintrag", "Einträge")
}
