// Ordner am Fernseher zeigen (DLNA über den Dienst minidlna). DLNA kennt kein Passwort.
package main

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"slices"
	"strings"
	"unicode"
)

const tvCache = "/var/cache/minidlna"

// under: p ist dir selbst oder liegt darin.
func under(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }

// tvState: "an" = selbst eingeschaltet, "darin" = über einen Ordner darüber, sonst leer.
func tvState(list []string, p string) string {
	for _, dir := range list {
		if p == dir {
			return "an"
		}
		if under(p, dir) {
			return "darin"
		}
	}
	return ""
}

// PV heißt: nur Bilder und Videos, keine Musik. Trotz wide_links=no listet minidlna 1.3.3 symbolische Links
// aus dem Ordner heraus auf und liefert ihre verkleinerten Bilder aus, nur das Original nicht.
func renderTV(dataDir, name string, list []string) string {
	var b strings.Builder
	b.WriteString("# Von nas-web erzeugt. Änderungen hier werden überschrieben.\n")
	for _, p := range list {
		fmt.Fprintf(&b, "media_dir=PV,%s/%s\n", strings.TrimRight(dataDir, "/"), p)
	}
	fmt.Fprintf(&b, "friendly_name=%s\nroot_container=B\nport=8200\ninotify=yes\nwide_links=no\ndb_dir=%s\n", name, tvCache)
	return b.String()
}

// tvApply erwartet die Sperre tvMu. Erst der Dienst, dann der gespeicherte Stand:
// Bei einem Fehler steht ein Ordner eher zu lange in der Liste als zu kurz.
func (a *app) tvApply(list []string) error {
	if err := a.tvWrite(list, false); err != nil {
		return err
	}
	return a.dev.change(func(s *settings) { s.TV = list })
}

// tvWrite richtet den Dienst ein. Ordner auf externen Platten, die gerade fehlen, bleiben außen vor.
// fresh liest alles neu ein: Dateien, die am PC dazukamen, bemerkt minidlna sonst nicht.
func (a *app) tvWrite(list []string, fresh bool) error {
	list = slices.DeleteFunc(slices.Clone(list), func(p string) bool { _, err := a.volume(p); return err != nil })
	if err := writeAtomic(a.tvConf, []byte(renderTV(a.dataDir, "NAS", list))); err != nil {
		return err
	}
	var err error
	if len(list) == 0 {
		err = a.dev.exec("systemctl", "disable", "--now", "minidlna")
	} else if err = a.dev.exec("systemctl", "enable", "minidlna"); err == nil {
		if fresh && !a.demo {
			a.dev.exec("systemctl", "stop", "minidlna")
			os.Remove(tvCache + "/files.db")
		}
		err = a.dev.exec("systemctl", "restart", "minidlna")
	}
	if err != nil {
		return fmt.Errorf("der Dienst für den Fernseher (minidlna) antwortet nicht: %w", err)
	}
	return nil
}

// tvStore passt den Dienst an, wenn eine externe Platte kommt oder geht.
func (a *app) tvStore(name string, fresh bool) error {
	a.tvMu.Lock()
	defer a.tvMu.Unlock()
	list := a.dev.get().TV
	if !slices.ContainsFunc(list, func(p string) bool { return under(p, name) }) {
		return nil
	}
	return a.tvWrite(list, fresh)
}

// tvMove hält die Liste nach dem Umbenennen aktuell. to leer heißt: Der Ordner ist weg.
func (a *app) tvMove(from, to string) error {
	a.tvMu.Lock()
	defer a.tvMu.Unlock()
	old := a.dev.get().TV
	var list []string
	for _, p := range old {
		if under(p, from) {
			if to == "" {
				continue
			}
			p = to + strings.TrimPrefix(p, from)
		}
		list = append(list, p)
	}
	all := slices.Clone(list) // Umgezogen in einen Ordner, der schon zu sehen ist
	list = slices.DeleteFunc(list, func(p string) bool {
		return slices.ContainsFunc(all, func(dir string) bool { return p != dir && under(p, dir) })
	})
	if slices.Equal(old, list) {
		return nil
	}
	return a.tvApply(list)
}

func (a *app) tvAdd(p string) error {
	info, err := a.data.Lstat(p)
	if err != nil || p == "." || hidden(p) || !info.IsDir() {
		return errors.New("Ordner nicht gefunden")
	}
	// Die Datei von minidlna ist zeilenweise und schneidet Leerzeichen am Ende ab.
	if strings.ContainsFunc(p, unicode.IsControl) || strings.TrimSpace(p) != p || len(p) > 800 {
		return errors.New("dieser Ordnername geht am Fernseher nicht, benenne ihn um")
	}
	list := a.dev.get().TV
	if tvState(list, p) != "" {
		return errors.New("dieser Ordner ist am Fernseher schon zu sehen")
	}
	// Einzelne Unterordner sind jetzt mit dabei.
	list = slices.DeleteFunc(slices.Clone(list), func(x string) bool { return under(x, p) })
	list = append(list, p)
	slices.Sort(list)
	return a.tvApply(list)
}

func (a *app) tvSave(w http.ResponseWriter, r *http.Request) {
	p := cleanPath(r.PostFormValue("pfad"))
	a.tvMu.Lock()
	defer a.tvMu.Unlock()
	var err error
	msg := "„" + path.Base(p) + "“ ist jetzt am Fernseher zu sehen."
	switch r.PostFormValue("an") {
	case "ja":
		err = a.tvAdd(p)
	case "nein":
		msg = "„" + path.Base(p) + "“ ist am Fernseher nicht mehr zu sehen."
		list := a.dev.get().TV
		if !slices.Contains(list, p) {
			err = errors.New("dieser Ordner steht nicht in der Liste")
		} else {
			err = a.tvApply(slices.DeleteFunc(slices.Clone(list), func(x string) bool { return x == p }))
		}
	default:
		err = errors.New("unbekannte Auswahl")
	}
	if err == nil {
		a.mon.note(msg)
	}
	to := folderURL(path.Dir(p))
	if r.PostFormValue("von") == "freigaben" {
		to.Path, to.RawQuery = "/freigaben", ""
	}
	back(w, r, to, msg, err)
}
