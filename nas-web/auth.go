package main

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	iterations  = 100_000 // bewusst moderat: die DS212+ ist langsam
	sessionLife = 12 * time.Hour
	maxFails    = 5
	lockTime    = 5 * time.Minute
)

type auth struct {
	file       string
	salt, hash []byte
	secure     bool

	mu       sync.Mutex
	sessions map[string]time.Time
	fails    int
	locked   time.Time
}

func derive(pw string, salt []byte) ([]byte, error) {
	return pbkdf2.Key(sha256.New, pw, salt, iterations, 32)
}

func savePassword(file, pw string) error {
	if len([]rune(pw)) < 10 {
		return errors.New("das Passwort braucht mindestens 10 Zeichen")
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	h, err := derive(pw, salt)
	if err != nil {
		return err
	}
	// Erst daneben schreiben: Bei Stromausfall bleibt das alte Passwort gültig.
	if err := os.WriteFile(file+".neu", []byte(fmt.Sprintf("%x:%x\n", salt, h)), 0o600); err != nil {
		return err
	}
	return os.Rename(file+".neu", file)
}

func loadAuth(file string) (*auth, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	s, h, ok := strings.Cut(strings.TrimSpace(string(b)), ":")
	salt, err1 := hex.DecodeString(s)
	hash, err2 := hex.DecodeString(h)
	if !ok || err1 != nil || err2 != nil || len(hash) != 32 {
		return nil, errors.New("Passwortdatei ist beschädigt")
	}
	return &auth{file: file, salt: salt, hash: hash, sessions: map[string]time.Time{}}, nil
}

// verify erwartet die Sperre mu. Die Sperre gilt für alle, es gibt nur einen Benutzer.
func (a *auth) verify(pw string) error {
	if time.Now().Before(a.locked) {
		return errors.New("zu viele Fehlversuche, bitte 5 Minuten warten")
	}
	h, err := derive(pw, a.salt)
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare(h, a.hash) != 1 {
		if a.fails++; a.fails >= maxFails {
			a.fails, a.locked = 0, time.Now().Add(lockTime)
		}
		return errors.New("falsches Passwort")
	}
	a.fails = 0
	return nil
}

// check prüft das Passwort und öffnet eine Sitzung.
func (a *auth) check(pw string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.verify(pw); err != nil {
		return "", err
	}
	for t, exp := range a.sessions {
		if time.Now().After(exp) {
			delete(a.sessions, t)
		}
	}
	token := rand.Text()
	a.sessions[token] = time.Now().Add(sessionLife)
	return token, nil
}

func (a *auth) cookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: "nas", Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: a.secure, SameSite: http.SameSiteStrictMode}
}

func (a *auth) require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie("nas"); err == nil {
			a.mu.Lock()
			exp, ok := a.sessions[c.Value]
			a.mu.Unlock()
			if ok && time.Now().Before(exp) {
				// Große Uploads und Downloads dauern lange.
				c := http.NewResponseController(w)
				c.SetReadDeadline(time.Time{})
				c.SetWriteDeadline(time.Time{})
				next.ServeHTTP(w, r)
				return
			}
		}
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	})
}

func (a *app) loginPage(w http.ResponseWriter, r *http.Request) {
	a.render(w, r, "login", "Anmelden", nil)
}

func (a *app) login(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	token, err := a.auth.check(r.PostFormValue("passwort"))
	if err != nil {
		a.mon.note("Fehlgeschlagene Anmeldung")
		back(w, r, url.URL{Path: "/login"}, "", err)
		return
	}
	http.SetCookie(w, a.auth.cookie(token, int(sessionLife.Seconds())))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *app) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie("nas"); err == nil {
		a.auth.mu.Lock()
		delete(a.auth.sessions, c.Value)
		a.auth.mu.Unlock()
	}
	http.SetCookie(w, a.auth.cookie("", -1))
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// change setzt ein neues Passwort und meldet alle anderen Geräte ab.
func (a *auth) change(old, pw, keep string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.verify(old); err != nil {
		return err
	}
	if err := savePassword(a.file, pw); err != nil {
		return err
	}
	next, err := loadAuth(a.file)
	if err != nil {
		return err
	}
	a.salt, a.hash = next.salt, next.hash
	for t := range a.sessions {
		if t != keep {
			delete(a.sessions, t)
		}
	}
	return nil
}

func (a *app) passwordSave(w http.ResponseWriter, r *http.Request) {
	keep := ""
	if c, err := r.Cookie("nas"); err == nil {
		keep = c.Value
	}
	err := a.auth.change(r.PostFormValue("alt"), r.PostFormValue("neu"), keep)
	if err == nil {
		a.mon.note("Passwort der Weboberfläche geändert")
	}
	back(w, r, url.URL{Path: "/system"}, "Neues Passwort gespeichert. Andere Geräte sind abgemeldet.", err)
}
