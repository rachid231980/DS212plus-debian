//go:build linux

package main

import (
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// Läuft nur von Hand auf dem NAS: NAS_DEV=/dev/loop9 NAS_FS=exfat unshare -m ./nas-test -test.run Real
func TestBackupReal(t *testing.T) {
	dev, kind := os.Getenv("NAS_DEV"), os.Getenv("NAS_FS")
	if dev == "" {
		t.Skip("braucht ein Übungsgerät")
	}
	s := saveSetup(t)
	s.a.usb.open, s.a.usb.mount = usbOpenRW, usbOpen
	s.a.usb.room = func() uint64 { return diskUsage(usbMount).Free() }
	s.a.usb.list = func() ([]usbDev, error) { return s.f.devs, nil }
	plug := func() {
		s.plug()
		s.f.devs[0].Dev, s.f.devs[0].FS = dev, kind
		s.a.usb.mu.Lock()
		for _, j := range s.a.usb.jobs {
			j.Dev, j.FS = dev, kind
		}
		s.a.usb.mu.Unlock()
	}
	s.put("Fotos/Käse & Öl – 100%.jpg", "umlaut")
	s.put("Fotos/日本 😀.jpg", "zeichen")
	s.put("Fotos/groß.bin", strings.Repeat("0123456789abcdef", 1<<20))
	s.put("Import/BILDER/1.jpg", "eins")
	odd := time.Date(2026, 7, 1, 12, 0, 1, 999e6, time.UTC)
	os.Chtimes(filepath.Join(s.data, "Import/BILDER/1.jpg"), odd, odd)
	plug()
	began := time.Now()
	v := s.act("sicherung")
	t.Logf("%s: %s in %v", kind, v.Text, time.Since(began).Round(100*time.Millisecond))
	look := func() string {
		src, leave, err := usbOpen(usbDev{Dev: dev, FS: kind})
		if err != nil {
			t.Fatal(err)
		}
		defer leave()
		var list []string
		fs.WalkDir(src, saveDir, func(p string, e fs.DirEntry, err error) error {
			if err == nil && !e.IsDir() && !strings.HasSuffix(p, "Lies mich.txt") {
				b, _ := fs.ReadFile(src, p)
				list = append(list, strings.TrimPrefix(p, saveDir+"/")+"="+string(b[:min(len(b), 8)]))
			}
			return nil
		})
		return strings.Join(list, " ")
	}
	if got := look(); got != "Aktuell/Fotos/Käse & Öl – 100%.jpg=umlaut Aktuell/Fotos/groß.bin=01234567 Aktuell/Fotos/日本 😀.jpg=zeichen Aktuell/Import/BILDER/1.jpg=eins" {
		t.Errorf("%s", got)
	}
	if v := s.act("sichern"); !strings.HasPrefix(v.Text, "Alles war schon gesichert") {
		t.Errorf("Datum passt nach dem Schreiben nicht mehr: %+v", v)
	}
	s.put("Fotos/Käse & Öl – 100%.jpg", "neu")
	os.Rename(filepath.Join(s.data, "Import/BILDER"), filepath.Join(s.data, "BILDER"))
	if v := s.act("sichern"); !strings.Contains(v.Text, "1 Datei gesichert, 1 verschoben, 2 schon da") {
		t.Errorf("%+v", v)
	}
	if got := look(); !strings.Contains(got, "Aktuell/BILDER/1.jpg=eins") || !strings.Contains(got, "Alte Stände/2027-01-02 2015/Fotos/Käse & Öl – 100%.jpg=umlaut") || !strings.Contains(got, "Aktuell/Fotos/Käse & Öl – 100%.jpg=neu") {
		t.Errorf("%s", got)
	}
	if !strings.HasPrefix(kind, "ext") {
		s.put("Fotos/a:b?.jpg", "geht unter Windows nicht")
		s.send(url.Values{"stick": {s.key}, "aktion": {"sichern"}})
		if v := s.wait("fehler"); !strings.Contains(v.Text, "1 Datei fehlt in der Sicherung: ") {
			t.Errorf("%+v", v)
		} else {
			t.Log(v.Text)
		}
	}
}

// Ohne dropCache läse die Prüfung nur den Arbeitsspeicher.
func TestDropCacheReal(t *testing.T) {
	if os.Getenv("NAS_DEV") == "" {
		t.Skip("braucht das NAS")
	}
	f, err := os.CreateTemp(t.TempDir(), "x")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	const size = 8 << 20
	f.Write(make([]byte, size))
	f.Sync()
	resident := func() (n int) {
		m, err := syscall.Mmap(int(f.Fd()), 0, size, syscall.PROT_READ, syscall.MAP_SHARED)
		if err != nil {
			t.Fatal(err)
		}
		defer syscall.Munmap(m)
		vec := make([]byte, size/os.Getpagesize())
		nr := map[string]uintptr{"arm": 219, "amd64": 27}[runtime.GOARCH]
		if _, _, e := syscall.Syscall(nr, uintptr(unsafe.Pointer(&m[0])), size, uintptr(unsafe.Pointer(&vec[0]))); e != 0 {
			t.Fatal(e)
		}
		for _, b := range vec {
			n += int(b & 1)
		}
		return n
	}
	before := resident()
	dropCache(f)
	if after := resident(); before == 0 || after != 0 {
		t.Errorf("vorher %d Seiten im Speicher, danach %d", before, after)
	} else {
		t.Logf("vorher %d Seiten im Speicher, danach 0", before)
	}
}
