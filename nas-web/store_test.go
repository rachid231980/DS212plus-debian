package main

import (
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParseMounts(t *testing.T) {
	info := `25 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw
40 25 9:127 / /srv/nas rw,noatime shared:2 - ext4 /dev/md127 rw
41 40 8:33 / /srv/nas/Filme rw,noatime shared:3 - ext4 /dev/sdc1 rw,errors=remount-ro
42 40 8:49 / /srv/nas/Meine\040Übung rw,noatime shared:4 - ext4 /dev/sdd1 ro,errors=remount-ro
43 40 8:65 / /srv/nas/Alt ro,noatime shared:5 - fuseblk /dev/sde1 rw,user_id=0
44 40 8:81 / /srv/nas/Fotos/Tief rw - ext4 /dev/sdf1 rw
45 25 8:97 / /srv/nas2 rw - ext4 /dev/sdg1 rw
kaputt`
	got := parseMounts(info, "/srv/nas/", func(dev string) bool { return dev == "8:65" })
	want := map[string]mounted{"Filme": {}, "Meine Übung": {RO: true}, "Alt": {RO: true, Gone: true}}
	if len(got) != len(want) {
		t.Fatalf("%+v", got)
	}
	for name, m := range want {
		if got[name] != m {
			t.Errorf("%s: %+v", name, got[name])
		}
	}
	for fsType, opt := range map[string]string{"ext4": "noexec,errors=remount-ro", "exfat": "noexec,uid=7,gid=8,umask=0002", "vfat": "umask=0002,utf8", "ntfs": "umask=0002,windows_names"} {
		args := storeArgs(usbDev{Dev: "/dev/sdc1", FS: fsType}, "/srv/nas/-x", 7, 8)
		if s := strings.Join(args, " "); !strings.Contains(s, "--type="+fsType+" --options=rw,noatime,nosuid,nodev,") || !strings.HasSuffix(s, opt+" -- /dev/sdc1 /srv/nas/-x") {
			t.Error(s)
		}
	}
	for label, want := range map[string]string{"FILME": "FILME", "1.42.6-4493": "Externe Platte", "USB-Stick": "Externe Platte", "a/b": "Externe Platte", "print$": "Externe Platte"} {
		if got := storeName(label); got != want {
			t.Errorf("%s: %s", label, got)
		}
	}
}

type fakeDisk struct {
	a     *app
	f     *fakeUSB
	h     http.Handler
	c     *http.Cookie
	data  string
	calls []string // Samba und Dienste
	seq   int
}

func (d *fakeDisk) store(v ...string) string {
	form := url.Values{}
	for _, x := range v {
		k, val, _ := strings.Cut(x, "=")
		form.Set(k, val)
	}
	return post(d.h, d.c, "/speicher", form)
}

func (d *fakeDisk) page(p string) string { return do(d.h, d.c, "GET", p, "", nil).Body.String() }

// plug steckt die Platte ein. Ist sie schon eingerichtet, kommt sie von selbst zurück.
func (d *fakeDisk) plug(name string) string {
	d.seq++
	key := "platte" + string(rune('0'+d.seq))
	d.f.devs = []usbDev{{Key: key, Dev: "/dev/sdc1", Name: name, UUID: "F1", FS: "ext4", Size: 2000e9}}
	d.a.usb.scan(true)
	return key
}

func (d *fakeDisk) conf() string {
	b, _ := os.ReadFile(filepath.Join(d.a.samba.dir, "nas-web-shares.conf"))
	tv, _ := os.ReadFile(d.a.tvConf)
	return string(b) + string(tv)
}

func diskSetup(t *testing.T) *fakeDisk {
	a, h, c, data := setup(t)
	d := &fakeDisk{a: a, f: &fakeUSB{}, h: h, c: c, data: data}
	a.usb.list = func() ([]usbDev, error) { return d.f.devs, nil }
	a.stores.pause = 0
	a.samba.exec = func(_, name string, args ...string) error {
		d.calls = append(d.calls, name+" "+strings.Join(args, " "))
		return nil
	}
	a.dev.exec = func(name string, args ...string) error { return a.samba.exec("", name, args...) }
	os.MkdirAll(filepath.Join(a.stores.demoDir, "Serien"), 0o755)
	write(t, filepath.Join(a.stores.demoDir, "Zelt.mkv"), "film")
	return d
}

func TestStoreAdopt(t *testing.T) {
	d := diskSetup(t)
	os.Mkdir(filepath.Join(d.data, "Fotos"), 0o755)
	key := d.plug("FILME")
	v := usbWait(t, d.a, "bereit") // so große Platten fragen immer
	if v.Store != "FILME" || !strings.Contains(v.Text, "1,8 TB. ") || !strings.Contains(d.page("/system"), "Als Speicher verwenden") {
		t.Errorf("%+v", v)
	}
	for _, bad := range []string{"", ".x", "a/b", "Fotos", "global", "x\ny", "print$"} {
		if loc := d.store("aktion=verwenden", "stick="+key, "name="+bad); !strings.Contains(loc, "fehler=") || len(d.a.stores.list()) != 0 {
			t.Errorf("Name %q angenommen: %s", bad, loc)
		}
	}
	if loc := d.store("aktion=verwenden", "stick=weg", "name=Filme"); !strings.Contains(loc, "fehler=") {
		t.Error("fremder Stick angenommen")
	}
	// Lässt sich die Platte nicht einhängen, bleibt nichts zurück.
	attach := d.a.stores.attach
	d.a.stores.attach = func(usbDev, string) error {
		os.Mkdir(filepath.Join(d.data, "Filme"), 0o755)
		return errors.New("kaputt")
	}
	if loc := d.store("aktion=verwenden", "stick="+key, "name=Filme"); !strings.Contains(loc, "nicht öffnen") || len(d.a.stores.list()) != 0 || exists(filepath.Join(d.data, "Filme")) {
		t.Errorf("Rest nach Fehler: %s", loc)
	}
	// Eingehängt, aber in diesem Dienst nicht zu sehen: Auch das darf nicht als gelungen gelten.
	mounts, detach, detached := d.a.stores.mounts, d.a.stores.detach, false
	d.a.stores.attach = func(usbDev, string) error { return nil }
	d.a.stores.mounts = func() map[string]mounted { return nil }
	d.a.stores.detach = func(string, bool) error { detached = true; return nil }
	if loc := d.store("aktion=verwenden", "stick="+key, "name=Filme"); !strings.Contains(loc, "nicht öffnen") || !detached || len(d.a.stores.list()) != 0 {
		t.Errorf("unsichtbare Platte angenommen: %s", loc)
	}
	d.a.stores.attach, d.a.stores.mounts, d.a.stores.detach = attach, mounts, detach
	if loc := d.store("aktion=verwenden", "stick="+key, "name=Filme"); !strings.HasPrefix(loc, "/dateien?ok=") || !strings.Contains(loc, "pfad=Filme") {
		t.Fatal(loc)
	}
	if len(d.a.usb.views()) != 0 {
		t.Error("Karte bleibt stehen")
	}
	if b := d.page("/dateien?pfad=Filme"); !strings.Contains(b, "Zelt.mkv") || !strings.Contains(b, "Sicher entfernen") || !strings.Contains(b, "nicht gespiegelt") {
		t.Error("Ordnerseite")
	}
	if b := d.page("/dateien"); strings.Count(b, `class="mark"`) != 2 || !strings.Contains(b, "data-usb") || strings.Contains(b, "Nicht angeschlossen") {
		t.Error("USB-Zeichen fehlt")
	}
	if b := d.page("/zentrale"); !strings.Contains(b, "Externer Speicher") || !strings.Contains(b, "1,3 TB frei") {
		t.Error("Kontrollzentrum")
	}
	for _, target := range []string{"/loeschen", "/umbenennen"} {
		if loc := post(d.h, d.c, target, url.Values{"pfad": {"Filme"}, "name": {"Neu"}}); !strings.Contains(loc, "externe Platte") {
			t.Errorf("%s: %s", target, loc)
		}
	}
	d.a.usb.scan(true)
	if len(d.a.usb.views()) != 0 || !d.a.stores.online("Filme") {
		t.Error("nach erneutem Suchen")
	}
}

// Alles, was verschoben wird, muss auf derselben Platte bleiben.
func TestStoreFilesStayOnDisk(t *testing.T) {
	d := diskSetup(t)
	d.store("aktion=verwenden", "stick="+d.plug("X"), "name=Filme")
	disk := filepath.Join(d.data, "Filme")
	if err := d.a.saveFile("Filme/Serien/neu.mkv", "neu.mkv", strings.NewReader("N")); err != nil || exists(filepath.Join(d.data, uploadDir)) || !exists(filepath.Join(disk, uploadDir)) {
		t.Errorf("Hochladen: %v", err)
	}
	del := func(p string) string {
		loc := post(d.h, d.c, "/loeschen", url.Values{"pfad": {p}})
		id := query(t, loc, "rueckgaengig")
		if !trashRe.MatchString(id) || exists(filepath.Join(d.data, p)) || exists(filepath.Join(d.data, trashDir)) || !exists(filepath.Join(disk, extTrash, id)) {
			t.Fatalf("%s: %s", p, loc)
		}
		return id
	}
	back := func(id, want string) {
		t.Helper()
		post(d.h, d.c, "/papierkorb/zurueck", url.Values{"id": {id}})
		if !exists(filepath.Join(d.data, filepath.FromSlash(want))) {
			t.Errorf("%s nicht zurück", want)
		}
	}
	id := del("Filme/Serien/neu.mkv")
	if b := d.page("/papierkorb"); !strings.Contains(b, "aus Filme/Serien ·") {
		t.Error("Herkunft im Papierkorb")
	}
	back(id, "Filme/Serien/neu.mkv")
	id = del("Filme/Zelt.mkv")
	if b := d.page("/papierkorb"); !strings.Contains(b, "aus Filme ·") {
		t.Error("Herkunft ganz oben auf der Platte")
	}
	back(id, "Filme/Zelt.mkv")
	id = del("Filme/Serien/neu.mkv")
	os.Remove(filepath.Join(disk, "Serien"))
	back(id, "Filme/neu.mkv") // alter Ordner weg: oberste Ebene derselben Platte
	// Über das Netzwerk Gelöschtes
	os.MkdirAll(filepath.Join(disk, trashDir), 0o755)
	write(t, filepath.Join(disk, trashDir, "netz.mkv"), "n")
	if b := d.page("/papierkorb"); !strings.Contains(b, "netz.mkv") || exists(filepath.Join(d.data, trashDir)) {
		t.Error("Netzwerk-Papierkorb der Platte")
	}
	old := filepath.Join(disk, extTrash, "1767400000000000000", "inhalt")
	os.MkdirAll(old, 0o755)
	if n := d.a.purge(30, time.Now()); n != 1 || exists(old) {
		t.Errorf("Alte Einträge: %d", n)
	}
	post(d.h, d.c, "/papierkorb/leeren", url.Values{"sicher": {"ja"}})
	if exists(filepath.Join(disk, extTrash)) || !exists(filepath.Join(disk, "Zelt.mkv")) {
		t.Error("Leeren")
	}
}

func TestStoreEjectAndReturn(t *testing.T) {
	d := diskSetup(t)
	a := d.a
	os.Mkdir(filepath.Join(d.data, "Fotos"), 0o755)
	key := d.plug("X")
	d.store("aktion=verwenden", "stick="+key, "name=Filme")
	a.samba.addUser("anna", "geheim-123")
	if err := a.samba.setAccess(a.data, "anna", map[string]string{"Filme": readWrite, "Fotos": readOnly}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"Filme/Serien", "Fotos"} {
		post(d.h, d.c, "/fernseher", url.Values{"pfad": {p}, "an": {"ja"}})
	}
	state := func(want bool) {
		t.Helper()
		c := d.conf()
		if strings.Contains(c, "[Filme]") != want || strings.Contains(c, "/Filme/Serien\n") != want || !strings.Contains(c, "[Fotos]") || !strings.Contains(c, "/Fotos\n") {
			t.Errorf("Samba und Fernseher, Filme=%v: %s", want, c)
		}
		if exists(filepath.Join(d.data, "Filme")) != want || a.stores.online("Filme") != want {
			t.Errorf("Ordner da, erwartet %v", want)
		}
	}
	state(true)

	// Noch in Benutzung: Alles bleibt, wie es war.
	detach := a.stores.detach
	tries := 0
	a.stores.detach = func(string, bool) error {
		tries++
		if c := d.conf(); strings.Contains(c, "[Filme]") || strings.Contains(c, "Serien") || !slices.Contains(d.calls, "smbcontrol smbd close-share Filme") {
			t.Error("vor dem Aushängen nicht freigegeben")
		}
		if a.saveFile("Filme/x", "x", strings.NewReader("x")) == nil {
			t.Error("Hochladen während des Aushängens")
		}
		return errors.New("target is busy")
	}
	if loc := d.store("aktion=trennen", "name=Filme"); !strings.Contains(loc, "noch benutzt") || tries != 10 {
		t.Errorf("%s nach %d Versuchen", loc, tries)
	}
	state(true)

	a.stores.detach = detach
	if loc := d.store("aktion=trennen", "name=Filme"); !strings.Contains(loc, "jetzt abziehen") {
		t.Fatal(loc)
	}
	state(false)
	a.stores.grace = 0
	if p := a.stores.problems(time.Now().Add(time.Hour)); len(p) != 0 {
		t.Errorf("sicher entfernt ist kein Problem: %v", p)
	}
	// Nichts darf jetzt unter diesem Namen auf den internen Platten landen.
	if a.saveFile("Filme/x.mkv", "x.mkv", strings.NewReader("x")) == nil {
		t.Error("Hochladen ohne Platte")
	}
	for _, name := range []string{"Filme", "filme"} {
		if loc := post(d.h, d.c, "/ordner/neu", url.Values{"pfad": {"."}, "name": {name}}); !strings.Contains(loc, "fehler=") {
			t.Errorf("Ordner %s angelegt", name)
		}
	}
	if loc := post(d.h, d.c, "/umbenennen", url.Values{"pfad": {"Fotos"}, "name": {"Filme"}}); !strings.Contains(loc, "fehler=") {
		t.Error("umbenannt")
	}
	post(d.h, d.c, "/benutzer/neu", url.Values{"name": {"Filme"}, "passwort": {"geheim-123"}, "ordner": {"ja"}})
	state(false)
	for p, want := range map[string]string{"/dateien": "Sicher entfernt", "/dateien?pfad=Filme": "Wieder verbinden", "/freigaben": "Nicht angeschlossen", "/zentrale": "Sicher entfernt"} {
		if b := d.page(p); !strings.Contains(b, want) || !strings.Contains(b, "</html>") {
			t.Errorf("%s ohne „%s“", p, want)
		}
	}
	os.Mkdir(filepath.Join(d.data, "Alt"), 0o755)
	b := d.page("/dateien")
	b = b[strings.Index(b, `class="entries"`):]
	if x, y, z := strings.Index(b, ">Alt<"), strings.Index(b, ">Filme<"), strings.Index(b, ">Fotos<"); x < 0 || y < x || z < y {
		t.Errorf("Reihenfolge %d %d %d", x, y, z)
	}
	if w := do(d.h, d.c, "GET", "/dateien?pfad=Filme/Serien", "", nil); w.Code != 404 {
		t.Errorf("Unterordner ohne Platte: %d", w.Code)
	}
	// Steckt sie noch, kommt sie nicht von selbst zurück, auch wenn ein anderes Gerät kommt.
	a.usb.scan(true)
	state(false)
	if len(a.usb.views()) != 0 {
		t.Error("Kopierer bietet die Platte an")
	}
	if loc := d.store("aktion=verbinden", "name=Filme"); !strings.Contains(loc, "ok=") {
		t.Error(loc)
	}
	state(true)
	// Abziehen und wieder einstecken geht von selbst.
	d.store("aktion=trennen", "name=Filme")
	d.f.devs = nil
	a.usb.scan(true)
	if loc := d.store("aktion=verbinden", "name=Filme"); !strings.Contains(loc, "steckt nicht mehr") {
		t.Error(loc)
	}
	d.plug("X")
	state(true)
	if a.stores.list()[0].Out {
		t.Error("gilt noch als entfernt")
	}
}

func TestStorePulledOut(t *testing.T) {
	d := diskSetup(t)
	a := d.a
	d.store("aktion=verwenden", "stick="+d.plug("X"), "name=Filme")
	mounts, detach := a.stores.mounts, a.stores.detach
	lazy := false
	a.stores.mounts = func() map[string]mounted {
		on := mounts()
		if _, ok := on["Filme"]; ok {
			on["Filme"] = mounted{Gone: true}
		}
		return on
	}
	a.stores.detach = func(name string, l bool) error { lazy = l; return detach(name, l) }
	if a.stores.online("Filme") || a.saveFile("Filme/x", "x", strings.NewReader("x")) == nil {
		t.Error("abgezogene Platte gilt als da")
	}
	d.f.devs = nil
	a.usb.scan(true)
	if !lazy || exists(filepath.Join(d.data, "Filme")) {
		t.Error("nicht ausgehängt")
	}
	now := time.Now()
	if p := a.stores.problems(now.Add(time.Minute)); len(p) != 0 {
		t.Errorf("zu früh gemeldet: %v", p)
	}
	if p := a.stores.problems(now.Add(3 * time.Minute)); len(p) != 1 || !strings.Contains(p[0], "fehlt") {
		t.Errorf("fehlende Platte nicht gemeldet: %v", p)
	}
	// Liegt unter dem Namen inzwischen etwas auf den internen Platten, geht es nicht verloren.
	a.stores.mounts = func() map[string]mounted { return nil }
	os.Mkdir(filepath.Join(d.data, "Filme"), 0o755)
	write(t, filepath.Join(d.data, "Filme", "verirrt.txt"), "v")
	a.stores.attach = func(_ usbDev, name string) error {
		a.stores.mounts = func() map[string]mounted { return map[string]mounted{"Filme": {RO: true}} }
		return os.Rename(a.stores.demoDir, filepath.Join(d.data, name))
	}
	d.plug("X")
	if !exists(filepath.Join(d.data, "Filme (intern)", "verirrt.txt")) || !exists(filepath.Join(d.data, "Filme", "Zelt.mkv")) {
		t.Error("Datei verdeckt oder Platte nicht da")
	}
	if p := a.stores.problems(now); len(p) != 1 || !strings.Contains(p[0], "nur lesen") {
		t.Errorf("%v", p)
	}
}

func TestStoreForget(t *testing.T) {
	d := diskSetup(t)
	d.store("aktion=verwenden", "stick="+d.plug("X"), "name=Filme")
	d.a.samba.addUser("anna", "geheim-123")
	d.a.samba.setAccess(d.a.data, "anna", map[string]string{"Filme": readOnly})
	post(d.h, d.c, "/fernseher", url.Values{"pfad": {"Filme"}, "an": {"ja"}})
	if loc := d.store("aktion=vergessen", "name=Filme"); !strings.Contains(loc, "bestätigen") {
		t.Error("ohne Rückfrage")
	}
	d.store("aktion=vergessen", "name=Filme", "sicher=ja")
	if len(d.a.stores.list()) != 0 || len(d.a.samba.snapshot().Shares) != 0 || len(d.a.dev.get().TV) != 0 || strings.Contains(d.conf(), "Filme") {
		t.Errorf("Reste: %s", d.conf())
	}
	if !exists(filepath.Join(d.a.stores.demoDir, "Zelt.mkv")) {
		t.Error("Dateien auf der Platte fehlen")
	}
	if v := usbWait(t, d.a, "bereit"); v.Store == "" {
		t.Error("Platte wird nicht wieder angeboten")
	}
	for _, bad := range []string{"trennen", "verbinden", "vergessen", "x"} {
		if loc := d.store("aktion="+bad, "name=Filme", "sicher=ja"); !strings.Contains(loc, "fehler=") {
			t.Errorf("%s ohne Platte: %s", bad, loc)
		}
	}
}

func TestStoreOnlyForFitting(t *testing.T) {
	a, f, data, _ := usbSetup(t)
	// Kleine Sticks kopieren weiter von selbst.
	f.src, f.devs = stick("a=1"), []usbDev{{Key: "1", Name: "S", UUID: "A", FS: "exfat", Size: 128e9}}
	a.usb.scan(true)
	usbWait(t, a, "fertig")
	if !strings.Contains(tree(data), "a=1") {
		t.Error("nicht kopiert")
	}
	for _, dev := range []usbDev{{Key: "2", Name: "Mac", UUID: "B", FS: "hfsplus", Size: 500e9}, {Key: "3", Name: "Leer", FS: "exfat", Size: 500e9}} {
		f.devs = []usbDev{dev}
		a.usb.scan(true)
		if v := usbWait(t, a, "bereit"); v.Store != "" {
			t.Errorf("%s als Speicher angeboten", dev.Name)
		}
		if a.stores.adopt(dev, "Filme") == nil {
			t.Errorf("%s angenommen", dev.Name)
		}
	}
}
