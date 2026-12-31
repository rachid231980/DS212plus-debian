//go:build linux

package main

import (
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Ein 32-Bit-Programm kommt ohne O_LARGEFILE nur bis 2^31-1. NAS_BIG=5 nimmt 5 GB, damit auch 2^32 überschritten wird.
var bigSize = func() int64 {
	if os.Getenv("NAS_BIG") == "5" {
		return 5<<30 + 100
	}
	return 1<<31 + 100
}()

func bigFile(t *testing.T, p, end string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt([]byte(end), bigSize-int64(len(end))); err != nil { // belegt fast keinen Platz
		t.Fatal(err)
	}
	f.Close()
	os.Chtimes(p, stickTime, stickTime)
}

func bigEnd(t *testing.T, p string) string {
	t.Helper()
	f, err := os.Open(p)
	if err != nil {
		t.Error(err)
		return ""
	}
	defer f.Close()
	b := make([]byte, 4)
	f.ReadAt(b, bigSize-4)
	info, _ := f.Stat()
	if info.Size() != bigSize {
		t.Errorf("%s hat %d Bytes", p, info.Size())
	}
	return string(b)
}

func TestBigRoot(t *testing.T) {
	dir := t.TempDir()
	r, err := openRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	f, err := r.OpenFile("groß", os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("ende"), bigSize-4); err != nil {
		t.Error("schreiben:", err)
	}
	f.Close()
	b := make([]byte, 4)
	if f, err = r.Open("groß"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ReadAt(b, bigSize-4); err != nil || string(b) != "ende" {
		t.Error("lesen:", err)
	}
	f.Close()
	if g, err := r.FS().Open("groß"); err != nil {
		t.Error("über FS:", err)
	} else {
		g.Close()
	}
	if _, err := r.FS().Open("../x"); err == nil {
		t.Error("FS führt hinaus")
	}
	if g, err := r.Root.Open("groß"); err == nil {
		g.Close()
		t.Logf("%s: os.Root allein kann es auch", runtime.GOARCH)
	} else {
		t.Logf("%s: os.Root allein kann es nicht: %v", runtime.GOARCH, err)
	}
}

type sink struct {
	h    http.Header
	n    int64
	code int
}

func (s *sink) Header() http.Header         { return s.h }
func (s *sink) Write(b []byte) (int, error) { s.n += int64(len(b)); return len(b), nil }
func (s *sink) WriteHeader(c int)           { s.code = c }

// Schreibt mehrmals 2 GB, darum nur auf Zuruf: NAS_BIG=1. Aussagekräftig nur als 32-Bit-Programm (GOARCH=386).
func bigTest(t *testing.T) {
	if os.Getenv("NAS_BIG") == "" {
		t.Skip("NAS_BIG=1")
	}
}

func bigWait(t *testing.T, a *app, phase string) usbView {
	t.Helper()
	var v []usbView
	for range 6000 {
		if v = a.usb.views(); len(v) == 1 && (v[0].Phase == phase || v[0].Phase == "fehler") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(v) != 1 || v[0].Phase != phase {
		t.Fatalf("%+v", v)
	}
	return v[0]
}

func TestBigCheck(t *testing.T) {
	bigTest(t)
	a, _, _, data := setup(t)
	p := filepath.Join(data, "Film.mov")
	check := func() checkState {
		a.checker.start(time.Now(), time.Time{})
		for a.checker.running() {
			time.Sleep(10 * time.Millisecond)
		}
		return a.dev.get().Check
	}
	bigFile(t, p, "ende")
	if s := check(); len(s.Bad)+len(s.Unread) != 0 || s.Files != 1 {
		t.Fatalf("%+v", s)
	}
	bigFile(t, p, "enxe") // ganz hinten, jenseits von 2 GB
	if s := check(); len(s.Bad) != 1 || len(s.Unread) != 0 {
		t.Errorf("%+v", s)
	}
}

func TestBigDownload(t *testing.T) {
	bigTest(t)
	_, h, c, data := setup(t)
	bigFile(t, filepath.Join(data, "Filme/Film.mov"), "ende")
	r := httptest.NewRequest("GET", "/download?pfad=Filme/Film.mov", nil)
	r.AddCookie(c)
	r.Header.Set("Range", "bytes=-4")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 206 || w.Body.String() != "ende" {
		t.Errorf("%d %q", w.Code, w.Body.String())
	}
	r.Header.Del("Range")
	all := &sink{h: http.Header{}}
	h.ServeHTTP(all, r)
	if all.n != bigSize {
		t.Errorf("%d Bytes", all.n)
	}
	r = httptest.NewRequest("GET", "/zip?pfad=Filme", nil)
	r.AddCookie(c)
	z := &sink{h: http.Header{}}
	h.ServeHTTP(z, r)
	if z.n < 1<<20 {
		t.Errorf("ZIP hat nur %d Bytes, Code %d", z.n, z.code)
	}
}

func TestBigUpload(t *testing.T) {
	bigTest(t)
	a, h, c, data := setup(t)
	out, in := io.Pipe()
	m := multipart.NewWriter(in)
	go func() {
		f, _ := m.CreateFormFile("datei", "Film.mov")
		block := make([]byte, 1<<20)
		for n := bigSize - 4; n > 0; n -= int64(len(block)) {
			block = block[:min(int64(len(block)), n)]
			if _, err := f.Write(block); err != nil {
				break
			}
		}
		f.Write([]byte("ende"))
		m.Close()
		in.Close()
	}()
	r := httptest.NewRequest("POST", "/upload?pfad=.", out)
	r.AddCookie(c)
	r.Header.Set("Content-Type", m.FormDataContentType())
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	loc, _ := url.QueryUnescape(w.Header().Get("Location"))
	if strings.Contains(loc, "fehler") || bigEnd(t, filepath.Join(data, "Film.mov")) != "ende" {
		t.Error(loc)
	}
	// Beim Verschieben auf eine andere Platte wird jedes Byte verglichen.
	f, err := a.data.Open("Film.mov")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := a.same(f, "Film.mov"); err != nil {
		t.Error(err)
	}
}

func TestBigImport(t *testing.T) {
	bigTest(t)
	a, f, data, send := usbSetup(t)
	stick := t.TempDir()
	bigFile(t, filepath.Join(stick, "Film.mov"), "ende")
	r, err := openRoot(stick)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	plug(a, f, "k", r.FS())
	send(url.Values{"stick": {"k"}, "aktion": {"kopieren"}})
	t.Log(bigWait(t, a, "fertig").Text)
	if bigEnd(t, filepath.Join(data, "Import/2026-12-28/Film.mov")) != "ende" {
		t.Error("nicht vollständig")
	}
}

func TestBigBackup(t *testing.T) {
	bigTest(t)
	s := saveSetup(t)
	bigFile(t, filepath.Join(s.data, "Filme/Film.mov"), "ende")
	s.plug()
	s.send(url.Values{"stick": {s.key}, "aktion": {"sicherung"}})
	t.Log(bigWait(t, s.a, "fertig").Text)
	if bigEnd(t, filepath.Join(s.disk, saveNow, "Filme/Film.mov")) != "ende" {
		t.Error("nicht vollständig")
	}
}
