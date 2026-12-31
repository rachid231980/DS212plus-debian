// Wer darf welchen Ordner im Netzwerk sehen und ändern: die Seite "Freigaben".
package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	noAccess  = "nichts"
	readOnly  = "ansehen"
	readWrite = "aendern"
)

func (sh share) access(user string) string {
	switch {
	case slices.Contains(sh.Users, user):
		return readWrite
	case slices.Contains(sh.Readers, user):
		return readOnly
	}
	return noAccess
}

// with liefert die Freigabe mit neuem Recht für einen Benutzer.
func (sh share) with(user, right string) share {
	without := func(list []string) []string {
		return slices.DeleteFunc(slices.Clone(list), func(u string) bool { return u == user })
	}
	sh.Users, sh.Readers = without(sh.Users), without(sh.Readers)
	switch right {
	case readWrite:
		sh.Users = append(sh.Users, user)
	case readOnly:
		sh.Readers = append(sh.Readers, user)
	}
	return sh
}

// setAccess setzt die Rechte eines Benutzers. Ordner, die nicht in want stehen, bleiben, wie sie sind.
func (s *samba) setAccess(root bigRoot, name string, want map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.change(root, name, want)
}

// change erwartet die Sperre. Entweder gelten alle Änderungen oder keine.
func (s *samba) change(root bigRoot, name string, want map[string]string) error {
	if !slices.Contains(s.state.Users, name) {
		return errors.New("Benutzer unbekannt")
	}
	list := slices.Clone(s.state.Shares)
	var grown, kick []string
	for _, folder := range slices.Sorted(maps.Keys(want)) {
		right := want[folder]
		if right != noAccess && right != readOnly && right != readWrite {
			return errors.New("unbekanntes Recht")
		}
		i := slices.IndexFunc(list, func(sh share) bool { return sh.Name == folder })
		old := noAccess
		if i >= 0 {
			old = list[i].access(name)
		}
		if right == old {
			continue
		}
		if right != noAccess {
			if !shareable(folder) {
				return fmt.Errorf("der Ordner „%s“ lässt sich mit diesem Namen nicht freigeben", folder)
			}
			if info, err := root.Lstat(folder); err != nil || !info.IsDir() {
				return fmt.Errorf("den Ordner „%s“ gibt es nicht", folder)
			}
			same := func(sh share) bool { return sh.Name != folder && strings.EqualFold(netName(sh.Name), netName(folder)) }
			if j := slices.IndexFunc(list, same); j >= 0 {
				return fmt.Errorf("„%s“ und „%s“ heißen im Netzwerk gleich, benenne einen der beiden um", folder, list[j].Name)
			}
			grown = append(grown, folder)
		}
		if right == noAccess || old == readWrite {
			kick = append(kick, folder)
		}
		if i < 0 {
			list = append(list, share{Name: folder}.with(name, right))
		} else {
			list[i] = list[i].with(name, right)
		}
	}
	if len(grown)+len(kick) == 0 {
		return nil
	}
	// Ohne Benutzer wäre "valid users" leer, und dann dürfte jeder hinein.
	s.state.Shares = slices.DeleteFunc(list, func(sh share) bool { return len(sh.Users)+len(sh.Readers) == 0 })
	for _, folder := range grown {
		s.own(root, folder)
	}
	err := s.save()
	// Offene Verbindungen trennen, sonst gilt das alte Recht bis zur nächsten Anmeldung weiter.
	for _, folder := range kick {
		err = errors.Join(err, s.exec("", "smbcontrol", "smbd", "close-share", netName(folder)))
	}
	return err
}

// netName ist der Name im Netzwerk. Zeichen, die Windows dort nicht mag, fallen weg: "-= Urlaub =-" heißt "Urlaub".
func netName(folder string) string {
	if shareRe.MatchString(folder) {
		return folder
	}
	name := strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.L, unicode.M, unicode.N) || strings.ContainsRune("_.-", r) {
			return r
		}
		return ' '
	}, folder)
	return strings.Trim(strings.Join(strings.Fields(name), " "), " _.-")
}

// shareable: Zwei Leerzeichen hintereinander macht Samba im Pfad zu einem, "%" ersetzt es.
func shareable(folder string) bool {
	name := netName(folder)
	return validName(folder) == nil && utf8.ValidString(folder) && !strings.Contains(folder, "  ") && !strings.Contains(folder, "%") &&
		shareRe.MatchString(name) && !slices.Contains(reserved, strings.ToLower(name))
}

// sharedWith nennt alle, die den Ordner im Netzwerk sehen.
func (s sambaState) sharedWith(folder string) string {
	for _, sh := range s.Shares {
		if strings.EqualFold(sh.Name, folder) {
			return strings.Join(slices.Concat(sh.Users, sh.Readers), ", ")
		}
	}
	return ""
}

type folderRight struct {
	Name, Right string
	Net         string // Name im Netzwerk, falls er abweicht
	Look        look
	USB, Away   bool
}

type person struct {
	Name          string
	Folders       []folderRight
	Write, Read   string // Ordnernamen für die Zusammenfassung
	SeesSomething bool
	Rest          int // Ordner ohne Zugriff
}

type tvFolder struct {
	Path       string
	Gone, Away bool
}

type accessPage struct {
	People         []person
	Unfit          []string // Ordner, deren Name im Netzwerk nicht geht
	Host, IP       string
	TV             []tvFolder
	Windows, Apple bool // NAS erscheint dort von selbst
}

func (a *app) shares(w http.ResponseWriter, r *http.Request) {
	state := a.samba.snapshot()
	net, _, _ := a.sys.Info()
	p := accessPage{Host: "nas", IP: net.IP, Windows: true, Apple: true}
	if !a.demo {
		p.Host, _ = os.Hostname()
		p.Windows, p.Apple = active("wsdd2"), active("avahi-daemon")
	}
	var folders []string
	for _, f := range a.allPlaces() {
		if shareable(f) {
			folders = append(folders, f)
		} else {
			p.Unfit = append(p.Unfit, f)
		}
	}
	// Freigaben ohne Ordner trotzdem zeigen, damit man sie wegnehmen kann.
	for _, sh := range state.Shares {
		if !slices.Contains(folders, sh.Name) {
			folders = append(folders, sh.Name)
		}
	}
	for _, u := range state.Users {
		one := person{Name: u}
		var write, read []string
		for _, f := range folders {
			right := noAccess
			for _, sh := range state.Shares {
				if sh.Name == f {
					right = sh.access(u)
				}
			}
			switch right {
			case readWrite:
				write = append(write, f)
			case readOnly:
				read = append(read, f)
			default:
				one.Rest++
			}
			_, usb := a.stores.find(f)
			net := netName(f)
			if net == f {
				net = ""
			}
			one.Folders = append(one.Folders, folderRight{f, right, net, a.look(f, state.Users), usb, usb && a.stores.away(f)})
		}
		one.Write, one.Read = strings.Join(write, ", "), strings.Join(read, ", ")
		one.SeesSomething = len(write)+len(read) > 0
		p.People = append(p.People, one)
	}
	for _, f := range a.dev.get().TV {
		_, err := a.data.Lstat(f)
		_, away := a.volume(f)
		p.TV = append(p.TV, tvFolder{f, err != nil, away != nil})
	}
	a.render(w, r, "shares", "Freigaben", p)
}

func active(service string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return run(ctx, "", "systemctl", "is-active", "--quiet", service) == nil
}

func personURL(name string) url.URL { return url.URL{Path: "/freigaben", Fragment: "person-" + name} }

func (a *app) accessSave(w http.ResponseWriter, r *http.Request) {
	name, want := r.PostFormValue("name"), map[string]string{}
	for key, v := range r.PostForm {
		if folder, ok := strings.CutPrefix(key, "ordner:"); ok {
			want[folder] = v[0]
		}
	}
	err := a.samba.setAccess(a.data, name, want)
	if err == nil {
		a.mon.note("Rechte von " + name + " geändert")
	}
	back(w, r, personURL(name), "Rechte von "+name+" gespeichert.", err)
}

func (a *app) userAdd(w http.ResponseWriter, r *http.Request) {
	typed := strings.TrimSpace(r.PostFormValue("name"))
	name := loginName(typed)
	if err := a.samba.addUser(name, r.PostFormValue("passwort")); err != nil {
		back(w, r, url.URL{Path: "/freigaben", Fragment: "neu"}, "", err)
		return
	}
	msg := "Benutzer angelegt. Der Anmeldename ist „" + name + "“."
	if r.PostFormValue("ordner") == "ja" {
		err := validName(typed)
		if err == nil && !shareable(typed) {
			err = errors.New("dieser Name geht nicht für einen Ordner")
		}
		if err == nil {
			// Einen vorhandenen Ordner mit fremdem Inhalt nie ungefragt freigeben.
			if err = a.free(typed); err == nil {
				err = a.data.Mkdir(typed, 0o775)
			} else {
				err = fmt.Errorf("den Ordner „%s“ gibt es schon, gib ihn unten selbst frei", typed)
			}
		}
		if err == nil {
			err = a.samba.setAccess(a.data, name, map[string]string{typed: readWrite})
		}
		if err != nil {
			back(w, r, personURL(name), "", fmt.Errorf("%s ist angelegt, aber ohne eigenen Ordner: %w", name, err))
			return
		}
		msg += " Der Ordner „" + typed + "“ gehört dazu."
	}
	back(w, r, personURL(name), msg, nil)
}
