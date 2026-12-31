package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestNatural(t *testing.T) {
	want := []string{"Äpfel", "Folge 1", "Folge 2", "Folge 02b", "folge 10", "Folge 10 Teil 2", "U\u0308bung", "Übung 2", "zebra"}
	got := slices.Clone(want)
	slices.Reverse(got)
	slices.SortFunc(got, func(a, b string) int { return natural(fold(a), fold(b)) })
	if !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	if natural("007", "7") != 0 || natural("99999999999999999999999", "100000000000000000000000") >= 0 {
		t.Error("lange Zahlen")
	}
	for name, want := range map[string]string{"a.JPG": "Bild", "a.b.mkv": "Video", "x": "Datei", "x.stl": "STL-Datei", "Staffel.Eins": "EINS-Datei", "a.endungzulang": "Datei"} {
		if got, _ := fileKind(name); got != want {
			t.Errorf("%s: %s", name, got)
		}
	}
	if thousands(999) != "999" || thousands(1284) != "1.284" || thousands(1234567) != "1.234.567" {
		t.Error("Tausenderpunkte")
	}
}

var rowRe = regexp.MustCompile(`<span class="name"><span>([^<]*)</span>`)

func rows(body string) string {
	var list []string
	for _, m := range rowRe.FindAllStringSubmatch(body, -1) {
		list = append(list, m[1])
	}
	return strings.Join(list, " ")
}

func TestListSort(t *testing.T) {
	_, h, c, data := setup(t)
	dir := filepath.Join(data, "Filme")
	os.MkdirAll(filepath.Join(dir, "Serien"), 0o755)
	os.MkdirAll(filepath.Join(dir, "Alt"), 0o755)
	for i, f := range []string{"b10.mkv=1", "b2.mkv=4444", "a.jpg=22", "C.txt=333"} {
		name, text, _ := strings.Cut(f, "=")
		write(t, filepath.Join(dir, name), text)
		at := time.Date(2026, 1, 1+i, 0, 0, 0, 0, time.Local)
		os.Chtimes(filepath.Join(dir, name), at, at)
	}
	os.Chtimes(filepath.Join(dir, "Alt"), time.Unix(2e9, 0), time.Unix(2e9, 0))
	get := func(q string, jar ...*http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/dateien?pfad=Filme"+q, nil)
		req.AddCookie(c)
		for _, j := range jar {
			req.AddCookie(j)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	for q, want := range map[string]string{
		"":              "Alt Serien a.jpg b2.mkv b10.mkv C.txt",
		"&sort=-name":   "Serien Alt C.txt b10.mkv b2.mkv a.jpg",
		"&sort=groesse": "Alt Serien b10.mkv a.jpg C.txt b2.mkv",
		"&sort=-datum":  "Alt Serien C.txt a.jpg b2.mkv b10.mkv",
		"&sort=typ":     "Alt Serien a.jpg C.txt b2.mkv b10.mkv",
		"&sort=quatsch": "Alt Serien a.jpg b2.mkv b10.mkv C.txt",
	} {
		if got := rows(get(q).Body.String()); got != want {
			t.Errorf("%q: %s", q, got)
		}
	}
	// Die Wahl gilt auch im nächsten Ordner und nach dem Löschen.
	jar := get("&sort=-groesse").Result().Cookies()
	if len(jar) != 1 || !jar[0].HttpOnly {
		t.Fatalf("%v", jar)
	}
	b := get("", jar...).Body.String()
	if got := rows(b); got != "Alt Serien b2.mkv C.txt a.jpg b10.mkv" {
		t.Errorf("gemerkt: %s", got)
	}
	for _, want := range []string{"2 Ordner, 4 Dateien", "sort=groesse", "sort=-datum", "sort=name", `aria-current="true">Größe`, "absteigend"} {
		if !strings.Contains(b, want) {
			t.Errorf("ohne %q", want)
		}
	}
	if len(get("&sort=quatsch", &http.Cookie{Name: "sortierung", Value: "x"}).Result().Cookies()) != 0 {
		t.Error("ungültige Sortierung gemerkt")
	}
	// Ganz oben bleiben Kacheln, lose Dateien stehen darunter.
	write(t, filepath.Join(data, "lose.txt"), "x")
	if b := do(h, c, "GET", "/dateien", "", nil).Body.String(); rows(b) != "lose.txt" || strings.Count(b, `class="folder"`) != 1 || strings.Contains(b, `class="cols"`) {
		t.Errorf("oberste Ebene: %s", rows(b))
	}
}

func TestListPages(t *testing.T) {
	_, h, c, data := setup(t)
	os.Mkdir(filepath.Join(data, "Viel"), 0o755)
	for i := range 450 {
		write(t, filepath.Join(data, "Viel", fmt.Sprintf("Bild %d.jpg", i+1)), "x")
	}
	next, seen := "/dateien?pfad=Viel", 0
	for page := 1; next != ""; page++ {
		b := do(h, c, "GET", next, "", nil).Body.String()
		n := len(rowRe.FindAllString(b, -1))
		if seen += n; page == 1 && (n != pageSize || !strings.HasPrefix(rows(b), "Bild 1.jpg Bild 2.jpg Bild 3.jpg") || !strings.Contains(b, "450 Dateien")) {
			t.Errorf("Seite 1: %d", n)
		}
		next = ""
		if m := regexp.MustCompile(`rel="next" href="([^"]+)"`).FindStringSubmatch(b); m != nil {
			next = strings.ReplaceAll(m[1], "&amp;", "&")
		}
	}
	if seen != 450 {
		t.Errorf("%d von 450", seen)
	}
}

func TestFind(t *testing.T) {
	a, h, c, data := setup(t)
	for _, p := range []string{"Filme/Serien/Die Größte Übung 1.mkv", "Filme/uebrig.txt", "Fotos/U\u0308bung.jpg", "Filme/.papierkorb/Übung alt.mkv", "Filme/@eaDir/Übung.jpg", "Filme/Übungen/x.txt", ".papierkorb/1/inhalt/Übung.txt"} {
		os.MkdirAll(filepath.Join(data, filepath.Dir(p)), 0o755)
		write(t, filepath.Join(data, p), "x")
	}
	find := func(dir, term string) (string, string) {
		b := do(h, c, "GET", "/dateien?"+url.Values{"pfad": {dir}, "suche": {term}}.Encode(), "", nil).Body.String()
		return rows(b), b
	}
	for _, x := range [][3]string{{".", "ubung", "Übungen U\u0308bung.jpg Die Größte Übung 1.mkv"}, {".", "ÜBUNG  grosste", "Die Größte Übung 1.mkv"}, {"Filme", "Übung", "Übungen Die Größte Übung 1.mkv"}, {"Filme/Serien", "uebrig", ""}, {".", "gibt es nicht", ""}} {
		got, b := find(x[0], x[1])
		if a, b := strings.Fields(got), strings.Fields(x[2]); !slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b))) {
			t.Errorf("%s in %s: %s", x[1], x[0], got)
		}
		if x[2] == "" && !strings.Contains(b, "Nichts gefunden") {
			t.Error("leere Suche ohne Hinweis")
		}
	}
	if _, b := find("Filme", "grosste"); !strings.Contains(b, "<small>Serien</small>") || !strings.Contains(b, "1 Treffer für „grosste“") || !strings.Contains(b, "Suche beenden") || !strings.Contains(b, "pfad=Filme%2fSerien%2fDie") {
		t.Error("Treffer ohne Ort oder Link")
	}
	if _, b := find(".", "<b>x"); strings.Contains(b, "<b>x") {
		t.Error("Suchwort nicht maskiert")
	}
	os.Mkdir(filepath.Join(data, "Viel"), 0o755)
	for i := range findMax + 5 {
		write(t, filepath.Join(data, "Viel", fmt.Sprintf("n%d", i)), "")
	}
	if got, b := find("Viel", "n"); len(strings.Fields(got)) != findMax || !strings.Contains(b, "Die ersten 300 Treffer") {
		t.Errorf("Grenze: %d", len(strings.Fields(got)))
	}
	ctx := t.Context()
	if list, _ := a.find(ctx, "Filme", "zzz"); len(list) != 0 {
		t.Error("Treffer ohne Grund")
	}
}
