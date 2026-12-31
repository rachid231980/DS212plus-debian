package main

import (
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

type saveTest struct {
	*testing.T
	a          *app
	f          *fakeUSB
	data, disk string
	send       func(url.Values) string
	page       func(string) string
	open       int // offene Einhängungen
	plugs      int
	key        string // zählt wie in Wirklichkeit bei jedem Einstecken hoch
	now        time.Time
}

func saveSetup(t *testing.T) *saveTest {
	a, h, c, data := setup(t)
	s := &saveTest{T: t, a: a, f: &fakeUSB{}, data: data, disk: t.TempDir(), now: time.Date(2027, 1, 2, 20, 15, 0, 0, time.Local)}
	a.usb.list = func() ([]usbDev, error) { return s.f.devs, nil }
	a.usb.free = func() uint64 { return 10 << 30 }
	a.usb.room = func() uint64 { return 10 << 30 }
	a.usb.now = func() time.Time { return s.now }
	a.usb.open = func(usbDev) (bigRoot, func() error, error) {
		s.open++
		r, err := openRoot(s.disk)
		return r, func() error { s.open--; return r.Close() }, err
	}
	s.send = func(v url.Values) string { return post(h, c, "/usb", v) }
	s.page = func(p string) string { return do(h, c, "GET", p, "", nil).Body.String() }
	return s
}

func (s *saveTest) put(p, text string) {
	s.Helper()
	full := filepath.Join(s.data, filepath.FromSlash(p))
	os.MkdirAll(filepath.Dir(full), 0o755)
	write(s.T, full, text)
	os.Chtimes(full, stickTime, stickTime)
}

func (s *saveTest) plug() {
	s.f.devs = nil
	s.a.usb.scan(true)
	s.plugs++
	s.key = "/dev/sdc1#" + strconv.Itoa(s.plugs)
	s.f.devs = []usbDev{{Key: s.key, Dev: "/dev/sdc1", Name: "SICHERUNG", UUID: "AB-12", FS: "exfat", Size: 500e9}}
	s.a.usb.scan(true)
}

func (s *saveTest) act(do string, picks ...string) usbView {
	s.Helper()
	if loc := s.send(url.Values{"stick": {s.key}, "aktion": {do}, "pfad": picks}); strings.Contains(loc, "fehler=") {
		s.Fatal(loc)
	}
	return s.wait("fertig")
}

func (s *saveTest) wait(phase string) usbView {
	s.Helper()
	v := usbWait(s.T, s.a, phase)
	if s.open != 0 {
		s.Fatal("Platte noch eingehängt")
	}
	return v
}

func (s *saveTest) now2(sub string) string { return tree(filepath.Join(s.disk, saveDir, sub)) }

func TestBackup(t *testing.T) {
	s := saveSetup(t)
	write(t, filepath.Join(s.disk, "Eigenes.txt"), "bleibt")
	s.put("Liesmich.txt", "oben")
	s.put("Fotos/Urlaub/1.jpg", "eins")
	s.put("Fotos/Urlaub/2.jpg", "zwei")
	s.put("Fotos/.picasaoriginals/1.jpg", "original")
	s.put("Fotos/Thumbs.db", "muell")
	s.put(".papierkorb/1/weg.txt", "weg")
	s.put("Import/2026/BILDER/a.jpg", "aaaa")
	s.put("Import/2026/BILDER/tief/b.jpg", "bbbbb")
	os.MkdirAll(filepath.Join(s.data, "Musik"), 0o755)

	s.plug()
	if v := usbWait(t, s.a, "bereit"); v.Save || v.Store == "" || s.open != 0 {
		t.Fatalf("eine fremde Platte wird nie von selbst beschrieben: %+v", v)
	}
	if html := s.page("/dateien"); !strings.Contains(html, "Für die Sicherung verwenden") {
		t.Error("Knopf fehlt")
	}
	v := s.act("sicherung")
	if v.Title != "Sicherung fertig" || !strings.Contains(v.Text, "6 Dateien gesichert.") {
		t.Errorf("%+v", v)
	}
	want := "Fotos/.picasaoriginals/1.jpg=original Fotos/Urlaub/1.jpg=eins Fotos/Urlaub/2.jpg=zwei Import/2026/BILDER/a.jpg=aaaa Import/2026/BILDER/tief/b.jpg=bbbbb Liesmich.txt=oben"
	if got := s.now2("Aktuell"); got != want {
		t.Errorf("Aktuell: %s", got)
	}
	if info, err := os.Stat(filepath.Join(s.disk, saveNow, "Musik")); err != nil || !info.IsDir() {
		t.Error("leerer Ordner fehlt")
	}
	if info, _ := os.Stat(filepath.Join(s.disk, saveNow, "Fotos/Urlaub/1.jpg")); !info.ModTime().Equal(stickTime) {
		t.Error("Datum nicht übernommen")
	}
	if b, _ := os.ReadFile(filepath.Join(s.disk, "Eigenes.txt")); string(b) != "bleibt" {
		t.Error("Fremde Datei verändert")
	}

	// Anstecken genügt. Ohne Änderung wird nichts geschrieben.
	s.plug()
	if v := s.wait("fertig"); !strings.HasPrefix(v.Text, "Alles war schon gesichert.") {
		t.Errorf("%+v", v)
	}

	// Geändert, gelöscht, ganzer Ordner umgezogen.
	s.now = s.now.Add(48 * time.Hour)
	s.put("Fotos/Urlaub/1.jpg", "eins neu")
	os.Remove(filepath.Join(s.data, "Fotos/Urlaub/2.jpg"))
	os.Rename(filepath.Join(s.data, "Import/2026/BILDER"), filepath.Join(s.data, "BILDER"))
	s.plug()
	if v := s.wait("fertig"); !strings.Contains(v.Text, "1 Datei gesichert, 2 verschoben, 2 schon da.") {
		t.Errorf("%+v", v)
	}
	want = "BILDER/a.jpg=aaaa BILDER/tief/b.jpg=bbbbb Fotos/.picasaoriginals/1.jpg=original Fotos/Urlaub/1.jpg=eins neu Liesmich.txt=oben"
	if got := s.now2("Aktuell"); got != want {
		t.Errorf("Aktuell: %s", got)
	}
	if got := s.now2("Alte Stände"); got != "2027-01-04 2015/Fotos/Urlaub/1.jpg=eins 2027-01-04 2015/Fotos/Urlaub/2.jpg=zwei" {
		t.Errorf("Alte Stände: %s", got)
	}
	if _, err := os.Stat(filepath.Join(s.disk, saveNow, "Import/2026/BILDER")); err == nil {
		t.Error("leerer alter Ordner noch da")
	}

	// Zurückholen landet ohne die Ordner der Sicherung davor in Import.
	src := os.DirFS(s.disk)
	s.f.src = src
	s.a.usb.mount = stickMount(s.f)
	if html := s.page("/usb/auswahl?stick=" + url.QueryEscape(s.key) + "&pfad=NAS-Sicherung/Aktuell"); !strings.Contains(html, "Fotos") {
		t.Error("Auswahl zeigt die Sicherung nicht")
	}
	s.act("auswahl", saveNow+"/BILDER/a.jpg")
	if b, _ := os.ReadFile(filepath.Join(s.data, "Import/2027-01-04/BILDER/a.jpg")); string(b) != "aaaa" {
		t.Error("nicht zurückgeholt:", tree(filepath.Join(s.data, "Import")))
	}
	// Danach sichert „Jetzt sichern“ wieder alles, nicht nur die Auswahl.
	if v := s.act("sichern"); !strings.Contains(v.Text, "1 Datei gesichert") {
		t.Errorf("%+v", v)
	}
}

func TestBackupLeavesOut(t *testing.T) {
	s := saveSetup(t)
	s.put("Fotos/1.jpg", "eins")
	s.put("Filme/f.mkv", "film")
	s.plug()
	s.act("sicherung")
	s.a.dev.change(func(set *settings) { set.BackupSkip = []string{"Filme"} })
	os.Remove(filepath.Join(s.data, "Filme/f.mkv"))
	s.act("sichern")
	if got := s.now2(""); !strings.Contains(got, "Aktuell/Filme/f.mkv=film") || strings.Contains(got, "Alte Stände/") {
		t.Errorf("Abgewählter Ordner angefasst: %s", got)
	}
	if html := s.page("/system"); !strings.Contains(html, `value="Fotos" checked`) || strings.Contains(html, `value="Filme" checked`) || !strings.Contains(html, "SICHERUNG") {
		t.Error("System zeigt die Auswahl nicht")
	}
	// Ist alles weg, zum Beispiel weil die Datenplatte fehlt, bleibt die Sicherung wie sie war.
	os.RemoveAll(filepath.Join(s.data, "Fotos"))
	s.send(url.Values{"stick": {s.key}, "aktion": {"sichern"}})
	if v := s.wait("fehler"); !strings.Contains(v.Text, "nichts zu sichern") {
		t.Errorf("%+v", v)
	}
	if got := s.now2(""); !strings.Contains(got, "Aktuell/Fotos/1.jpg=eins") {
		t.Errorf("Sicherung angefasst: %s", got)
	}
}

func TestBackupNoSpace(t *testing.T) {
	s := saveSetup(t)
	s.put("Fotos/1.jpg", "eins")
	s.a.usb.room = func() uint64 { return saveReserve }
	s.plug()
	s.send(url.Values{"stick": {s.key}, "aktion": {"sicherung"}})
	if v := s.wait("fehler"); !strings.Contains(v.Text, "zu wenig Platz") || s.now2("Aktuell") != "" {
		t.Errorf("%+v", v)
	}
	if b, _ := s.a.dev.get().backup("AB-12"); !b.Last.IsZero() {
		t.Error("gilt als gesichert")
	}
}

func TestBackupStopAndResume(t *testing.T) {
	s := saveSetup(t)
	for _, n := range []string{"1", "2", "3", "4", "5", "6"} {
		s.put("Fotos/"+n+".jpg", strings.Repeat(n, 1000))
	}
	s.a.usb.slow = 60 * time.Millisecond
	s.plug()
	s.send(url.Values{"stick": {s.key}, "aktion": {"sicherung"}})
	for range 500 {
		if v := s.a.usb.views(); len(v) == 1 && strings.HasPrefix(v[0].Text, "Datei 3 ") {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	s.send(url.Values{"stick": {s.key}, "aktion": {"stopp"}})
	if v := s.wait("gestoppt"); !v.Saving || !v.Here {
		t.Errorf("%+v", v)
	}
	if got := s.now2(""); strings.Contains(got, ".teil") || strings.Contains(got, "6.jpg") {
		t.Errorf("nach dem Anhalten: %s", got)
	}
	s.a.usb.slow = 0
	if v := s.act("kopieren"); !strings.Contains(v.Text, "schon da") {
		t.Errorf("fängt von vorn an: %+v", v)
	}
	if got := s.now2("Aktuell"); strings.Count(got, ".jpg=") != 6 || strings.Contains(got, ".teil") {
		t.Errorf("Aktuell: %s", got)
	}
}

func TestBackupCaseAndUnreadable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("nur auf Linux unterscheiden sich Groß- und Kleinschreibung")
	}
	s := saveSetup(t)
	s.put("Fotos/a.jpg", "klein")
	s.put("Fotos/A.jpg", "GROSS")
	s.put("Fotos/geheim/x.jpg", "x")
	s.plug()
	s.send(url.Values{"stick": {s.key}, "aktion": {"sicherung"}})
	if v := s.wait("fehler"); !strings.Contains(v.Text, "1 Datei fehlt in der Sicherung: ") || !strings.Contains(v.Text, "groß oder klein") {
		t.Errorf("%+v", v)
	}
	if os.Geteuid() == 0 {
		return // root darf alles lesen
	}
	dir := filepath.Join(s.data, "Fotos/geheim")
	os.Chmod(dir, 0)
	defer os.Chmod(dir, 0o755)
	os.Remove(filepath.Join(s.data, "Fotos/A.jpg"))
	s.send(url.Values{"stick": {s.key}, "aktion": {"kopieren"}})
	time.Sleep(20 * time.Millisecond)
	if v := s.wait("fehler"); !strings.Contains(v.Text, "geheim") {
		t.Errorf("%+v", v)
	}
	if got := s.now2(""); !strings.Contains(got, "Aktuell/Fotos/geheim/x.jpg=x") {
		t.Errorf("Unlesbares gilt als gelöscht: %s", got)
	}
}

func TestBackupReminder(t *testing.T) {
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.Local)
	day := 24 * time.Hour
	set := settings{Backups: []backupDisk{{UUID: "a", Since: now.Add(-90 * day), Last: now.Add(-40 * day)}}}
	if p := backupProblems(set, now); len(p) != 1 || !strings.Contains(p[0], "40 Tage") {
		t.Error(p)
	}
	set.Backups = append(set.Backups, backupDisk{UUID: "b", Since: now.Add(-3 * day)})
	if p := backupProblems(set, now); len(p) != 0 {
		t.Error("eine zweite, frische Platte zählt nicht:", p)
	}
	if backupProblems(settings{}, now) != nil {
		t.Error("mahnt ohne Sicherungsplatte")
	}
	for d, want := range map[time.Duration]string{0: "heute um 12:00", day: "gestern", 5 * day: "vor 5 Tagen"} {
		if got := ago(now.Add(-d), now); got != want {
			t.Errorf("%q statt %q", got, want)
		}
	}
}

func TestBackupForget(t *testing.T) {
	s := saveSetup(t)
	s.put("Fotos/1.jpg", "eins")
	s.plug()
	s.act("sicherung")
	if loc := s.send(url.Values{"stick": {s.key}, "aktion": {"nie"}}); strings.Contains(loc, "fehler=") {
		t.Log(loc)
	}
	s.a.dev.change(func(set *settings) { set.USBSkip, set.Backups = nil, nil })
	s.a.usb.unsave("AB-12")
	s.plug()
	if v := usbWait(t, s.a, "bereit"); v.Save {
		t.Errorf("%+v", v)
	}
	if !slices.Contains(strings.Fields(s.now2("Aktuell")), "Fotos/1.jpg=eins") {
		t.Error("Sicherung beim Vergessen gelöscht")
	}
}
