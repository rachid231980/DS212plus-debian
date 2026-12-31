// Lüfterregelung. Bei der DS212+ stellt ein Kleincontroller den Lüfter, nicht der Prozessor.
// Er hört auf die zweite serielle Schnittstelle: W40 setzt den Takt, V23 bis V99 die Leistung in Prozent.
// Am Gerät gemessen am 30.12.2026. Der Kernel-Treiber gpio_fan meldet Erfolg, bewirkt dort aber nichts.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// fanPower sind die Stufen aus Synologys scemd.xml für die DS212+. Andere Werte nicht senden:
// Einzelne Ziffern sind für den Kleincontroller eigene Befehle, 1 schaltet das NAS aus.
var fanPower = []int{23, 31, 40, 60, 75, 99}

const (
	fanMax     = 6
	fanMin     = 1  // nie ganz aus
	fanUnsure  = 3  // wenn eine Temperatur fehlt
	hysteresis = 2  // °C, bevor wieder heruntergeschaltet wird
	critTemp   = 61 // °C, ab hier fährt auch das originale DSM herunter
)

type fanState struct{ Level, Max int }

// fanDev ist der Weg zum Lüfter. Der Kleincontroller meldet seinen Stand nicht zurück,
// deshalb steht die zuletzt gesendete Stufe in state.
type fanDev struct {
	port, state string
	gap         time.Duration
}

var ds212Fan = fanDev{"/dev/ttyS1", "/run/nas-luefter", 300 * time.Millisecond}

func readInt(file string) (int, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(b)))
}

// send schickt Befehle an den Kleincontroller, mit einer Pause dazwischen.
func (f fanDev) send(cmds ...string) error {
	p, err := openSerial(f.port)
	if err != nil {
		return err
	}
	for i, c := range cmds {
		if i > 0 {
			time.Sleep(f.gap)
		}
		if _, err := p.WriteString(c); err != nil {
			return errors.Join(err, p.Close())
		}
	}
	return p.Close()
}

func (f fanDev) set(level int) error {
	level = min(max(level, fanMin), fanMax)
	if err := f.send("W40", fmt.Sprintf("V%02d", fanPower[level-1])); err != nil {
		return fmt.Errorf("Lüfter: %w", err)
	}
	return os.WriteFile(f.state, []byte(strconv.Itoa(level)+"\n"), 0o644)
}

func (f fanDev) read() *fanState {
	if _, err := os.Stat(f.port); err != nil {
		return nil
	}
	level, err := readInt(f.state)
	if err != nil {
		return nil
	}
	return &fanState{Level: level, Max: fanMax}
}

// levelFor ist die Kennlinie: höchste Plattentemperatur zu Stufe.
func levelFor(temp int) int {
	for i, limit := range []int{35, 38, 41, 44, 47} {
		if temp <= limit {
			return i + 1
		}
	}
	return fanMax
}

// nextLevel wählt die neue Stufe. Schlafende Platten zählen als kühl,
// wache Platten ohne Temperatur oder gar keine Platte als unsicher.
func nextLevel(current int, drives []drive) int {
	hot, unsure := 0, len(drives) == 0
	for _, d := range drives {
		switch {
		case d.Asleep:
		case d.Temp <= 0:
			unsure = true
		default:
			hot = max(hot, d.Temp)
		}
	}
	level := fanMin
	if hot > 0 {
		up, down := levelFor(hot), levelFor(hot+hysteresis)
		switch {
		case up >= current:
			level = up
		default:
			level = min(current, down)
		}
	}
	if unsure {
		level = max(level, fanUnsure)
	}
	return level
}

// internalDrives lässt USB-Platten weg, das Gehäuse kühlt sie nicht.
func internalDrives() []drive {
	var drives []drive
	for _, b := range blockDevs() {
		if !b.USB {
			drives = append(drives, smart(b.Dev))
		}
	}
	return drives
}

// tooHot meldet, ob eine interne Platte die Grenze erreicht hat.
func tooHot(drives []drive) bool {
	return slices.ContainsFunc(drives, func(d drive) bool { return d.Temp >= critTemp })
}

// runFan regelt, bis ctx endet, und lässt den Lüfter dann auf voller Stufe.
// Zwei zu heiße Messungen hintereinander fahren das NAS herunter.
func runFan(ctx context.Context, fan fanDev, every time.Duration, read func() []drive, shutdown func() error) error {
	level, hot := fanMax, 0
	for {
		drives := read()
		next := nextLevel(level, drives)
		if !tooHot(drives) {
			hot = 0
		} else if hot++; hot >= 2 {
			log.Printf("Platte ab %d °C, NAS wird heruntergefahren", critTemp)
			if err := shutdown(); err != nil {
				log.Printf("Herunterfahren fehlgeschlagen: %v", err)
			}
		}
		// Jedes Mal schreiben, falls jemand anderes die Stufe verstellt hat.
		if err := fan.set(next); err != nil {
			return errors.Join(err, fan.set(fanMax))
		}
		if next != level {
			log.Printf("Lüfter: Stufe %d", next)
			level = next
		}
		select {
		case <-ctx.Done():
			return fan.set(fanMax)
		case <-time.After(every):
		}
	}
}
