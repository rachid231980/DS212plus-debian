package main

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestZip(t *testing.T) {
	a, h, c, data := setup(t)
	when := time.Date(2004, 2, 21, 12, 0, 0, 0, time.Local)
	big := strings.Repeat("0123456789", 30000)
	for p, text := range map[string]string{
		"-= Fest =-/Tänze/a b.jpg": "a", "-= Fest =-/groß.avi": big, "-= Fest =-/.picasaoriginals/a b.jpg": "original", "-= Fest =-/leer.txt": "",
		"-= Fest =-/.versteckt": "x", "-= Fest =-/Thumbs.db": "x", "-= Fest =-/@eaDir/x.jpg": "x", "-= Fest =-/.papierkorb/weg.jpg": "x",
		"Andere/a b.jpg": "b", "lost+found/x": "x", ".papierkorb/y": "y",
	} {
		os.MkdirAll(filepath.Dir(filepath.Join(data, p)), 0o755)
		write(t, filepath.Join(data, p), text)
		os.Chtimes(filepath.Join(data, p), when, when)
	}
	os.Mkdir(filepath.Join(data, "-= Fest =-", "Leer"), 0o755)

	load := func(method string, paths ...string) (map[string]string, http.Header) {
		t.Helper()
		target, ctype, body := "/zip?"+url.Values{"pfad": paths}.Encode(), "", []byte(nil)
		if method == "POST" {
			target, ctype, body = "/zip", "application/x-www-form-urlencoded", []byte(url.Values{"pfad": paths}.Encode())
		}
		w := do(h, c, method, target, ctype, body)
		if w.Code != 200 {
			return nil, w.Header()
		}
		z, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
		if err != nil {
			t.Fatal(paths, err)
		}
		got := map[string]string{}
		for _, f := range z.File {
			r, _ := f.Open()
			b, err := io.ReadAll(r) // prüft auch die Prüfsumme
			if _, twice := got[f.Name]; err != nil || twice {
				t.Errorf("%s: %v, doppelt %v", f.Name, err, twice)
			}
			if !strings.HasSuffix(f.Name, "/") && !f.Modified.Equal(when) {
				t.Errorf("%s: Datum %v", f.Name, f.Modified)
			}
			got[f.Name] = string(b)
		}
		return got, w.Header()
	}
	names := func(m map[string]string) string {
		var list []string
		for n := range m {
			if !strings.HasSuffix(n, "/") {
				list = append(list, n)
			}
		}
		slices.Sort(list)
		return strings.Join(list, "|")
	}

	got, head := load("GET", "-= Fest =-")
	if n := names(got); n != "-= Fest =-/.picasaoriginals/a b.jpg|-= Fest =-/Tänze/a b.jpg|-= Fest =-/groß.avi|-= Fest =-/leer.txt" {
		t.Errorf("Ordner: %s", n)
	}
	if _, ok := got["-= Fest =-/Leer/"]; !ok || got["-= Fest =-/groß.avi"] != big {
		t.Error("leerer Ordner fehlt oder Inhalt falsch")
	}
	if d := head.Get("Content-Disposition"); d != `attachment; filename="-= Fest =-.zip"` {
		t.Error(d)
	}
	// Gleiche Namen aus verschiedenen Ordnern bleiben getrennt, ein Ordner und etwas daraus kommen nur einmal.
	for _, method := range []string{"GET", "POST"} {
		got, head = load(method, "Andere/a b.jpg", "-= Fest =-/Tänze/a b.jpg", "-= Fest =-/Tänze")
		if n := names(got); n != "-= Fest =-/Tänze/a b.jpg|Andere/a b.jpg" || !strings.Contains(head.Get("Content-Disposition"), "Auswahl.zip") {
			t.Errorf("%s: %s %v", method, n, head)
		}
	}
	if got, _ = load("GET", "-= Fest =-/groß.avi", "-= Fest =-/leer.txt"); names(got) != "groß.avi|leer.txt" {
		t.Errorf("Auswahl: %s", names(got))
	}
	for _, bad := range []string{".", "", "..", "lost+found", ".papierkorb", ".papierkorb/y", "-= Fest =-/@eaDir", "gibtsnicht", "../../x"} {
		if got, head := load("GET", "Andere", bad); got != nil || !strings.Contains(head.Get("Location"), "fehler=") {
			t.Errorf("angenommen: %q", bad)
		}
	}
	if got, _ := load("GET"); got != nil {
		t.Error("leere Auswahl angenommen")
	}
	if a.writeZip(io.Discard, []string{"Andere", "verschwunden"}, ".") == nil {
		t.Error("Fehler mittendrin bleibt unbemerkt")
	}
}
