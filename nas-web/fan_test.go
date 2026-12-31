package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fakeFan(t *testing.T) fanDev {
	dir := t.TempDir()
	f := fanDev{port: filepath.Join(dir, "ttyS1"), state: filepath.Join(dir, "stufe")}
	os.WriteFile(f.port, nil, 0o644)
	return f
}

func TestFanCommands(t *testing.T) {
	f := fakeFan(t)
	if f.read() != nil {
		t.Error("Stufe bekannt, bevor etwas gesendet wurde")
	}
	for level := -1; level <= fanMax+1; level++ {
		if err := f.set(level); err != nil {
			t.Fatal(err)
		}
		if got := f.read(); got == nil || got.Level != min(max(level, fanMin), fanMax) {
			t.Errorf("Stufe %d gesetzt, gelesen %+v", level, got)
		}
	}
	// Nur Synologys eigene Werte, sonst nichts: Eine einzelne 1 schaltet das NAS aus.
	want := "W40V23W40V23W40V23W40V31W40V40W40V60W40V75W40V99W40V99"
	if b, _ := os.ReadFile(f.port); string(b) != want {
		t.Errorf("gesendet %q", b)
	}
	if err := (fanDev{port: filepath.Join(t.TempDir(), "fehlt")}).set(1); err == nil {
		t.Error("fehlende Schnittstelle nicht gemeldet")
	}
}

func TestNextLevel(t *testing.T) {
	temp := func(c int) []drive { return []drive{{Temp: c}} }
	for _, c := range []struct {
		name          string
		current, want int
		drives        []drive
	}{
		{"kühl", 1, 1, temp(30)},
		{"heiß", 1, fanMax, temp(55)},
		{"knapp darunter bleibt", 3, 3, temp(37)},
		{"deutlich kühler senkt", 3, 2, temp(36)},
		{"wärmste Platte zählt", 1, 4, []drive{{Temp: 30}, {Temp: 43}}},
		{"alle schlafen", 5, 1, []drive{{Asleep: true}}},
		{"Temperatur fehlt", 1, fanUnsure, []drive{{}}},
		{"keine Platte", 1, fanUnsure, nil},
		{"fehlt, andere heiß", 1, fanMax, []drive{{}, {Temp: 60}}},
	} {
		if got := nextLevel(c.current, c.drives); got != c.want {
			t.Errorf("%s: Stufe %d statt %d", c.name, got, c.want)
		}
	}
}

func TestRunFanEndsAtFullSpeed(t *testing.T) {
	fan := fakeFan(t)
	ctx, cancel := context.WithCancel(context.Background())
	during := 0
	err := runFan(ctx, fan, time.Millisecond, func() []drive {
		if during++; during == 2 {
			if f := fan.read(); f == nil || f.Level != 1 {
				t.Errorf("während der Regelung: %+v", f)
			}
			cancel()
		}
		return []drive{{Temp: 30}}
	}, func() error { t.Error("Ausschalten ohne Hitze"); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if f := fan.read(); f == nil || f.Level != fanMax {
		t.Errorf("nach dem Beenden: %+v", f)
	}
}

func TestStandby(t *testing.T) {
	d := parseSmart("/dev/sda", []byte(`{"smartctl":{"messages":[{"string":"Device is in STANDBY mode, exit(2)"}]}}`))
	if !d.Asleep {
		t.Errorf("Standby nicht erkannt: %+v", d)
	}
}

func TestShutdownWhenTooHot(t *testing.T) {
	fan := fakeFan(t)
	// Ein einzelner Ausreißer darf nicht reichen, zwei Messungen in Folge schon.
	temps := []int{61, 40, 61, 62}
	ctx, cancel := context.WithCancel(context.Background())
	reads, shutdownAt := 0, 0
	err := runFan(ctx, fan, time.Millisecond, func() []drive {
		reads++
		return []drive{{Temp: temps[min(reads, len(temps))-1]}}
	}, func() error {
		shutdownAt = reads
		cancel()
		return nil
	})
	if err != nil || shutdownAt != 4 {
		t.Errorf("Ausschalten bei Messung %d (%v)", shutdownAt, err)
	}
}

func TestPowerButton(t *testing.T) {
	for in, want := range map[string]int{"": 0, "`": 0, "0": 1, "`0": 1, "0``0": 2} {
		pressed := 0
		if err := watchKeys(strings.NewReader(in), func() { pressed++ }); err != io.EOF {
			t.Errorf("%q: %v", in, err)
		}
		if pressed != want {
			t.Errorf("%q: %d-mal ausgeschaltet statt %d", in, pressed, want)
		}
	}
}

func TestLamps(t *testing.T) {
	f := fakeFan(t)
	if err := errors.Join(f.send(powerOn, statusLamp(nil)), f.send(powerOn, statusLamp([]string{"Platte 1 meldet einen Fehler."}))); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(f.port); string(b) != "484;" {
		t.Errorf("gesendet %q", b)
	}
}
