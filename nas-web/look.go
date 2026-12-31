// Symbol und Farbe je Ordner: automatisch nach dem Namen oder selbst gewählt.
package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
)

// look leer heißt "automatisch".
type look struct {
	Icon  string `json:"symbol,omitempty"`
	Color string `json:"farbe,omitempty"`
}

type option struct{ ID, Name string }

var (
	lookIcons = []option{{"folder", "Ordner"}, {"camera", "Kamera"}, {"note", "Note"}, {"film", "Film"}, {"file", "Dokument"},
		{"book", "Buch"}, {"heart", "Herz"}, {"star", "Stern"}, {"person", "Person"}, {"school", "Schule"}, {"ball", "Ball"},
		{"game", "Spiel"}, {"archive", "Archiv"}}
	lookColors = []option{{"blau", "Blau"}, {"himmel", "Himmelblau"}, {"tuerkis", "Türkis"}, {"gruen", "Grün"}, {"gold", "Gold"},
		{"orange", "Orange"}, {"rot", "Rot"}, {"rosa", "Rosa"}, {"grau", "Grau"}}
	// Der erste Treffer im Ordnernamen gilt.
	lookRules = []struct {
		words string
		look
	}{
		{"foto photo bilder kamera", look{"camera", "rosa"}},
		{"musik music lieder", look{"note", "tuerkis"}},
		{"video film", look{"film", "orange"}},
		{"dokument document papiere", look{"file", "himmel"}},
		{"buch bücher lesen", look{"book", "gold"}},
		{"schule school", look{"school", "gruen"}},
		{"fußball fussball sport verein", look{"ball", "gruen"}},
		{"spiele games", look{"game", "rot"}},
		{"sicherung backup archiv import", look{"archive", "grau"}},
	}
)

type looks struct {
	mu   sync.Mutex
	file string
	own  map[string]look // Pfad des Ordners, nur selbst Gewähltes
}

func loadLooks(file string) (*looks, error) {
	l := &looks{file: file, own: map[string]look{}}
	b, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return nil, err
	}
	return l, json.Unmarshal(b, &l.own)
}

func (l *looks) chosen(p string) look {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.own[p]
}

// save erwartet die Sperre.
func (l *looks) save() error {
	b, err := json.MarshalIndent(l.own, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(l.file, b)
}

func (l *looks) set(p string, v look) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if v == (look{}) {
		delete(l.own, p)
	} else {
		l.own[p] = v
	}
	return l.save()
}

// move nimmt das Aussehen beim Umbenennen mit, auch das der Unterordner.
func (l *looks) move(from, to string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	next := map[string]look{}
	for p, v := range l.own {
		if p == from {
			p = to
		} else if rest, ok := strings.CutPrefix(p, from+"/"); ok {
			p = to + "/" + rest
		}
		next[p] = v
	}
	l.own = next
	return l.save()
}

func (a *app) look(p string, users []string) look {
	name := strings.ToLower(path.Base(p))
	v := look{"folder", "blau"}
	if slices.Contains(users, loginName(name)) {
		v = look{"person", "blau"}
	}
rules:
	for _, rule := range lookRules {
		for _, word := range strings.Fields(rule.words) {
			if strings.Contains(name, word) {
				v = rule.look
				break rules
			}
		}
	}
	own := a.looks.chosen(p)
	if own.Icon != "" {
		v.Icon = own.Icon
	}
	if own.Color != "" {
		v.Color = own.Color
	}
	return v
}

func (a *app) lookSave(w http.ResponseWriter, r *http.Request) {
	p := cleanPath(r.PostFormValue("pfad"))
	v := look{r.PostFormValue("symbol"), r.PostFormValue("farbe")}
	known := func(list []option, id string) bool {
		return id == "" || slices.ContainsFunc(list, func(o option) bool { return o.ID == id })
	}
	info, err := a.data.Lstat(p)
	switch {
	case err != nil || p == "." || hidden(p) || !info.IsDir():
		err = errors.New("Ordner nicht gefunden")
	case !known(lookIcons, v.Icon) || !known(lookColors, v.Color):
		err = errors.New("unbekanntes Symbol oder unbekannte Farbe")
	default:
		err = a.looks.set(p, v)
	}
	back(w, r, folderURL(path.Dir(p)), "Aussehen von „"+path.Base(p)+"“ gespeichert.", err)
}
