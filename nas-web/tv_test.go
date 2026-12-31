package main

import (
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestTV(t *testing.T) {
	a, h, c, data := setup(t)
	var calls []string
	a.dev.exec = func(name string, args ...string) error {
		calls = append(calls, strings.Join(args, " "))
		return nil
	}
	for _, d := range []string{"Videos", "Fotos/Urlaub", "Fotos/Privat", "Fotos2", "Fotos/" + trashDir} {
		os.MkdirAll(filepath.Join(data, d), 0o755)
	}
	write(t, filepath.Join(data, "datei.txt"), "x")
	set := func(p, on string) string {
		return post(h, c, "/fernseher", url.Values{"pfad": {p}, "an": {on}})
	}
	want := func(list ...string) {
		t.Helper()
		b, _ := os.ReadFile(a.tvConf)
		if got := a.dev.get().TV; !slices.Equal(got, list) || strings.Count(string(b), "media_dir=") != len(list) {
			t.Fatalf("Liste %q, Datei %s", got, b)
		}
		for _, p := range list {
			if !strings.Contains(string(b), "media_dir=PV,"+data+"/"+p+"\n") {
				t.Errorf("%s fehlt in %s", p, b)
			}
		}
	}
	for _, bad := range [][2]string{{".", "ja"}, {"", "ja"}, {"../x", "ja"}, {trashDir, "ja"}, {"Fotos/" + trashDir, "ja"}, {"datei.txt", "ja"}, {"weg", "ja"}, {"Videos", "nein"}, {"Videos", "x"}, {"Videos\nmedia_dir=/etc", "ja"}} {
		if loc := set(bad[0], bad[1]); !strings.Contains(loc, "fehler=") {
			t.Errorf("angenommen: %q", bad)
		}
	}
	if len(calls) != 0 {
		t.Errorf("Dienst trotz Fehler berührt: %v", calls)
	}
	set("Videos", "ja")
	set("Fotos/Urlaub", "ja")
	want("Fotos/Urlaub", "Videos")
	if tvState(a.dev.get().TV, "Fotos") != "" || tvState([]string{"Fotos"}, "Fotos2") != "" || tvState([]string{"Fotos"}, "Fotos/Privat") != "darin" {
		t.Error("falscher Ordner gilt als sichtbar")
	}
	if b := do(h, c, "GET", "/dateien?pfad=Fotos", "", nil).Body.String(); strings.Count(b, "am Fernseher<") != 1 {
		t.Error("Kennzeichnung im Ordner")
	}
	post(h, c, "/umbenennen", url.Values{"pfad": {"Fotos"}, "name": {"Bilder"}})
	want("Bilder/Urlaub", "Videos")
	set("Bilder", "ja")
	want("Bilder", "Videos")
	post(h, c, "/loeschen", url.Values{"pfad": {"Bilder"}})
	want("Videos")
	calls = nil
	a.dev.exec = func(string, ...string) error { return errors.New("kaputt") }
	if loc := set("Videos", "nein"); !strings.Contains(loc, "fehler=") || len(a.dev.get().TV) != 1 {
		t.Error("nach einem Fehler gilt der Ordner als ausgeschaltet")
	}
	a.dev.exec = func(_ string, args ...string) error { calls = append(calls, strings.Join(args, " ")); return nil }
	set("Videos", "nein")
	want()
	if !slices.Equal(calls, []string{"disable --now minidlna"}) {
		t.Errorf("Dienst läuft ohne Ordner weiter: %v", calls)
	}
}
