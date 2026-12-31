// Lese-Adresse für Home Assistant und die passende Vorlage samt Handy-Meldungen.
package main

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

type apiStatus struct {
	Ready    bool   `json:"bereit"`
	Problems int    `json:"probleme"`
	Text     string `json:"text"`
	Temp     *int   `json:"temperatur"` // null = alle Platten schlafen
	Free     uint64 `json:"frei_gb"`
	Used     int    `json:"belegt_prozent"`
	Fan      *int   `json:"luefter_stufe"`
	Uptime   string `json:"laufzeit"`
}

// api gibt nur Messwerte heraus und braucht einen eigenen Schlüssel statt des Passworts.
func (a *app) api(w http.ResponseWriter, r *http.Request) {
	key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	want, sum := a.dev.get().HAKey, sha256.Sum256([]byte(key))
	if !ok || want == "" || subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(want)) != 1 {
		http.Error(w, "kein Zugang", http.StatusUnauthorized)
		return
	}
	a.dev.mu.Lock()
	a.dev.haSeen = time.Now()
	a.dev.mu.Unlock()
	o, ready := a.current(r)
	s := apiStatus{Ready: ready, Text: "Alles in Ordnung"}
	if ready {
		list := a.status(r).Problems
		if len(list) > 0 {
			s.Problems, s.Text = len(list), strings.Join(list, " ")
		}
		if t := o.Warmest(); t > 0 {
			s.Temp = &t
		}
		if o.Fan != nil {
			s.Fan = &o.Fan.Level
		}
		s.Free, s.Used, s.Uptime = o.Disk.Free()>>30, o.Disk.Percent(), o.Uptime
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(s)
}

const haTemplate = `rest:
  - resource: ADRESSE/api/status
    # Das NAS hat ein selbst erstelltes Zertifikat.
    verify_ssl: false
    scan_interval: 60
    headers:
      Authorization: "Bearer SCHLUESSEL"
    sensor:
      - name: "NAS Probleme"
        unique_id: nas_web_probleme
        icon: mdi:nas
        value_template: "{{ value_json.probleme }}"
        availability: "{{ value_json.bereit }}"
        json_attributes:
          - text
          - luefter_stufe
          - laufzeit
      - name: "NAS Temperatur"
        unique_id: nas_web_temperatur
        device_class: temperature
        state_class: measurement
        unit_of_measurement: "°C"
        value_template: "{{ value_json.temperatur }}"
        availability: "{{ value_json.temperatur is not none }}"
      - name: "NAS Speicher frei"
        unique_id: nas_web_frei
        device_class: data_size
        state_class: measurement
        unit_of_measurement: "GB"
        value_template: "{{ value_json.frei_gb }}"
        availability: "{{ value_json.bereit }}"
      - name: "NAS Speicher belegt"
        unique_id: nas_web_belegt
        icon: mdi:harddisk
        state_class: measurement
        unit_of_measurement: "%"
        value_template: "{{ value_json.belegt_prozent }}"
        availability: "{{ value_json.bereit }}"

automation nas:
  - id: nas_web_problem
    alias: "NAS meldet ein Problem"
    triggers:
      - trigger: state
        entity_id: sensor.nas_probleme
        not_to:
          - unavailable
          - unknown
        for: "00:05:00"
    conditions:
      - condition: template
        value_template: "{{ trigger.to_state.state | int(0) > trigger.from_state.state | int(0) }}"
    actions:
      - action: notify.HANDY
        data:
          title: "NAS braucht dich"
          message: "{{ state_attr('sensor.nas_probleme', 'text') }}"
  - id: nas_web_weg
    alias: "NAS nicht erreichbar"
    triggers:
      - trigger: state
        entity_id: sensor.nas_probleme
        to: unavailable
        for: "00:15:00"
    actions:
      - action: notify.HANDY
        data:
          title: "NAS nicht erreichbar"
          message: "Seit 15 Minuten keine Antwort. Ist es ausgeschaltet?"
`

var (
	slugRe     = regexp.MustCompile(`[^a-z0-9]+`)
	haReplacer = strings.NewReplacer("ä", "a", "ö", "o", "ü", "u", "ß", "ss", "é", "e", "è", "e", "ë", "e", "'", "", "’", "")
)

// phoneService: Home Assistant macht aus "iPhone von Max" notify.mobile_app_iphone_von_max.
func phoneService(name string) string {
	s := strings.Trim(slugRe.ReplaceAllString(haReplacer.Replace(strings.ToLower(name)), "_"), "_")
	if s == "" {
		s = "MEIN_HANDY"
	}
	return "mobile_app_" + s
}

type haPage struct{ Config, Phone string }

// haCreate zeigt den neuen Schlüssel genau einmal, gespeichert wird nur seine Prüfsumme.
func (a *app) haCreate(w http.ResponseWriter, r *http.Request) {
	key := rand.Text()
	sum := sha256.Sum256([]byte(key))
	if err := a.dev.change(func(s *settings) { s.HAKey = hex.EncodeToString(sum[:]) }); err != nil {
		back(w, r, url.URL{Path: "/system"}, "", err)
		return
	}
	a.dev.mu.Lock()
	a.dev.haSeen = time.Time{}
	a.dev.mu.Unlock()
	a.mon.note("Zugang für Home Assistant erstellt")
	// Die IP statt des Namens: Home Assistant im Container kennt .local-Namen oft nicht.
	host := r.Host
	if n, _, _ := a.sys.Info(); n.IP != "" && !a.demo {
		host = n.IP
		if _, port, err := net.SplitHostPort(r.Host); err == nil {
			host = net.JoinHostPort(n.IP, port)
		}
	}
	scheme := "https://"
	if r.TLS == nil {
		scheme = "http://"
	}
	phone := phoneService(r.PostFormValue("handy"))
	a.render(w, r, "homeassistant", "Home Assistant", haPage{Phone: "notify." + phone,
		Config: strings.NewReplacer("ADRESSE", scheme+host, "SCHLUESSEL", key, "HANDY", phone).Replace(haTemplate)})
}

func (a *app) haRemove(w http.ResponseWriter, r *http.Request) {
	err := errors.New("bitte zuerst bestätigen")
	if r.PostFormValue("sicher") == "ja" {
		err = a.dev.change(func(s *settings) { s.HAKey = "" })
	}
	back(w, r, url.URL{Path: "/system"}, "Home Assistant hat keinen Zugang mehr.", err)
}
