package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Besitzer aller Dateien im Datenordner (Samba: force user).
const dataUser = "nasdaten"

var (
	userRe   = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,30}$`)
	shareRe  = regexp.MustCompile(`^[\p{L}\p{N}]([\p{L}\p{M}\p{N} _.-]{0,60}[\p{L}\p{M}\p{N}_-])?$`)
	reserved = []string{"global", "homes", "printers", "print$", "ipc$", "root", dataUser}
)

type share struct {
	Name     string   `json:"name"`
	Users    []string `json:"users"`              // dürfen ändern
	Readers  []string `json:"readers"`            // dürfen nur ansehen
	ReadOnly bool     `json:"readOnly,omitempty"` // altes Format, wird beim Laden umgewandelt
}

type sambaState struct {
	Users  []string `json:"users"` // nur hier angelegte Benutzer dürfen gelöscht werden
	Shares []share  `json:"shares"`
}

type samba struct {
	mu      sync.Mutex
	dir     string
	dataDir string
	demo    bool
	state   sambaState
	exec    func(stdin, name string, args ...string) error
	away    func(folder string) bool // externe Platte gerade nicht da
}

func newSamba(dir, dataDir string, demo bool) (*samba, error) {
	s := &samba{dir: dir, dataDir: dataDir, demo: demo, away: func(string) bool { return false }}
	s.exec = func(stdin, name string, args ...string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return run(ctx, stdin, name, args...)
	}
	if demo {
		s.exec = func(string, string, ...string) error { return nil }
	}
	b, err := os.ReadFile(s.stateFile())
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &s.state); err != nil {
		return nil, err
	}
	for i, sh := range s.state.Shares {
		if sh.ReadOnly {
			s.state.Shares[i] = share{Name: sh.Name, Readers: sh.Users}
		}
	}
	return s, nil
}

func (s *samba) stateFile() string { return filepath.Join(s.dir, "nas-web.json") }

// own gibt neu angelegte Dateien dem Datenbenutzer, damit Samba sie ändern darf.
func (s *samba) own(root bigRoot, name string) {
	if s.demo {
		return
	}
	if uid, gid, err := dataOwner(); err == nil {
		root.Chown(name, uid, gid)
	}
}

func renderShares(dataDir string, shares []share) string {
	var b strings.Builder
	// Diese Datei ist am Ende von [global] eingebunden. Ohne Anmeldung verrät Samba sonst die Namen aller Benutzer.
	b.WriteString("# Von nas-web erzeugt. Änderungen hier werden überschrieben.\n   restrict anonymous = 2\n")
	for _, sh := range shares {
		fmt.Fprintf(&b, "\n[%s]\n   path = %s/%s\n   valid users = %s\n   read only = yes\n", netName(sh.Name),
			strings.TrimRight(dataDir, "/"), sh.Name, strings.Join(slices.Concat(sh.Users, sh.Readers), " "))
		if len(sh.Users) > 0 {
			fmt.Fprintf(&b, "   write list = %s\n", strings.Join(sh.Users, " "))
		}
		// access based share enum: Wer keinen Zugriff hat, sieht auch den Namen des Ordners nicht.
		fmt.Fprintf(&b, "   access based share enum = yes\n   force user = %s\n   create mask = 0664\n   directory mask = 0775\n", dataUser)
		b.WriteString(recycleConf)
	}
	return b.String()
}

// save schreibt Zustand und Samba-Freigaben und lädt Samba neu.
func (s *samba) save() error {
	b, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return err
	}
	if err := writeAtomic(s.stateFile(), b); err != nil {
		return err
	}
	// Fehlt die externe Platte, fehlt auch die Freigabe. Die Rechte bleiben gespeichert.
	list := slices.DeleteFunc(slices.Clone(s.state.Shares), func(sh share) bool { return s.away(sh.Name) })
	conf := filepath.Join(s.dir, "nas-web-shares.conf")
	if err := writeAtomic(conf, []byte(renderShares(s.dataDir, list))); err != nil {
		return err
	}
	return s.exec("", "smbcontrol", "all", "reload-config")
}

// protect sperrt einen Benutzer nach 30 falschen Passwörtern für 10 Minuten. Samba lässt sonst unbegrenzt raten.
func (s *samba) protect() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	errs := []error{s.save()} // auch die Vorgaben aus renderShares
	for _, p := range [][2]string{{"bad lockout attempt", "30"}, {"lockout duration", "10"}, {"reset count minutes", "10"}} {
		errs = append(errs, s.exec("", "pdbedit", "-P", p[0], "-C", p[1]))
	}
	return errors.Join(errs...)
}

// refresh schreibt die Freigaben neu, wenn eine externe Platte kommt oder geht. kick trennt offene Verbindungen.
func (s *samba) refresh(folder string, kick bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.ContainsFunc(s.state.Shares, func(sh share) bool { return sh.Name == folder }) {
		return nil
	}
	err := s.save()
	if kick {
		err = errors.Join(err, s.exec("", "smbcontrol", "smbd", "close-share", netName(folder)))
	}
	return err
}

// drop nimmt allen den Zugriff auf einen Ordner.
func (s *samba) drop(folder string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.state.Shares)
	s.state.Shares = slices.DeleteFunc(s.state.Shares, func(sh share) bool { return sh.Name == folder })
	if len(s.state.Shares) == n {
		return nil
	}
	return s.save()
}

func writeAtomic(file string, data []byte) error {
	tmp := file + ".neu"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, file)
}

func (s *samba) addUser(name, pw string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !userRe.MatchString(name) || slices.Contains(reserved, name) {
		return errors.New("dieser Name geht nicht: bitte 2 bis 31 Buchstaben oder Ziffern, am Anfang ein Buchstabe")
	}
	if err := userPassword(pw); err != nil {
		return err
	}
	if slices.Contains(s.state.Users, name) {
		return errors.New("diesen Benutzer gibt es schon")
	}
	// useradd schlägt bei vorhandenen Systemkonten fehl, sie werden also nie übernommen.
	if err := s.exec("", "useradd", "--no-create-home", "--shell", "/usr/sbin/nologin", name); err != nil {
		return err
	}
	// Passwort über stdin, damit es in keiner Prozessliste steht.
	if err := s.exec(pw+"\n"+pw+"\n", "smbpasswd", "-s", "-a", name); err != nil {
		s.exec("", "userdel", name)
		return err
	}
	s.state.Users = append(s.state.Users, name)
	sort.Strings(s.state.Users)
	return s.save()
}

func userPassword(pw string) error {
	if len([]rune(pw)) < 8 {
		return errors.New("das Passwort braucht mindestens 8 Zeichen")
	}
	if strings.ContainsAny(pw, "\r\n\x00") {
		return errors.New("das Passwort darf keinen Zeilenumbruch enthalten")
	}
	return nil
}

func (s *samba) setPassword(name, pw string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.Contains(s.state.Users, name) {
		return errors.New("Benutzer unbekannt")
	}
	if err := userPassword(pw); err != nil {
		return err
	}
	if err := s.exec(pw+"\n"+pw+"\n", "smbpasswd", "-s", name); err != nil {
		return err
	}
	errs := []error{s.exec("", "pdbedit", "-u", name, "-c", "[]", "-z")} // hebt eine Sperre nach Fehlversuchen auf
	// Offene Verbindungen trennen, damit das alte Passwort sofort nicht mehr reicht.
	for _, sh := range s.state.Shares {
		if sh.access(name) != noAccess {
			errs = append(errs, s.exec("", "smbcontrol", "smbd", "close-share", netName(sh.Name)))
		}
	}
	return errors.Join(errs...)
}

func (s *samba) deleteUser(root bigRoot, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.Contains(s.state.Users, name) {
		return errors.New("Benutzer unbekannt")
	}
	// Zuerst alle Rechte weg, dann das Konto.
	all := map[string]string{}
	for _, sh := range s.state.Shares {
		all[sh.Name] = noAccess
	}
	if err := s.change(root, name, all); err != nil {
		return err
	}
	// Fehlt der Samba-Eintrag schon (früherer Versuch blieb bei userdel hängen), geht es trotzdem weiter.
	if err := s.exec("", "smbpasswd", "-x", name); err != nil && s.exec("", "pdbedit", "-L", "-u", name) == nil {
		return err
	}
	if err := s.exec("", "userdel", name); err != nil {
		return err
	}
	s.state.Users = slices.DeleteFunc(s.state.Users, func(u string) bool { return u == name })
	return s.save()
}

// isShare: Der Ordner einer Freigabe darf nicht umbenannt oder gelöscht werden.
func (s *samba) isShare(p string) bool {
	return slices.ContainsFunc(s.snapshot().Shares, func(sh share) bool { return strings.EqualFold(sh.Name, p) })
}

func (s *samba) snapshot() sambaState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return sambaState{Users: slices.Clone(s.state.Users), Shares: slices.Clone(s.state.Shares)}
}

var loginReplacer = strings.NewReplacer("ä", "ae", "ö", "oe", "ü", "ue", "ß", "ss",
	"é", "e", "è", "e", "ê", "e", "ë", "e", "à", "a", "á", "a", "â", "a", "ç", "c", "î", "i", "ï", "i", "í", "i",
	"ô", "o", "ó", "o", "ù", "u", "û", "u", "ú", "u", "ñ", "n", " ", "-", ".", "-", "'", "", "’", "")

// loginName macht aus einem normalen Namen einen, den Linux erlaubt: "Jean Müller" wird "jean-mueller".
func loginName(name string) string {
	return loginReplacer.Replace(strings.ToLower(strings.TrimSpace(name)))
}

func (a *app) userDelete(w http.ResponseWriter, r *http.Request) {
	err := errors.New("bitte zuerst bestätigen")
	if r.PostFormValue("sicher") == "ja" {
		err = a.samba.deleteUser(a.data, r.PostFormValue("name"))
	}
	back(w, r, url.URL{Path: "/freigaben"}, "Benutzer gelöscht.", err)
}

func (a *app) userPassword(w http.ResponseWriter, r *http.Request) {
	name := r.PostFormValue("name")
	err := a.samba.setPassword(name, r.PostFormValue("passwort"))
	if err == nil {
		a.mon.note("Passwort von " + name + " geändert")
	}
	back(w, r, personURL(name), "Neues Passwort für "+name+" gespeichert.", err)
}
