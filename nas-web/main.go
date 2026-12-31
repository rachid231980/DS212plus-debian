// nas-web: kleine Weboberfläche für ein Debian-NAS. Nur Standardbibliothek.
package main

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"embed"
	"encoding/hex"
	"encoding/pem"
	"flag"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed templates static
var assets embed.FS

type app struct {
	data    bigRoot // alle Dateizugriffe bleiben darin
	dataDir string
	auth    *auth
	sys     system
	samba   *samba
	dev     *device
	mon     *monitor
	looks   *looks
	usb     *usbCopier
	mover   *mover
	stores  *stores
	checker *checker
	moveMu  sync.Mutex
	trashMu sync.Mutex
	tvMu    sync.Mutex
	tvConf  string
	gate    gate
	demo    bool
	pages   map[string]*template.Template
}

type place struct {
	Name      string
	Look      look
	USB, Away bool
}

type view struct {
	Title, Msg, Err, Page string
	Undo                  string // Einträge im Papierkorb
	MoveBack              string // letztes Verschieben
	Demo                  bool
	USB                   []usbView
	Rest                  int // so viele Ordner passen nicht in die Seitenleiste
	Status                status
	Places                []place // Ordner in der obersten Ebene
	Place                 string  // davon der offene
	D                     any
}

func main() {
	dataDir := flag.String("daten", "/srv/nas", "Ordner mit den NAS-Daten")
	confDir := flag.String("konfig", "/etc/nas-web", "Ordner für Passwort und Zertifikat")
	smbDir := flag.String("samba", "/etc/samba", "Ordner der Samba-Konfiguration")
	addr := flag.String("adresse", ":443", "Adresse und Port")
	setPw := flag.Bool("passwort", false, "Passwort setzen (liest eine Zeile) und beenden")
	fan := flag.Bool("luefter", false, "Lüfter regeln (eigener Dienst)")
	fanSafe := flag.Bool("luefter-voll", false, "Lüfter auf volle Stufe und beenden")
	demo := flag.Bool("demo", false, "Beispieldaten, ändert nichts am System, ohne HTTPS, nur localhost")
	flag.Parse()

	if *fanSafe {
		if err := ds212Fan.set(fanMax); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *fan {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		off := func() error { return (&realSystem{}).Power("poweroff") }
		go func() {
			err := ds212Fan.listen(func() {
				log.Print("Einschaltknopf gedrückt, NAS wird heruntergefahren")
				ds212Fan.send(beep)
				if err := off(); err != nil {
					log.Printf("Herunterfahren fehlgeschlagen: %v", err)
				}
			})
			log.Printf("Einschaltknopf ohne Wirkung: %v", err)
		}()
		if err := runFan(ctx, ds212Fan, 30*time.Second, internalDrives, off); err != nil {
			log.Fatal(err)
		}
		return
	}

	if err := os.MkdirAll(*confDir, 0o700); err != nil {
		log.Fatal(err)
	}
	pwFile := filepath.Join(*confDir, "passwort")

	if *setPw {
		fmt.Fprint(os.Stderr, "Neues Passwort (mindestens 10 Zeichen, wird angezeigt): ")
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if err := savePassword(pwFile, strings.TrimRight(line, "\r\n")); err != nil {
			log.Fatal(err)
		}
		fmt.Fprintln(os.Stderr, "Passwort gespeichert.")
		return
	}

	if *demo {
		host, port, err := net.SplitHostPort(*addr)
		if err != nil {
			log.Fatal(err)
		}
		if host != "127.0.0.1" {
			*addr = "127.0.0.1:" + port
		}
	}

	a, err := newApp(*dataDir, pwFile, *smbDir, *demo)
	if err != nil {
		log.Fatal(err)
	}
	if !*demo {
		past := filepath.Join(*confDir, "verlauf.json")
		a.mon.load(past, time.Now())
		go func() {
			ctx, _ := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			<-ctx.Done()
			if err := a.mon.save(past); err != nil {
				log.Printf("Verlauf: %v", err)
			}
			os.Exit(0)
		}()
		go a.mon.run(a.sys)
		go a.tidy()
		go a.lamps()
		go func() {
			if err := a.samba.protect(); err != nil {
				log.Printf("Samba: %v", err)
			}
		}()
		go a.usb.watch()
		go a.checker.watch()
		go a.sleepDisks()
		go func() {
			if err := a.dev.apply(a.dev.get(), blockDevs(), wired().Name); err != nil {
				log.Printf("Geräteeinstellungen: %v", err)
			}
		}()
	}

	srv := webServer(a.routes())
	srv.Addr = *addr
	if *demo {
		a.mover.slow = 100 * time.Millisecond
		log.Printf("Demo auf http://%s", *addr)
		log.Fatal(srv.ListenAndServe())
	}
	cert, key := filepath.Join(*confDir, "cert.pem"), filepath.Join(*confDir, "key.pem")
	if err := ensureCert(cert, key); err != nil {
		log.Fatal(err)
	}
	srv.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	if _, port, _ := net.SplitHostPort(*addr); port == "443" {
		go redirect(&a.gate)
	}
	l, err := a.gate.listen(*addr)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("HTTPS auf %s", *addr)
	log.Fatal(srv.ServeTLS(l, cert, key))
}

// redirect schickt http:// auf https://, damit „nas“ in der Adresszeile reicht.
func redirect(g *gate) {
	l, err := g.listen(":80")
	if err == nil {
		err = webServer(http.HandlerFunc(toHTTPS)).Serve(l)
	}
	log.Printf("Weiterleitung auf Port 80: %v", err)
}

func toHTTPS(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
		if strings.Contains(h, ":") {
			host = "[" + h + "]"
		}
	}
	if host == "" {
		http.Error(w, "Adresse fehlt", http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, (&url.URL{Scheme: "https", Host: host, Path: r.URL.Path, RawQuery: r.URL.RawQuery}).String(), http.StatusTemporaryRedirect)
}

func newApp(dataDir, pwFile, smbDir string, demo bool) (*app, error) {
	au, err := loadAuth(pwFile)
	if err != nil {
		return nil, fmt.Errorf("kein Passwort gesetzt, zuerst mit -passwort starten: %w", err)
	}
	au.secure = !demo
	root, err := openRoot(dataDir)
	if err != nil {
		return nil, err
	}
	root.RemoveAll(uploadDir)
	a := &app{data: root, dataDir: dataDir, auth: au, demo: demo, pages: map[string]*template.Template{}}
	a.tvConf = "/etc/minidlna.conf"
	if demo {
		a.tvConf = filepath.Join(filepath.Dir(pwFile), "minidlna.conf")
	}
	if demo {
		a.sys, a.mon = demoSystem{}, demoMonitor()
	} else {
		a.sys, a.mon = &realSystem{dataDir: dataDir}, &monitor{}
	}
	if a.samba, err = newSamba(smbDir, dataDir, demo); err != nil {
		return nil, err
	}
	if a.dev, err = newDevice(filepath.Join(filepath.Dir(pwFile), "einstellungen.json"), demo); err != nil {
		return nil, err
	}
	if a.looks, err = loadLooks(filepath.Join(filepath.Dir(pwFile), "ordner.json")); err != nil {
		return nil, err
	}
	a.stores = newStores(a, filepath.Join(filepath.Dir(pwFile), "beispiel-platte"))
	a.samba.away = a.stores.away
	a.usb = newUSB(a, filepath.Join(filepath.Dir(pwFile), "usb-kopiert.txt"))
	a.mover = newMover(a)
	a.checker = &checker{a: a, file: filepath.Join(filepath.Dir(pwFile), "pruefsummen.txt"), now: time.Now, sysDir: "/sys/block"}
	if demo {
		a.usb.free = func() uint64 { return 1 << 40 }
	}
	funcs := template.FuncMap{"size": humanSize,
		"symbole": func() []option { return lookIcons }, "farben": func() []option { return lookColors }, "q": url.QueryEscape}
	for _, p := range []string{"login", "files", "trash", "control", "shares", "system", "homeassistant", "auswahl"} {
		t, err := template.New("layout.html").Funcs(funcs).ParseFS(assets, "templates/layout.html", "templates/"+p+".html")
		if err != nil {
			return nil, err
		}
		a.pages[p] = t
	}
	return a, nil
}

func (a *app) routes() http.Handler {
	mux := http.NewServeMux()
	static, _ := fs.Sub(assets, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	mux.HandleFunc("GET /login", a.loginPage)
	mux.HandleFunc("POST /login", a.login)
	mux.HandleFunc("GET /api/status", a.api) // prüft den eigenen Schlüssel

	private := func(pattern string, h http.HandlerFunc) {
		mux.Handle(pattern, a.auth.require(h))
	}
	private("POST /logout", a.logout)
	private("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/dateien", http.StatusSeeOther)
	})
	private("GET /zentrale", a.control)
	private("POST /ordner/neu", a.folderAdd)
	private("POST /umbenennen", a.rename)
	private("POST /ordner/aussehen", a.lookSave)
	private("POST /fernseher", a.tvSave)
	private("GET /usb", a.usbState)
	private("POST /usb", a.usbAction)
	private("GET /usb/auswahl", a.usbPickPage)
	private("POST /usb/automatik", a.usbSettings)
	private("POST /speicher", a.storeAction)
	private("POST /sicherung", a.backupSettings)
	private("POST /pruefung", a.checkAction)
	private("POST /loeschen", a.remove)
	private("GET /ordner", a.folders)
	private("POST /verschieben", a.move)
	private("POST /verschieben/zurueck", a.moveBack)
	private("GET /papierkorb", a.trash)
	private("POST /papierkorb/zurueck", a.restore)
	private("POST /papierkorb/leeren", a.emptyTrash)
	private("POST /papierkorb/frist", a.trashKeep)
	private("GET /dateien", a.files)
	private("GET /download", a.download)
	private("GET /zip", a.zipDownload)
	private("POST /zip", a.zipDownload) // sehr viele Dateien passen nicht in die Adresse
	private("POST /upload", a.upload)
	private("GET /freigaben", a.shares)
	private("POST /benutzer/neu", a.userAdd)
	private("POST /benutzer/loeschen", a.userDelete)
	private("POST /benutzer/passwort", a.userPassword)
	private("POST /freigaben/rechte", a.accessSave)
	private("GET /system", a.systemPage)
	private("POST /einstellungen", a.saveSettings)
	private("POST /luefter/test", a.fanTest)
	private("POST /luefter/antwort", a.fanAnswer)
	private("POST /system", a.power)
	private("POST /passwort", a.passwordSave)
	private("POST /homeassistant", a.haCreate)
	private("POST /homeassistant/entfernen", a.haRemove)

	protected := http.NewCrossOriginProtection().Handler(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; form-action 'self'; base-uri 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-cache") // nach einem Update nie altes Aussehen zeigen
		protected.ServeHTTP(w, r)
	})
}

func (a *app) render(w http.ResponseWriter, r *http.Request, page, title string, data any) {
	v := view{Title: title, Page: page, Demo: a.demo, D: data}
	if ok, bad := r.URL.Query().Get("ok"), r.URL.Query().Get("fehler"); hmac.Equal([]byte(r.URL.Query().Get("siegel")), []byte(genuine(ok, bad))) {
		v.Msg, v.Err = ok, bad
	}
	if ids := r.URL.Query().Get("rueckgaengig"); !slices.ContainsFunc(strings.Split(ids, ","), func(id string) bool { return !trashRe.MatchString(id) }) {
		v.Undo = ids
	}
	if id := r.URL.Query().Get("zurueck"); a.mover.known(id) {
		v.MoveBack = id
	}
	if page != "login" {
		v.Status = a.status(r)
		v.USB = a.cards()
		users := a.samba.snapshot().Users
		for i, name := range a.allPlaces() {
			if i < 10 {
				_, usb := a.stores.find(name)
				v.Places = append(v.Places, place{name, a.look(name, users), usb, usb && a.stores.away(name)})
			} else {
				v.Rest++
			}
		}
		if page == "files" {
			v.Place, _, _ = strings.Cut(cleanPath(r.URL.Query().Get("pfad")), "/")
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := a.pages[page].Execute(w, v); err != nil {
		log.Printf("Seite %s: %v", page, err)
	}
}

// allPlaces enthält auch externe Platten, die gerade nicht angeschlossen sind.
func (a *app) allPlaces() []string {
	list := a.places()
	for _, s := range a.stores.list() {
		if !slices.Contains(list, s.Name) {
			list = append(list, s.Name)
		}
	}
	slices.Sort(list)
	return list
}

// places sind die Ordner der obersten Ebene, deren Inhalt da ist.
func (a *app) places() []string {
	var list []string
	all, _ := fs.ReadDir(a.data.FS(), ".")
	for _, e := range all {
		if e.IsDir() && !unseen(e.Name()) && !a.stores.away(e.Name()) {
			list = append(list, e.Name())
		}
	}
	return list
}

var pageKey = []byte(rand.Text())

// genuine unterschreibt eine Meldung in der Adresse. Sonst könnte ein fremder Link jeden Text auf der Anmeldeseite zeigen.
func genuine(ok, bad string) string {
	m := hmac.New(sha256.New, pageKey)
	fmt.Fprintf(m, "%q %q", ok, bad)
	return hex.EncodeToString(m.Sum(nil)[:16])
}

// back leitet nach einem Formular zurück und zeigt Erfolg oder Fehler an.
func back(w http.ResponseWriter, r *http.Request, to url.URL, ok string, err error) {
	q := to.Query()
	if err != nil {
		log.Printf("%s: %v", r.URL.Path, err)
		ok = ""
		q.Set("fehler", err.Error())
	} else {
		q.Set("ok", ok)
	}
	q.Set("siegel", genuine(ok, q.Get("fehler")))
	to.RawQuery = q.Encode()
	http.Redirect(w, r, to.String(), http.StatusSeeOther)
}

// ensureCert erzeugt beim ersten Start ein selbst signiertes Zertifikat.
func ensureCert(certFile, keyFile string) error {
	if _, err := tls.LoadX509KeyPair(certFile, keyFile); err == nil {
		return nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return err
	}
	host, _ := os.Hostname()
	tpl := x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: host},
		DNSNames:     []string{host, host + ".local", host + ".fritz.box"},
		NotBefore:    time.Now().Add(-24 * time.Hour),
		NotAfter:     time.Now().AddDate(10, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, &tpl, &tpl, &key.PublicKey, key)
	if err != nil {
		return err
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600); err != nil {
		return err
	}
	return os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
}
