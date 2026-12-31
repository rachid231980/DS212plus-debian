package main

import (
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func checkWait(t *testing.T, c *checker) {
	t.Helper()
	for range 500 {
		if !c.running() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("Prüfung wird nicht fertig")
}

func TestCheckFindsRot(t *testing.T) {
	a, h, c, data := setup(t)
	put := func(p, text string, at time.Time) {
		full := filepath.Join(data, p)
		os.MkdirAll(filepath.Dir(full), 0o755)
		write(t, full, text)
		os.Chtimes(full, at, at)
	}
	put("Fotos/gut.jpg", "gut", stickTime)
	put("Fotos/rost.jpg", "heil", stickTime)
	odd := "Fotos/Zeile\u00a0und Zeichen.jpg"
	if runtime.GOOS != "windows" {
		odd = "Fotos/Zeile\nund \"Zeichen\" \xff.jpg"
	}
	put(odd, "x", stickTime)
	put(".papierkorb/1/alt.jpg", "alt", stickTime)
	check := func() checkState {
		t.Helper()
		if loc := post(h, c, "/pruefung", url.Values{"aktion": {"pruefen"}}); strings.Contains(loc, "fehler=") {
			t.Fatal(loc)
		}
		checkWait(t, a.checker)
		return a.dev.get().Check
	}
	if s := check(); s.Files != 3 || len(s.Bad) != 0 || s.Last.IsZero() {
		t.Fatalf("%+v", s)
	}
	// Inhalt anders, Größe und Datum gleich: Das kann niemand gespeichert haben.
	put("Fotos/rost.jpg", "hei1", stickTime)
	put("Fotos/gut.jpg", "gut, neu gespeichert", stickTime.Add(time.Hour))
	s := check()
	if len(s.Bad) != 1 || s.Bad[0] != "Fotos/rost.jpg" {
		t.Fatalf("%+v", s)
	}
	if html := do(h, c, "GET", "/system", "", nil).Body.String(); !strings.Contains(html, "1 Datei beschädigt") || !strings.Contains(html, "1 Datei ist beschädigt: Fotos/rost.jpg") {
		t.Error("Warnung fehlt")
	}
	if s := check(); len(s.Bad) != 1 {
		t.Error("beim zweiten Mal vergessen")
	}
	// Aus der Sicherung ersetzt: wieder gut.
	put("Fotos/rost.jpg", "heil", stickTime)
	if s := check(); len(s.Bad) != 0 {
		t.Errorf("%+v", s)
	}
	put("Fotos/rost.jpg", "hei1", stickTime)
	check()
	post(h, c, "/pruefung", url.Values{"aktion": {"erledigt"}})
	if s := check(); len(s.Bad) != 0 {
		t.Errorf("abgehakt, aber wieder gemeldet: %+v", s)
	}
}

func TestCheckResumes(t *testing.T) {
	a, _, _, data := setup(t)
	for _, n := range []string{"1", "2", "3", "4"} {
		write(t, filepath.Join(data, n+".jpg"), n)
	}
	month := time.Date(2027, 1, 1, 0, 0, 0, 0, time.Local)
	clock := month.Add(90 * time.Minute)
	a.checker.now = func() time.Time { clock = clock.Add(30 * time.Minute); return clock }
	until := month.Add(4 * time.Hour)
	a.checker.start(month, until)
	checkWait(t, a.checker)
	sums, err := a.checker.load()
	if err != nil || len(sums) == 0 || len(sums) == 4 || !a.dev.get().Check.Last.IsZero() {
		t.Fatalf("erste Nacht: %d Prüfsummen, %v, %+v", len(sums), err, a.dev.get().Check)
	}
	n := len(sums)
	a.checker.start(month, time.Time{})
	checkWait(t, a.checker)
	if a.checker.all != 4-n || a.dev.get().Check.Files != 4 {
		t.Errorf("zweite Nacht prüfte %d, offen waren %d", a.checker.all, 4-n)
	}
}

func TestCheckSchedule(t *testing.T) {
	a, _, _, data := setup(t)
	write(t, filepath.Join(data, "1.jpg"), "1")
	c := a.checker
	c.sysDir = t.TempDir()
	md := filepath.Join(c.sysDir, "md125", "md")
	os.MkdirAll(md, 0o755)
	write(t, filepath.Join(md, "sync_action"), "idle")
	write(t, filepath.Join(md, "mismatch_cnt"), "0\n")
	now := time.Date(2027, 1, 1, 14, 0, 0, 0, time.Local)
	c.now = func() time.Time { return now }
	good := []raid{{Name: "Daten", Level: "1", Want: 2, Have: 2, Active: true}}
	action := func() string { b, _ := os.ReadFile(filepath.Join(md, "sync_action")); return string(b) }

	c.step(good)
	if a.dev.get().Check.Month != "" {
		t.Fatal("prüft am Tag")
	}
	now = time.Date(2027, 1, 2, 1, 5, 0, 0, time.Local)
	c.step(good)
	if s := a.dev.get().Check; s.Mirror != mirrorBusy || action() != "check" {
		t.Fatalf("%+v %s", s, action())
	}
	busy := []raid{{Name: "Daten", Level: "1", Want: 2, Have: 2, Active: true, Doing: "check"}}
	c.step(busy)
	if s := a.dev.get().Check; s.Mirror != mirrorBusy || c.running() {
		t.Fatalf("%+v", s)
	}
	write(t, filepath.Join(md, "sync_action"), "idle")
	c.step(good)
	if s := a.dev.get().Check; s.Mirror != "0" {
		t.Fatalf("%+v", s)
	}
	c.step(good)
	checkWait(t, c)
	if s := a.dev.get().Check; s.Files != 1 || !s.Last.Equal(now) {
		t.Fatalf("%+v", s)
	}
	last := now
	now = now.Add(24 * time.Hour)
	c.step(good)
	checkWait(t, c)
	if !a.dev.get().Check.Last.Equal(last) {
		t.Error("prüft zweimal im Monat")
	}

	// Mit nur einer Platte gibt es nichts zu vergleichen, die Dateien werden trotzdem geprüft.
	now = time.Date(2027, 2, 1, 2, 0, 0, 0, time.Local)
	c.step([]raid{{Name: "Daten", Level: "1", Want: 2, Have: 1, Active: true}})
	if s := a.dev.get().Check; s.Mirror != "" || s.Month != "2027-02" || action() != "idle" {
		t.Fatalf("%+v %s", s, action())
	}
	c.step(good)
	checkWait(t, c)
	if !a.dev.get().Check.Last.Equal(now) {
		t.Error("Dateien nicht geprüft")
	}
}

// Unlesbar ist nicht beschädigt: eigene Meldung, nächste Nacht noch einmal, danach von selbst weg.
func TestCheckUnread(t *testing.T) {
	a, h, c, data := setup(t)
	now := time.Date(2027, 1, 2, 2, 0, 0, 0, time.Local)
	a.checker.now = func() time.Time { return now }
	write(t, filepath.Join(data, "gut.jpg"), "gut")
	write(t, filepath.Join(data, "zu.jpg"), "zu")
	a.checker.start(now, time.Time{})
	checkWait(t, a.checker)
	if s := a.dev.get().Check; len(s.Bad)+len(s.Unread) != 0 {
		t.Fatalf("%+v", s)
	}
	a.dev.change(func(s *settings) { s.Check.Unread = []string{"zu.jpg", "weg.jpg"} })
	html := do(h, c, "GET", "/system", "", nil).Body.String()
	if !strings.Contains(html, "2 Dateien nicht lesbar") || !strings.Contains(html, "2 Dateien lassen sich nicht lesen") || strings.Contains(html, "beschädigt:") {
		t.Error("Meldung falsch")
	}
	good := []raid{{Name: "Daten", Level: "1", Want: 2, Have: 1, Active: true}}
	a.dev.change(func(s *settings) { s.Check.Month = "2027-01" })
	if a.checker.step(good); a.checker.running() {
		t.Error("versucht es in derselben Nacht noch einmal")
	}
	now = now.Add(24 * time.Hour)
	a.checker.step(good)
	checkWait(t, a.checker)
	if s := a.dev.get().Check; len(s.Bad)+len(s.Unread) != 0 || a.checker.all != 1 {
		t.Errorf("%+v, %d geprüft", s, a.checker.all)
	}
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		return
	}
	os.Chmod(filepath.Join(data, "zu.jpg"), 0)
	a.checker.start(now, time.Time{})
	checkWait(t, a.checker)
	if s := a.dev.get().Check; len(s.Bad) != 0 || len(s.Unread) != 1 {
		t.Errorf("%+v", s)
	}
}

// Die alte Fassung meldete Dateien über 2 GB als beschädigt, ohne sie je gelesen zu haben.
func TestCheckTidy(t *testing.T) {
	a, _, _, data := setup(t)
	write(t, filepath.Join(data, "rost.jpg"), "heil")
	a.checker.start(time.Now(), time.Time{})
	checkWait(t, a.checker)
	a.dev.change(func(s *settings) { s.Check.Bad = []string{"rost.jpg", "Film.mov"} })
	a.checker.tidy()
	if s := a.dev.get().Check; len(s.Bad) != 1 || s.Bad[0] != "rost.jpg" {
		t.Errorf("%+v", s)
	}
}
