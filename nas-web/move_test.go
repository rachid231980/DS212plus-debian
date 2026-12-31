package main

import (
	"errors"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// content nennt alles unter dir samt Inhalt, ohne den Papierkorb und halbe Dateien.
func content(t *testing.T, dir string) string {
	t.Helper()
	var list []string
	filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		rel, _ := filepath.Rel(dir, p)
		if rel = filepath.ToSlash(rel); e.IsDir() {
			if slices.Contains([]string{trashDir, extTrash, uploadDir}, e.Name()) {
				return filepath.SkipDir
			}
			if rel != "." {
				list = append(list, rel+"/")
			}
			return nil
		}
		b, _ := os.ReadFile(p)
		list = append(list, rel+"="+string(b))
		return nil
	})
	return strings.Join(list, " ")
}

func query(t *testing.T, loc, name string) string {
	t.Helper()
	_, q, _ := strings.Cut(loc, "?")
	for part := range strings.SplitSeq(q, "&") {
		if v, ok := strings.CutPrefix(part, name+"="); ok {
			return v
		}
	}
	return ""
}

func TestRemoveMany(t *testing.T) {
	a, h, c, data := setup(t)
	for _, p := range []string{"Fotos/1.jpg", "Fotos/2.jpg", "Fotos/10.jpg", "Fotos/Alt/x.jpg", "Filme/a.mkv", "Netz/n"} {
		os.MkdirAll(filepath.Join(data, filepath.Dir(p)), 0o755)
		write(t, filepath.Join(data, p), path.Base(p))
	}
	before := content(t, data)
	a.samba.state.Shares = []share{{Name: "Netz"}}
	// Alt/x.jpg liegt in einem ebenfalls gewählten Ordner, Netz ist freigegeben.
	loc := post(h, c, "/loeschen", url.Values{"pfad": {"Fotos/1.jpg", "Fotos/10.jpg", "Fotos/Alt/x.jpg", "Fotos/Alt", "Filme/a.mkv", "Netz"}, "von": {"."}, "suche": {"wort"}})
	if content(t, data) != "Filme/ Fotos/ Fotos/2.jpg=2.jpg Netz/ Netz/n=n" || !strings.Contains(loc, "1 Ordner und 3 Dateien liegen im Papierkorb. Nicht gelöscht: Netz (") || query(t, loc, "suche") != "wort" {
		t.Fatalf("%s\n%s", loc, content(t, data))
	}
	ids := query(t, loc, "rueckgaengig")
	if strings.Count(ids, ",") != 1 { // je Ordner einer
		t.Errorf("Einträge: %s", ids)
	}
	body := do(h, c, "GET", "/papierkorb", "", nil).Body.String()
	if !strings.Contains(body, "1.jpg und 2 weitere") || strings.Count(body, "Einzeln wiederherstellen") != 1 {
		t.Error("Papierkorb zeigt die Gruppe nicht")
	}
	if b := do(h, c, "GET", "/dateien?ok=x&siegel="+genuine("x", "")+"&rueckgaengig="+ids, "", nil).Body.String(); !strings.Contains(b, `value="`+ids+`"`) {
		t.Error("Rückgängig fehlt")
	}
	if b := do(h, c, "GET", "/dateien?ok=x&siegel="+genuine("x", "")+"&rueckgaengig="+ids+",../x", "", nil).Body.String(); strings.Contains(b, "Rückgängig") {
		t.Error("ungeprüfte Kennung")
	}
	// Eine einzelne Datei daraus, dann mit einem inzwischen vergebenen Namen den Rest.
	var group string
	for id := range strings.SplitSeq(ids, ",") {
		if it, _ := a.trashItem(id); it.More() == 2 {
			group = id
		}
	}
	if loc := post(h, c, "/papierkorb/zurueck", url.Values{"id": {group}, "name": {"10.jpg"}}); !strings.Contains(loc, "„10.jpg“ ist wieder da") || !strings.HasPrefix(loc, "/papierkorb") {
		t.Error(loc)
	}
	if loc := post(h, c, "/papierkorb/zurueck", url.Values{"id": {group}, "name": {"../herkunft"}}); !strings.Contains(loc, "/papierkorb?fehler=") {
		t.Error(loc)
	}
	write(t, filepath.Join(data, "Fotos/1.jpg"), "neu")
	loc = post(h, c, "/papierkorb/zurueck", url.Values{"id": {ids}, "hier": {"ja"}})
	if !strings.Contains(loc, "1 Ordner und 1 Datei sind wieder da. Nicht wiederhergestellt: 1.jpg (1.jpg gibt es hier schon)") {
		t.Error(loc)
	}
	if b, _ := os.ReadFile(filepath.Join(data, "Fotos/1.jpg")); string(b) != "neu" {
		t.Error("überschrieben")
	}
	os.Remove(filepath.Join(data, "Fotos/1.jpg"))
	post(h, c, "/papierkorb/zurueck", url.Values{"id": {group}})
	if got := content(t, data); got != before {
		t.Errorf("nicht alles wieder da:\n%s\n%s", before, got)
	}
	if left, _ := os.ReadDir(filepath.Join(data, trashDir)); len(left) != 0 {
		t.Errorf("leere Hüllen: %v", left)
	}
	if loc := post(h, c, "/loeschen", nil); !strings.Contains(loc, "nichts ausgewählt") {
		t.Error(loc)
	}
}

func TestMoveSameDisk(t *testing.T) {
	a, h, c, data := setup(t)
	a.dev.exec = func(string, ...string) error { return nil }
	for _, p := range []string{"Videos/a.mkv", "Videos/b.mkv", "Videos/Kinder/k.mkv", "Filme/b.mkv", "Netz/n", ".papierkorb/x"} {
		os.MkdirAll(filepath.Join(data, filepath.Dir(p)), 0o755)
		write(t, filepath.Join(data, p), p)
	}
	a.samba.state.Shares = []share{{Name: "Netz"}}
	a.looks.set("Videos/Kinder", look{Icon: "star"})
	a.dev.change(func(s *settings) { s.TV = []string{"Filme", "Videos/Kinder"} })
	before := content(t, data)
	mv := func(to, fresh string, from ...string) string {
		return post(h, c, "/verschieben", url.Values{"pfad": from, "ziel": {to}, "neu": {fresh}, "von": {"Videos"}})
	}
	for _, x := range [][3]string{{"Videos/Kinder", "", "Videos/Kinder"}, {"Videos", "", "Videos/a.mkv"}, {"Filme", "", "Netz"}, {".papierkorb", "", "Videos/a.mkv"}, {"Weg", "", "Videos/a.mkv"},
		{"Filme/b.mkv", "", "Videos/a.mkv"}, {"Filme", "a/b", "Videos/a.mkv"}, {".", "Netz", "Videos/a.mkv"}, {"Filme", "", "../geheim.txt"}, {"Filme", "Neu", "Videos/fehlt"}, {"Videos", "Neu", "Videos"}} {
		if loc := mv(x[0], x[1], x[2]); !strings.Contains(loc, "fehler=") || content(t, data) != before {
			t.Errorf("%v: %s\n%s", x, loc, content(t, data))
		}
	}
	loc := mv("Filme", "", "Videos/a.mkv", "Videos/b.mkv", "Videos/Kinder")
	if !strings.Contains(loc, "1 Ordner und 1 Datei liegen jetzt in „Filme“. Nicht verschoben: b.mkv (b.mkv gibt es hier schon)") || query(t, loc, "pfad") != "Videos" {
		t.Error(loc)
	}
	if got := content(t, filepath.Join(data, "Filme")); got != "Kinder/ Kinder/k.mkv=Videos/Kinder/k.mkv a.mkv=Videos/a.mkv b.mkv=Filme/b.mkv" {
		t.Error(got)
	}
	if a.looks.chosen("Filme/Kinder").Icon != "star" || !slices.Equal(a.dev.get().TV, []string{"Filme"}) {
		t.Errorf("Aussehen oder Fernseher: %v", a.dev.get().TV)
	}
	id := query(t, loc, "zurueck")
	if b := do(h, c, "GET", "/dateien?ok=x&siegel="+genuine("x", "")+"&zurueck="+id, "", nil).Body.String(); !strings.Contains(b, "/verschieben/zurueck") {
		t.Error("Rückgängig fehlt")
	}
	if loc := post(h, c, "/verschieben/zurueck", url.Values{"id": {id}}); !strings.Contains(loc, "Wieder am alten Ort.") || content(t, data) != before {
		t.Errorf("%s\n%s", loc, content(t, data))
	}
	if loc := post(h, c, "/verschieben/zurueck", url.Values{"id": {id}}); !strings.Contains(loc, "nicht mehr rückgängig") {
		t.Error(loc)
	}
	if loc := mv("Filme", "Zelt", "Videos/a.mkv"); !strings.Contains(loc, "„a.mkv“ liegt jetzt in „Zelt“") || !exists(filepath.Join(data, "Filme/Zelt/a.mkv")) {
		t.Error(loc)
	}
	// Was Samba in einer früheren Freigabe abgelegt hat, geht nicht mit unter.
	os.MkdirAll(filepath.Join(data, "Videos", trashDir), 0o755)
	write(t, filepath.Join(data, "Videos", trashDir, "weg.txt"), "x")
	if mv("Filme", "", "Videos"); !strings.Contains(do(h, c, "GET", "/papierkorb", "", nil).Body.String(), "weg.txt") {
		t.Error("Papierkorb der Freigabe verschwunden")
	}
}

func moveWait(t *testing.T, a *app, phase string) usbView {
	t.Helper()
	for range 400 {
		if v := a.mover.views(); len(v) > 0 && v[len(v)-1].Phase == phase {
			return v[len(v)-1]
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("nie %s: %+v", phase, a.mover.views())
	return usbView{}
}

func TestMoveOtherDisk(t *testing.T) {
	d := diskSetup(t)
	a := d.a
	key := d.plug("FILME")
	usbWait(t, a, "bereit")
	d.store("aktion=verwenden", "stick="+key, "name=Filme")
	at := time.Date(2025, 5, 4, 3, 2, 1, 0, time.Local)
	for p, text := range map[string]string{"Videos/a.mkv": "aaa", "Videos/Zelt.mkv": "FILM", "Videos/Serien/1.mkv": "eins", "Videos/Serien/Leer/": "", "Videos/Serien/.versteckt": "v", "Videos/c.mkv": "ccc"} {
		os.MkdirAll(filepath.Join(d.data, filepath.Dir(p)), 0o755)
		if !strings.HasSuffix(p, "/") {
			write(t, filepath.Join(d.data, p), text)
			os.Chtimes(filepath.Join(d.data, p), at, at)
		}
	}
	os.MkdirAll(filepath.Join(d.data, "Videos/Serien/Leer"), 0o755)
	a.looks.set("Videos/Serien", look{Icon: "star"})
	mv := func(to string, from ...string) string {
		return post(d.h, d.c, "/verschieben", url.Values{"pfad": from, "ziel": {to}, "von": {"Videos"}})
	}
	before := content(t, d.data)
	// Zu wenig Platz: Es passiert nichts.
	free := a.mover.free
	a.mover.free = func(string) uint64 { return usbReserve }
	mv("Filme", "Videos/a.mkv")
	if v := moveWait(t, a, "fehler"); !strings.Contains(v.Text, "zu wenig Platz") || content(t, d.data) != before {
		t.Errorf("%+v", v)
	}
	a.mover.free = free
	// Zelt.mkv gibt es auf der Platte schon, gleich lang und mit anderem Inhalt.
	if loc := mv("Filme", "Videos/a.mkv", "Videos/Zelt.mkv", "Videos/Serien"); !strings.Contains(loc, "wird jetzt kopiert") {
		t.Error(loc)
	}
	v := moveWait(t, a, "fehler")
	if !strings.Contains(v.Text, "3 Dateien verschoben. Problem: Nicht verschoben: Zelt.mkv (gibt es dort schon mit anderem Inhalt)") {
		t.Errorf("%+v", v)
	}
	if got := content(t, filepath.Join(d.data, "Filme")); got != "Serien/ Serien/.versteckt=v Serien/1.mkv=eins Serien/Leer/ Zelt.mkv=film a.mkv=aaa" {
		t.Error(got)
	}
	if got := content(t, filepath.Join(d.data, "Videos")); got != "Zelt.mkv=FILM c.mkv=ccc" {
		t.Error(got)
	}
	if info, _ := os.Stat(filepath.Join(d.data, "Filme/Serien/1.mkv")); !info.ModTime().Equal(at) || a.looks.chosen("Filme/Serien").Icon != "star" {
		t.Error("Datum oder Aussehen verloren")
	}
	if b := d.page("/usb"); !strings.Contains(b, "Weiter verschieben") || !strings.Contains(b, `href="/dateien?pfad=Filme"`) {
		t.Error("Karte unvollständig")
	}
	// Eine fertige Kopie von einem unterbrochenen Auftrag: Nur das Original fehlt noch.
	write(t, filepath.Join(d.data, "Filme/c.mkv"), "ccc")
	mv("Filme", "Videos/c.mkv")
	if v := moveWait(t, a, "fertig"); v.Text != "1 Datei verschoben." || exists(filepath.Join(d.data, "Videos/c.mkv")) || len(a.mover.views()) != 1 {
		t.Errorf("%+v", v)
	}
	// Ganz oben darf nichts in die externe Platte gleichen Namens rutschen.
	os.MkdirAll(filepath.Join(d.data, "Filme/Filme"), 0o755)
	if loc := mv(".", "Filme/Filme"); !strings.Contains(loc, "als externe Platte") {
		t.Error(loc)
	}
	// Und wieder zurück auf die internen Platten.
	mv("Videos", "Filme/a.mkv")
	if moveWait(t, a, "fertig"); !exists(filepath.Join(d.data, "Videos/a.mkv")) || exists(filepath.Join(d.data, "Filme/a.mkv")) {
		t.Error("Rückweg")
	}
	post(d.h, d.c, "/usb", url.Values{"stick": {a.mover.views()[0].Key}, "aktion": {"schliessen"}})
	if len(a.mover.views()) != 0 {
		t.Error("nicht ausgeblendet")
	}
}

func TestMoveInterrupted(t *testing.T) {
	d := diskSetup(t)
	a := d.a
	key := d.plug("FILME")
	usbWait(t, a, "bereit")
	d.store("aktion=verwenden", "stick="+key, "name=Filme")
	src := filepath.Join(d.data, "Videos", "Lang")
	os.MkdirAll(src, 0o755)
	for _, n := range []string{"1", "2", "3", "4"} {
		write(t, filepath.Join(src, n), strings.Repeat(n, 600<<10))
	}
	start := func(slow time.Duration) string {
		a.mover.mu.Lock()
		a.mover.slow = slow
		a.mover.mu.Unlock()
		post(d.h, d.c, "/verschieben", url.Values{"pfad": {"Videos/Lang"}, "ziel": {"Filme"}, "von": {"Videos"}})
		moveWait(t, a, "laeuft")
		for a.mover.views()[0].Percent < 30 {
			time.Sleep(5 * time.Millisecond)
		}
		return a.mover.views()[0].Key
	}
	whole := func(when string) {
		t.Helper()
		for _, n := range []string{"1", "2", "3", "4"} {
			ok := 0
			for _, dir := range []string{src, filepath.Join(d.data, "Filme", "Lang"), filepath.Join(a.stores.demoDir, "Lang")} {
				if b, err := os.ReadFile(filepath.Join(dir, n)); err == nil {
					if string(b) != strings.Repeat(n, 600<<10) {
						t.Errorf("%s: %s ist halb in %s", when, n, dir)
					}
					ok++
				}
			}
			if ok == 0 {
				t.Errorf("%s: %s verloren", when, n)
			}
		}
	}
	k := start(20 * time.Millisecond)
	// Solange etwas läuft, bleibt die Platte eingehängt.
	if loc := d.store("aktion=trennen", "name=Filme"); !strings.Contains(loc, "noch etwas verschoben") || !a.stores.online("Filme") {
		t.Error(loc)
	}
	post(d.h, d.c, "/usb", url.Values{"stick": {k}, "aktion": {"stopp"}})
	v := moveWait(t, a, "gestoppt")
	whole("angehalten")
	if left, _ := os.ReadDir(filepath.Join(d.data, "Filme", uploadDir)); len(left) != 0 || !strings.Contains(v.Text, "Der Rest liegt noch am alten Ort") {
		t.Errorf("%v %+v", left, v)
	}
	post(d.h, d.c, "/usb", url.Values{"stick": {k}, "aktion": {"kopieren"}})
	moveWait(t, a, "fertig")
	if whole("weiter"); exists(src) || !exists(filepath.Join(d.data, "Filme", "Lang", "4")) {
		t.Error("nicht fertig geworden")
	}
	// Die Platte verschwindet mittendrin: Auf den internen Platten darf kein Ersatzordner entstehen.
	os.Rename(filepath.Join(d.data, "Filme", "Lang"), src)
	start(80 * time.Millisecond) // unter Windows dauert das Abziehen unten, bis dahin darf nicht alles fertig sein
	var err error
	for range 200 { // unter Windows hält eine offene Datei den Ordner kurz fest
		if err = os.Rename(filepath.Join(d.data, "Filme"), a.stores.demoDir); err == nil {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if err != nil {
		t.Skip("Platte lässt sich hier nicht mittendrin abziehen: ", err)
	}
	if v := moveWait(t, a, "fehler"); !strings.Contains(v.Text, "nicht angeschlossen") {
		t.Errorf("%+v", v)
	}
	if whole("abgezogen"); exists(filepath.Join(d.data, "Filme")) {
		t.Error("Ersatzordner auf den internen Platten")
	}
}

func TestMoveChanged(t *testing.T) {
	d := diskSetup(t)
	a := d.a
	key := d.plug("FILME")
	usbWait(t, a, "bereit")
	d.store("aktion=verwenden", "stick="+key, "name=Filme")
	os.Mkdir(filepath.Join(d.data, "Videos"), 0o755)
	file := filepath.Join(d.data, "Videos", "x.mkv")
	write(t, file, "alt")
	f := moveFile{from: "Videos/x.mkv", to: "Filme/x.mkv", size: 3, at: time.Unix(1, 0)} // inzwischen neuer
	if err := a.mover.moveFile(t.Context(), &moveJob{}, "Filme", f); err == nil || !exists(file) || exists(filepath.Join(d.data, "Filme/x.mkv")) {
		t.Errorf("geänderte Datei verschoben: %v", err)
	}
	f.size = 2
	var re readErr
	if err := a.mover.moveFile(t.Context(), &moveJob{}, "Filme", f); !errors.As(err, &re) || !exists(file) || exists(filepath.Join(d.data, "Filme/x.mkv")) {
		t.Errorf("wachsende Datei verschoben: %v", err)
	}
}

func TestPicker(t *testing.T) {
	_, h, c, data := setup(t)
	for _, p := range []string{"Fotos/2026/Urlaub", "Fotos/2025", "Filme", ".papierkorb/1"} {
		os.MkdirAll(filepath.Join(data, p), 0o755)
	}
	write(t, filepath.Join(data, "Fotos/bild.jpg"), "x")
	page := func(p string) string {
		return do(h, c, "GET", "/ordner?pfad="+url.QueryEscape(p), "", nil).Body.String()
	}
	if b := page("Fotos"); !strings.Contains(b, `data-path="Fotos" data-name="Fotos"`) || !strings.Contains(b, `data-go="Fotos/2025"`) || !strings.Contains(b, `data-go="."`) || strings.Contains(b, "bild.jpg") {
		t.Error(b)
	}
	if b := page("Fotos/2026/Urlaub"); !strings.Contains(b, `data-go="Fotos/2026"`) || !strings.Contains(b, "Keine Ordner darin") {
		t.Error(b)
	}
	for _, p := range []string{".", "Weg", ".papierkorb", "../.."} {
		if b := page(p); !strings.Contains(b, `data-path="."`) || !strings.Contains(b, `data-go="Filme"`) || strings.Contains(b, "papierkorb") {
			t.Errorf("%s: %s", p, b)
		}
	}
	if w := do(h, nil, "GET", "/ordner", "", nil); w.Code != 303 {
		t.Error("ohne Anmeldung")
	}
}
