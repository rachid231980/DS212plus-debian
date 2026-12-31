// Platten schlafen legen. Der Zeitgeber in der Platte (hdparm -S) reicht allein nicht:
// Die Temperaturabfrage alle 30 Sekunden kann ihn immer wieder zurücksetzen.
package main

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type diskIdle struct {
	count string
	since time.Time
}

// ioCount zählt echte Zugriffe. SMART-Abfragen zählt der Kernel dort nicht mit.
func ioCount(dev string) string {
	b, _ := os.ReadFile("/sys/block/" + filepath.Base(dev) + "/stat")
	return parseIOCount(string(b))
}

// parseIOCount: Feld 1 und 5 sind die abgeschlossenen Lese- und Schreibzugriffe. Leer = nicht lesbar.
func parseIOCount(stat string) string {
	f := strings.Fields(stat)
	if len(f) < 5 {
		return ""
	}
	return f[0] + " " + f[4]
}

// idleDisks nennt wache Platten, die minutes lang niemand benutzt hat. seen merkt sich den letzten Stand.
func idleDisks(seen map[string]diskIdle, drives []drive, minutes int, now time.Time, count func(string) string) []string {
	var list []string
	for _, d := range drives {
		if d.USB {
			continue
		}
		c, old := count(d.Device), seen[d.Device]
		if c == "" || c != old.count {
			seen[d.Device] = diskIdle{c, now}
			continue
		}
		if minutes > 0 && !d.Asleep && now.Sub(old.since) >= time.Duration(minutes)*time.Minute {
			list = append(list, d.Device)
			seen[d.Device] = diskIdle{c, now} // klappt es nicht, erst nach der vollen Zeit wieder
		}
	}
	return list
}

func (a *app) sleepDisks() {
	seen := map[string]diskIdle{}
	for ; ; time.Sleep(time.Minute) {
		a.mon.mu.Lock()
		drives := a.mon.last.Drives
		a.mon.mu.Unlock()
		for _, dev := range idleDisks(seen, drives, a.dev.get().Spindown, time.Now(), ioCount) {
			if err := a.dev.exec("hdparm", "-q", "-y", dev); err != nil {
				log.Printf("Ruhezustand: %v", err)
			}
		}
	}
}
