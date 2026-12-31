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

func TestLoginName(t *testing.T) {
	for in, want := range map[string]string{"Anna": "anna", " Jean Müller ": "jean-mueller", "Zoë": "zoe", "D'Artagnan": "dartagnan"} {
		if got := loginName(in); got != want || !userRe.MatchString(got) {
			t.Errorf("%q: %q", in, got)
		}
	}
	a, h, c, _ := setup(t)
	a.samba.exec = func(string, string, ...string) error { return nil }
	add := func(name string) string {
		return post(h, c, "/benutzer/neu", url.Values{"name": {name}, "passwort": {"geheim-geheim"}})
	}
	if loc := add("Zoë"); strings.Contains(loc, "fehler=") || !slices.Contains(a.samba.state.Users, "zoe") {
		t.Error(loc)
	}
	for _, bad := range []string{"Root", "ZOE", "a b;c", "-x", "名前"} {
		if loc := add(bad); !strings.Contains(loc, "fehler=") {
			t.Errorf("%q angenommen", bad)
		}
	}
}

func TestSambaProtect(t *testing.T) {
	a, _, _, _ := setup(t)
	calls := ""
	a.samba.exec = func(_, name string, args ...string) error {
		calls += name + " " + strings.Join(args, " ") + "|"
		return nil
	}
	a.samba.state = sambaState{Users: []string{"anna"}, Shares: []share{{Name: "Fotos", Readers: []string{"anna"}}}}
	if err := a.samba.protect(); err != nil || !strings.Contains(calls, "pdbedit -P bad lockout attempt -C 30|") {
		t.Error(err, calls)
	}
	b, _ := os.ReadFile(filepath.Join(a.samba.dir, "nas-web-shares.conf"))
	if i, k := strings.Index(string(b), "restrict anonymous = 2"), strings.Index(string(b), "["); i < 0 || i > k || !strings.Contains(string(b), "valid users = anna") {
		t.Errorf("%s", b)
	}
}

// userdel verweigert, solange noch ein Prozess des Benutzers läuft. Der zweite Versuch muss dann gelingen.
func TestDeleteUserTwice(t *testing.T) {
	a, _, _, _ := setup(t)
	s := a.samba
	s.state.Users = []string{"lena"}
	entry, busy := true, true
	s.exec = func(_, name string, args ...string) error {
		switch {
		case name == "smbpasswd" && !entry, name == "pdbedit" && !entry, name == "userdel" && busy:
			return errors.New(name)
		case name == "smbpasswd":
			entry = false
		}
		return nil
	}
	if s.deleteUser(a.data, "lena") == nil || len(s.state.Users) != 1 {
		t.Fatal("erster Versuch hätte scheitern müssen")
	}
	busy = false
	if err := s.deleteUser(a.data, "lena"); err != nil || len(s.state.Users) != 0 {
		t.Errorf("zweiter Versuch: %v, %v", err, s.state.Users)
	}
}
