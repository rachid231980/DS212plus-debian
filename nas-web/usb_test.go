package main

import (
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

var stickTime = time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)

func stick(files ...string) fstest.MapFS {
	m := fstest.MapFS{}
	for _, f := range files {
		name, text, _ := strings.Cut(f, "=")
		m[name] = &fstest.MapFile{Data: []byte(text), ModTime: stickTime, Mode: 0o644}
	}
	return m
}

type fakeUSB struct {
	devs  []usbDev
	src   fs.FS
	calls []string
}

func usbSetup(t *testing.T) (*app, *fakeUSB, string, func(url.Values) string) {
	a, h, c, data := setup(t)
	f := &fakeUSB{}
	a.usb.list = func() ([]usbDev, error) { return f.devs, nil }
	a.usb.mount = stickMount(f)
	a.usb.free = func() uint64 { return 10 << 30 }
	a.usb.now = func() time.Time { return time.Date(2026, 12, 28, 9, 0, 0, 0, time.Local) }
	return a, f, data, func(v url.Values) string { return post(h, c, "/usb", v) }
}

func stickMount(f *fakeUSB) func(usbDev) (fs.FS, func(), error) {
	return func(usbDev) (fs.FS, func(), error) {
		f.calls = append(f.calls, "ein")
		return f.src, func() { f.calls = append(f.calls, "aus") }, nil
	}
}

func usbWait(t *testing.T, a *app, phase string) usbView {
	t.Helper()
	var last []usbView
	for range 500 {
		if last = a.usb.views(); len(last) == 1 && last[0].Phase == phase {
			return last[0]
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("nicht %s: %+v", phase, last)
	return usbView{}
}

func plug(a *app, f *fakeUSB, key string, src fs.FS) {
	f.devs = nil
	a.usb.scan(true)
	f.devs, f.src = []usbDev{{Key: key, Dev: "/dev/sdc1", Name: "KAMERA", UUID: "AB-12", FS: "exfat"}}, src
	a.usb.scan(true)
}

func tree(dir string) string {
	var list []string
	filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			b, _ := os.ReadFile(p)
			rel, _ := filepath.Rel(dir, p)
			list = append(list, filepath.ToSlash(rel)+"="+string(b))
		}
		return nil
	})
	return strings.Join(list, " ")
}

func TestUSBCopy(t *testing.T) {
	a, f, data, _ := usbSetup(t)
	src := stick("DCIM/a.jpg=A", "DCIM/b.jpg=BB", "leer.txt=", ".versteckt=x", "System Volume Information/y=y", "DCIM/._a.jpg=m",
		"DCIM/@eaDir/a.jpg/SYNOPHOTO_THUMB_XL.jpg=t", "#recycle/alt.jpg=r")
	src["link"] = &fstest.MapFile{Data: []byte("DCIM/a.jpg"), Mode: fs.ModeSymlink | 0o777}
	plug(a, f, "1", src)
	v := usbWait(t, a, "fertig")
	day := filepath.Join(data, "Import", "2026-12-28")
	if got := tree(filepath.Join(data, "Import")); got != "2026-12-28/DCIM/a.jpg=A 2026-12-28/DCIM/b.jpg=BB 2026-12-28/leer.txt=" {
		t.Errorf("kopiert: %s", got)
	}
	if info, _ := os.Stat(filepath.Join(day, "DCIM", "a.jpg")); !info.ModTime().Equal(stickTime) {
		t.Errorf("Aufnahmezeit verloren: %v", info.ModTime())
	}
	if !strings.HasPrefix(v.Text, "3 Dateien kopiert, 2 versteckte ausgelassen.") || v.Target != "Import/2026-12-28" || !slices.Equal(f.calls, []string{"ein", "aus"}) {
		t.Errorf("%+v %v", v, f.calls)
	}
	// Verschoben und an einem anderen Tag wieder eingesteckt: nur das Neue.
	os.Rename(day, filepath.Join(data, "Fotos"))
	a.usb.now = func() time.Time { return time.Date(2026, 12, 29, 9, 0, 0, 0, time.Local) }
	src["DCIM/c.jpg"] = &fstest.MapFile{Data: []byte("C"), ModTime: stickTime}
	plug(a, f, "2", src)
	if v = usbWait(t, a, "fertig"); !strings.HasPrefix(v.Text, "1 Datei kopiert, 3 schon früher") || !v.Again {
		t.Errorf("%+v", v)
	}
	if got := tree(filepath.Join(data, "Import")); got != "2026-12-29/DCIM/c.jpg=C" {
		t.Errorf("zweites Mal: %s", got)
	}
	if err := a.usb.action("2", "alles"); err != nil {
		t.Fatal(err)
	}
	usbWait(t, a, "fertig")
	if got := tree(filepath.Join(data, "Import")); strings.Count(got, "=") != 4 || strings.Contains(got, "(2)") {
		t.Errorf("alles nochmal: %s", got)
	}
}

func TestUSBPick(t *testing.T) {
	a, f, data, send := usbSetup(t)
	token, _ := a.auth.check(testPw)
	h, c := a.routes(), a.auth.cookie(token, 60)
	src := stick("Fotos/2019/a.jpg=A", "Fotos/2019/.alt/x=x", "Fotos/2020/b.jpg=B", "Fotos/2020/.picasaoriginals/b.jpg=O", "Filme/f.mkv=F", "lose #1.txt=L", ".versteckt=x", "$RECYCLE.BIN/y=y")
	f.src, f.devs = src, []usbDev{{Key: "/dev/sdd1#7", Dev: "/dev/sdd1", Name: "Backup", UUID: "U1", FS: "exfat", Size: 500e9}}
	a.usb.scan(true)
	if v := usbWait(t, a, "bereit"); !v.Pick {
		t.Errorf("keine Auswahl angeboten: %+v", v)
	}
	page := func(dir string) string {
		return do(h, c, "GET", "/usb/auswahl?"+url.Values{"stick": {"/dev/sdd1#7"}, "pfad": {dir}}.Encode(), "", nil).Body.String()
	}
	if s := page(""); !strings.Contains(s, `value="Fotos"`) || !strings.Contains(s, `value="lose #1.txt"`) || !strings.Contains(s, "stick=%2fdev%2fsdd1%237&amp;pfad=Filme") ||
		strings.Contains(s, "versteckt") || strings.Contains(s, "RECYCLE") || strings.Contains(s, "2019") {
		t.Errorf("Auswahl: %s", s)
	}
	if s := page("Fotos"); !strings.Contains(s, `value="Fotos/2019"`) || strings.Contains(s, "Filme") {
		t.Errorf("Unterordner: %s", s)
	}
	if tree(data) != "" {
		t.Error("Ansehen hat schon kopiert")
	}
	pick := func(paths ...string) string {
		return send(url.Values{"stick": {"/dev/sdd1#7"}, "von": {"Fotos"}, "aktion": {"auswahl"}, "pfad": paths})
	}
	for _, bad := range [][]string{nil, {"."}, {"../x"}, {"/etc"}, {""}, {"Fotos", "Fotos/.."}} {
		if loc := pick(bad...); !strings.HasPrefix(loc, "/usb/auswahl?") || !strings.Contains(loc, "fehler=") || !strings.Contains(loc, "pfad=Fotos") {
			t.Errorf("%q angenommen: %s", bad, loc)
		}
	}
	if loc := pick("Fotos/2019", "lose #1.txt"); strings.Contains(loc, "fehler=") {
		t.Fatal(loc)
	}
	v := usbWait(t, a, "fertig")
	if got := tree(data); got != "Import/2026-12-28/Fotos/2019/a.jpg=A Import/2026-12-28/lose #1.txt=L" {
		t.Errorf("kopiert: %s", got)
	}
	if !strings.Contains(v.Title, "Auswahl") || !v.Pick || !strings.HasPrefix(v.Text, "2 Dateien kopiert, 1 versteckte ausgelassen") {
		t.Errorf("%+v", v)
	}
	// Danach alles: nur der Rest kommt dazu.
	pick("Fotos", "Filme", "lose #1.txt")
	if v = usbWait(t, a, "fertig"); !strings.HasPrefix(v.Text, "3 Dateien kopiert, 2 schon früher") {
		t.Errorf("%+v", v)
	}
	if !strings.Contains(tree(data), "2020/.picasaoriginals/b.jpg=O") {
		t.Error("Originale von Picasa fehlen")
	}
	// Was es nicht mehr gibt, wird gemeldet und nicht verschwiegen.
	pick("weg")
	if v = usbWait(t, a, "fehler"); !strings.Contains(v.Text, "1 Datei nicht lesbar: weg") {
		t.Errorf("%+v", v)
	}
}

func TestUSBPickBusy(t *testing.T) {
	a, f, data, send := usbSetup(t)
	a.usb.slow = 30 * time.Millisecond
	files := []string{"Rest/z=9"}
	for _, n := range "abcdefgh" {
		files = append(files, "Fotos/"+string(n)+"="+string(n))
	}
	f.src, f.devs = stick(files...), []usbDev{{Key: "1", Name: "X", UUID: "U", FS: "exfat", Size: 500e9}}
	a.usb.scan(true)
	send(url.Values{"stick": {"1"}, "aktion": {"auswahl"}, "pfad": {"Fotos"}})
	usbWait(t, a, "laeuft")
	if _, err := a.usb.browse("1", "."); err == nil {
		t.Error("Auswahl während des Kopierens")
	}
	send(url.Values{"stick": {"1"}, "aktion": {"stopp"}})
	usbWait(t, a, "gestoppt")
	a.usb.slow = 0
	a.usb.action("1", "kopieren") // weiter, aber nur mit der Auswahl
	usbWait(t, a, "fertig")
	if got := tree(data); strings.Count(got, "=") != 8 || strings.Contains(got, "Rest") {
		t.Errorf("Fortsetzen: %s", got)
	}
	f.devs = nil
	a.usb.scan(true)
	if _, err := a.usb.browse("1", "."); err == nil {
		t.Error("Auswahl ohne Gerät")
	}
}

func TestUSBNeverOverwrites(t *testing.T) {
	a, f, data, _ := usbSetup(t)
	day := filepath.Join(data, "Import", "2026-12-28")
	os.MkdirAll(day, 0o755)
	write(t, filepath.Join(day, "a.jpg"), "alt")
	write(t, filepath.Join(data, "Import", ".usb-teil"), "halb")
	plug(a, f, "1", stick("a.jpg=neu"))
	usbWait(t, a, "fertig")
	if got := tree(filepath.Join(data, "Import")); got != "2026-12-28/a (2).jpg=neu 2026-12-28/a.jpg=alt" {
		t.Error(got)
	}
}

func TestUSBNoSpace(t *testing.T) {
	a, f, data, _ := usbSetup(t)
	a.usb.free = func() uint64 { return usbReserve }
	plug(a, f, "1", stick("a=1"))
	if v := usbWait(t, a, "fehler"); !strings.Contains(v.Text, "zu wenig Platz") || tree(data) != "" {
		t.Errorf("%+v %s", v, tree(data))
	}
}

// badFS: Dateien mit „kaputt“ im Namen lassen sich nicht lesen.
type badFS struct{ fs.FS }

type badFile struct{ fs.File }

func (badFile) Read([]byte) (int, error) { return 0, errors.New("E/A-Fehler") }

func (b badFS) Open(name string) (fs.File, error) {
	f, err := b.FS.Open(name)
	if err == nil && strings.Contains(name, "kaputt") {
		return badFile{f}, nil
	}
	return f, err
}

func TestUSBReadErrors(t *testing.T) {
	a, f, data, _ := usbSetup(t)
	plug(a, f, "1", badFS{stick("a=1", "kaputt=2", "z=3")})
	v := usbWait(t, a, "fehler")
	if !strings.Contains(v.Text, "2 Dateien kopiert") || !strings.Contains(v.Text, "1 Datei nicht lesbar: kaputt") || strings.Contains(v.Text, "abziehen") {
		t.Errorf("%+v", v)
	}
	if got := tree(filepath.Join(data, "Import")); got != "2026-12-28/a=1 2026-12-28/z=3" {
		t.Error(got)
	}
	// Weiter kopieren holt nur das Fehlende.
	f.src = stick("a=1", "kaputt=2", "z=3")
	a.usb.action("1", "kopieren")
	if v = usbWait(t, a, "fertig"); !strings.HasPrefix(v.Text, "1 Datei kopiert, 2 schon früher") {
		t.Errorf("%+v", v)
	}
	plug(a, f, "2", badFS{stick("kaputt1=1", "kaputt2=2", "kaputt3=3", "kaputt4=4", "kaputt5=5", "kaputt6=6", "z=neu")})
	if v = usbWait(t, a, "fehler"); !strings.Contains(v.Text, "abgezogen oder ist defekt") {
		t.Errorf("%+v", v)
	}
}

func TestUSBStopAndSkip(t *testing.T) {
	a, f, data, send := usbSetup(t)
	a.usb.slow = 30 * time.Millisecond
	src := stick("a=1", "b=2", "c=3", "d=4", "e=5", "f=6", "g=7", "h=8")
	plug(a, f, "1", src)
	usbWait(t, a, "laeuft")
	send(url.Values{"stick": {"1"}, "aktion": {"stopp"}})
	usbWait(t, a, "gestoppt")
	if got := tree(filepath.Join(data, "Import")); strings.Contains(got, "h=8") || strings.Contains(got, ".usb-teil") {
		t.Errorf("nicht sauber angehalten: %s", got)
	}
	a.usb.slow = 0
	send(url.Values{"stick": {"1"}, "aktion": {"kopieren"}})
	usbWait(t, a, "fertig")
	if got := tree(filepath.Join(data, "Import")); strings.Count(got, "=") != 8 {
		t.Errorf("Fortsetzen: %s", got)
	}
	send(url.Values{"stick": {"1"}, "aktion": {"nie"}})
	plug(a, f, "2", stick("neu=1"))
	if len(a.usb.views()) != 0 || strings.Contains(tree(data), "neu=1") {
		t.Error("gesperrtes Gerät wurde beachtet")
	}
	for _, bad := range []url.Values{{"stick": {"9"}, "aktion": {"kopieren"}}, {"aktion": {"stopp"}}} {
		if loc := send(bad); !strings.Contains(loc, "fehler=") {
			t.Errorf("angenommen: %v", bad)
		}
	}
}

func TestUSBOnlyOnPlug(t *testing.T) {
	a, f, data, _ := usbSetup(t)
	f.src = stick("a=1")
	f.devs = []usbDev{{Key: "1", Name: "X", FS: "vfat"}}
	a.usb.scan(false) // steckt schon beim Start
	usbWait(t, a, "bereit")
	a.usb.scan(true) // anderes Gerät kommt oder geht
	usbWait(t, a, "bereit")
	a.dev.change(func(s *settings) { s.USBOff = true })
	plug(a, f, "2", f.src)
	usbWait(t, a, "bereit")
	f.devs = []usbDev{{Key: "3", Name: "X", FS: "crypto_LUKS"}}
	a.usb.scan(true)
	usbWait(t, a, "fremd")
	if err := a.usb.action("3", "kopieren"); err == nil {
		t.Error("fremdes Dateisystem angenommen")
	}
	f.devs = nil
	a.usb.scan(true)
	if len(a.usb.views()) != 0 || tree(data) != "" {
		t.Error("Karte bleibt nach dem Abziehen oder es wurde kopiert")
	}
}

func TestParseLsblk(t *testing.T) {
	out := `{"blockdevices":[
	{"path":"/dev/sda","type":"disk","tran":"sata","fstype":"ext4","size":9,"mountpoint":null},
	{"path":"/dev/sdb","type":"disk","tran":"usb","size":9,"mountpoint":null,"children":[{"path":"/dev/sdb1","type":"part","fstype":"vfat","size":9,"mountpoint":"/boot"},{"path":"/dev/sdb2","type":"part","fstype":"ext4","size":9,"mountpoint":null}]},
	{"path":"/dev/sdc","type":"disk","tran":"usb","size":9,"mountpoint":null,"children":[
	  {"path":"/dev/sdc1","type":"part","fstype":"vfat","label":"EFI","size":9,"mountpoint":null,"parttype":"C12A7328-F81F-11D2-BA4B-00A0C93EC93B"},
	  {"path":"/dev/sdc2","type":"part","fstype":null,"size":9,"mountpoint":null},
	  {"path":"/dev/sdc3","type":"part","fstype":"exfat","label":"Fotos","uuid":"U1","size":9,"mountpoint":null}]},
	{"path":"/dev/sdd","type":"disk","tran":"usb","fstype":"vfat","label":null,"size":9,"mountpoint":null},
	{"path":"/dev/sde","type":"disk","tran":"usb","size":0,"mountpoint":null}]}`
	list, err := parseLsblk([]byte(out), func(d string) string { return "7" })
	if err != nil || len(list) != 2 || list[0].Key != "/dev/sdc3#7" || list[0].Name != "Fotos" || list[1].Dev != "/dev/sdd" || list[1].Name != "USB-Stick" {
		t.Errorf("%v %+v", err, list)
	}
	for fsType := range usbFS {
		if got := strings.Join(mountArgs(usbDev{Dev: "/dev/sdd", FS: fsType}), " "); !strings.HasPrefix(got, "-t "+fsType+" -o ro,nosuid,nodev,noexec") {
			t.Error(got)
		}
	}
}

// Echte Ausgabe von lsblk 2.38 (Debian 12) mit genau diesen Spalten.
func TestParseLsblkReal(t *testing.T) {
	out := `{"blockdevices": [{"name": "sdc", "path": "/dev/sdc", "type": "disk", "tran": null, "fstype": "swap", "label": null, "uuid": "7eec7e0e-4b70-4d84-aefc-9c598a010770", "size": 4294971392, "mountpoint": "[SWAP]", "parttype": null}, {"name": "sde", "path": "/dev/sde", "type": "disk", "tran": "usb", "fstype": null, "label": null, "uuid": null, "size": 322122547200, "mountpoint": null, "parttype": null, "children": [{"name": "sde1", "path": "/dev/sde1", "type": "part", "tran": null, "fstype": "ext4", "label": "1.42.6-4493", "uuid": "b56282fd-4feb-4a31-b38d-6219a61ca0bd", "size": 322121498624, "mountpoint": null, "parttype": "0x83"}]}]}`
	seq := func(string) string { return "43" }
	want := usbDev{Key: "/dev/sde1#43", Dev: "/dev/sde1", Name: "1.42.6-4493", UUID: "b56282fd-4feb-4a31-b38d-6219a61ca0bd", FS: "ext4", Size: 322121498624}
	if list, err := parseLsblk([]byte(out), seq); err != nil || len(list) != 1 || list[0] != want {
		t.Errorf("%v %+v", err, list)
	}
	if !strings.HasPrefix(lsblkCols, "NAME,") {
		t.Error("ohne NAME liefert lsblk keinen Baum")
	}
	if _, err := parseLsblk([]byte(`{"blockdevices":[{"path":"/dev/sde","type":"disk","tran":"usb","size":9},{"path":"/dev/sde1","type":"part","tran":null,"size":9}]}`), seq); err == nil {
		t.Error("flache Liste nicht bemerkt")
	}
}
