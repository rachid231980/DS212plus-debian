// Knöpfe und Lämpchen am Gehäuse. Sie hängen am selben Kleincontroller wie der Lüfter.
// Zeichen nach Synologys Startskript und dem Kernel-Treiber „synology microp“ (0x34 bis 0x3B).
package main

import (
	"io"
	"log"
	"time"
)

const (
	keyPower = '0' // am Gerät mitgelesen; der Kopierknopf sendet `

	beep        = "2"
	powerOn     = "4" // Einschaltknopf leuchtet: Oberfläche bereit
	powerBlink  = "5" // blinkt: startet oder fährt herunter
	statusOK    = "8" // grün
	statusAlert = ";" // blinkt orange
)

// watchKeys wartet auf Tastendrücke und ruft bei jedem Druck auf den Einschaltknopf press auf.
func watchKeys(r io.Reader, press func()) error {
	buf := make([]byte, 16)
	for {
		n, err := r.Read(buf)
		for _, key := range buf[:n] {
			if key == keyPower {
				press()
			} else {
				log.Printf("Zeichen vom Gehäuse ohne Aufgabe: %q", key)
			}
		}
		if err != nil {
			return err
		}
	}
}

func (f fanDev) listen(press func()) error {
	p, err := openSerial(f.port)
	if err != nil {
		return err
	}
	defer p.Close()
	return watchKeys(p, press)
}

func statusLamp(problems []string) string {
	if len(problems) > 0 {
		return statusAlert
	}
	return statusOK
}

// lamps zeigt am Gehäuse dasselbe wie die Statuszeile der Oberfläche.
func (a *app) lamps() {
	shown := ""
	for ; ; time.Sleep(tick) {
		s := a.status(nil)
		lamp := statusLamp(s.Problems)
		if !s.Ready || lamp == shown {
			continue
		}
		if err := ds212Fan.send(powerOn, lamp); err != nil {
			log.Printf("Lämpchen: %v", err)
			continue
		}
		shown = lamp
	}
}
