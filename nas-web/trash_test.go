package main

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func TestFolderRenameTrash(t *testing.T) {
	a, h, c, data := setup(t)
	file := filepath.Join(data, "Urlaub", "foto.jpg")
	bad := func(what, loc string) {
		t.Helper()
		if !strings.Contains(loc, "fehler=") {
			t.Errorf("%s: %s", what, loc)
		}
	}
	post(h, c, "/ordner/neu", url.Values{"pfad": {"."}, "name": {"Urlaub"}})
	bad("doppelter Ordner", post(h, c, "/ordner/neu", url.Values{"pfad": {"."}, "name": {"Urlaub"}}))
	for _, name := range []string{"", ".", "..", "../raus", "a/b", ".versteckt", "x\n"} {
		if validName(name) == nil {
			t.Errorf("Name %q angenommen", name)
		}
	}
	os.WriteFile(file, []byte("wichtig"), 0o644)
	os.WriteFile(filepath.Join(data, "Urlaub", "zwei.jpg"), []byte("zwei"), 0o644)
	bad("Umbenennen überschreibt", post(h, c, "/umbenennen", url.Values{"pfad": {"Urlaub/foto.jpg"}, "name": {"zwei.jpg"}}))
	for _, p := range []string{".", "../geheim.txt", ".papierkorb", ""} {
		bad("Löschen von "+p, post(h, c, "/loeschen", url.Values{"pfad": {p}}))
	}
	loc := post(h, c, "/loeschen", url.Values{"pfad": {"Urlaub/foto.jpg"}})
	u, _ := url.Parse(strings.ReplaceAll(loc, " ", "%20"))
	id := u.Query().Get("rueckgaengig")
	if exists(file) || !trashRe.MatchString(id) {
		t.Fatalf("nicht im Papierkorb: %s", loc)
	}
	if w := do(h, c, "GET", "/download?pfad=.papierkorb/"+id+"/inhalt/foto.jpg", "", nil); w.Code != 404 {
		t.Error("Papierkorb über Download erreichbar")
	}
	if w := do(h, c, "GET", "/papierkorb", "", nil); !strings.Contains(w.Body.String(), "foto.jpg") {
		t.Error("fehlt auf der Papierkorb-Seite")
	}
	os.WriteFile(file, []byte("neu"), 0o644)
	bad("Wiederherstellen überschreibt", post(h, c, "/papierkorb/zurueck", url.Values{"id": {id}}))
	os.Remove(file)
	post(h, c, "/papierkorb/zurueck", url.Values{"id": {id}})
	if b, _ := os.ReadFile(file); string(b) != "wichtig" {
		t.Errorf("wiederhergestellt: %q", b)
	}
	post(h, c, "/loeschen", url.Values{"pfad": {"Urlaub"}})
	bad("Leeren ohne Bestätigung", post(h, c, "/papierkorb/leeren", nil))
	post(h, c, "/papierkorb/leeren", url.Values{"sicher": {"ja"}})
	if exists(filepath.Join(data, trashDir)) {
		t.Error("Papierkorb nicht leer")
	}
	os.Mkdir(filepath.Join(data, "Fotos"), 0o755)
	a.samba.state.Shares = []share{{Name: "Fotos"}}
	bad("freigegebener Ordner gelöscht", post(h, c, "/loeschen", url.Values{"pfad": {"Fotos"}}))
	bad("freigegebener Ordner umbenannt", post(h, c, "/umbenennen", url.Values{"pfad": {"Fotos"}, "name": {"x"}}))
}

func TestOnlyImagesInline(t *testing.T) {
	_, h, c, data := setup(t)
	os.WriteFile(filepath.Join(data, "a.html"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(data, "b.JPG"), []byte("x"), 0o644)
	for name, want := range map[string]string{"a.html": "attachment", "b.JPG": "inline"} {
		w := do(h, c, "GET", "/download?ansehen&pfad="+name, "", nil)
		if !strings.HasPrefix(w.Header().Get("Content-Disposition"), want) {
			t.Errorf("%s: %s", name, w.Header().Get("Content-Disposition"))
		}
	}
}

func TestMonitor(t *testing.T) {
	if b, total := parseCPU("cpu  10 0 10 70 10 0 0 0 5 5\ncpu0 1 1"); b != 20 || total != 100 {
		t.Errorf("CPU: %v %v", b, total)
	}
	if n := parseNet("  lo: 9 0 0 0 0 0 0 0 9 0\n  eth0: 100 1 0 0 0 0 0 0 50 1", "eth0"); n != 150 {
		t.Errorf("Netz: %v", n)
	}
	now := time.Now()
	hist := []sample{{At: now.Add(-24 * time.Hour), Temp: [bays]int{20}}, {At: now.Add(-12 * time.Hour)}, {At: now, Temp: [bays]int{61}}}
	got := line(hist, now, span, 20, 61, true, func(s sample) float64 { return float64(s.Temp[0]) })
	if strings.Join(got, "|") != "0,200.0|1000,0.0" {
		t.Errorf("Linie: %v", got)
	}
	// Kurz nach dem Start füllt der Verlauf die Breite, statt nur ein Punkt am Rand zu sein.
	for age, want := range map[time.Duration]string{15 * time.Minute: "60 Min.", 61 * time.Minute: "2 Std.", 9 * time.Hour: "12 Std.", 23 * time.Hour: "24 Std."} {
		if got := hours(reach([]sample{{At: now.Add(-age)}, {At: now}}, now)); got != want {
			t.Errorf("%v: %s", age, got)
		}
	}
	short := []sample{}
	for _, min := range []time.Duration{60, 55, 50, 10, 5, 0} { // dazwischen war das NAS aus
		short = append(short, sample{At: now.Add(-min * time.Minute), CPU: 50})
	}
	if got := strings.Join(line(short, now, reach(short, now), 0, 100, false, func(s sample) float64 { return s.CPU }), "|"); got != "0,100.0 83,100.0 167,100.0|833,100.0 917,100.0 1000,100.0" {
		t.Error(got)
	}
	// Ein Neustart nimmt den Verlauf mit, aber nichts aus der Zukunft und nichts Altes.
	file := filepath.Join(t.TempDir(), "verlauf.json")
	before, after := &monitor{hist: append([]sample{{At: now.Add(-25 * time.Hour)}}, short...), events: []event{{now, "Platte 1 aufgewacht"}}}, &monitor{}
	if after.load(file, now); len(after.hist) != 0 {
		t.Error("Verlauf aus dem Nichts")
	}
	if err := before.save(file); err != nil {
		t.Fatal(err)
	}
	if after.load(file, now); len(after.hist) != 6 || after.hist[0].CPU != 50 || len(after.events) != 1 {
		t.Errorf("%+v", after.hist)
	}
	os.WriteFile(file, []byte("{kaputt"), 0o600)
	if after.load(file, now); len(after.hist) != 6 {
		t.Error("kaputte Datei löscht den Verlauf")
	}
	m := &monitor{}
	m.setDisks(overview{Drives: []drive{{Device: "a", Bay: 1}}})
	m.setDisks(overview{Drives: []drive{{Device: "a", Bay: 1, Asleep: true}}})
	m.store(sample{At: now.Add(-25 * time.Hour)})
	m.store(sample{At: now})
	if len(m.events) != 1 || m.events[0].Text != "Platte 1 schläft" || len(m.hist) != 1 {
		t.Errorf("%+v", m.events)
	}
}
