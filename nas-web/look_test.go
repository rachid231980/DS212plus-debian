package main

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLooks(t *testing.T) {
	a, h, c, data := setup(t)
	os.MkdirAll(filepath.Join(data, "Fotos", "Alt"), 0o755)
	if got := a.look("Fotos", nil); got != (look{"camera", "rosa"}) {
		t.Errorf("automatisch: %v", got)
	}
	if got := a.look("Lena", []string{"lena"}); got.Icon != "person" {
		t.Errorf("Person: %v", got)
	}
	set := func(p, icon, color string) string {
		return post(h, c, "/ordner/aussehen", url.Values{"pfad": {p}, "symbol": {icon}, "farbe": {color}})
	}
	for _, bad := range [][3]string{{".", "note", ""}, {"../x", "note", ""}, {"weg", "note", ""}, {"Fotos", `"><b>`, ""}, {"Fotos", "", "pink"}} {
		if loc := set(bad[0], bad[1], bad[2]); !strings.Contains(loc, "fehler=") {
			t.Errorf("angenommen: %q", bad)
		}
	}
	set("Fotos", "heart", "")
	set("Fotos/Alt", "star", "gold")
	if got := a.look("Fotos", nil); got != (look{"heart", "rosa"}) {
		t.Errorf("gewählt: %v", got)
	}
	post(h, c, "/umbenennen", url.Values{"pfad": {"Fotos"}, "name": {"Album"}})
	l, err := loadLooks(a.looks.file)
	if err != nil || l.chosen("Album").Icon != "heart" || l.chosen("Album/Alt") != (look{"star", "gold"}) || l.chosen("Fotos") != (look{}) {
		t.Errorf("nach dem Umbenennen: %v %v", l, err)
	}
	set("Album", "", "")
	if got := a.look("Album", nil); got != (look{"folder", "blau"}) {
		t.Errorf("zurückgesetzt: %v", got)
	}
	css, _ := assets.ReadFile("static/style.css")
	svg, _ := assets.ReadFile("static/icons.svg")
	for _, o := range lookColors {
		if !strings.Contains(string(css), ".c-"+o.ID+"{") {
			t.Errorf("Farbe %s fehlt im Stil", o.ID)
		}
	}
	for _, o := range lookIcons {
		if !strings.Contains(string(svg), `id="`+o.ID+`"`) {
			t.Errorf("Symbol %s fehlt", o.ID)
		}
	}
}
