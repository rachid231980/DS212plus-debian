package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
)

var errDTB = errors.New("die Gerätebeschreibung ist beschädigt oder unvollständig")

const nop = 4 // Füllwort der Gerätebeschreibung, der Kernel überspringt es

// walkDTB ruft visit für jede Eigenschaft auf. at zeigt auf den Wert, die zwölf Bytes
// davor sind Kennung, Länge und Name.
func walkDTB(dtb []byte, visit func(path []string, name string, at, size int) error) error {
	be := binary.BigEndian
	if len(dtb) < 40 || be.Uint32(dtb) != 0xd00dfeed || int(be.Uint32(dtb[4:])) != len(dtb) {
		return errDTB
	}
	pos, names := int(be.Uint32(dtb[8:])), int(be.Uint32(dtb[12:]))
	cstr := func(i int) (string, bool) {
		if i < 0 || i >= len(dtb) {
			return "", false
		}
		n := bytes.IndexByte(dtb[i:], 0)
		if n < 0 {
			return "", false
		}
		return string(dtb[i : i+n]), true
	}
	var path []string
	for {
		if pos+4 > len(dtb) {
			return errDTB
		}
		token := be.Uint32(dtb[pos:])
		pos += 4
		switch token {
		case 1: // Knoten beginnt
			name, ok := cstr(pos)
			if !ok {
				return errDTB
			}
			path = append(path, name)
			pos = (pos + len(name) + 1 + 3) &^ 3
		case 2: // Knoten endet
			if len(path) == 0 {
				return errDTB
			}
			path = path[:len(path)-1]
		case 3: // Eigenschaft
			if pos+8 > len(dtb) {
				return errDTB
			}
			size, nameAt := int(be.Uint32(dtb[pos:])), names+int(be.Uint32(dtb[pos+4:]))
			pos += 8
			end := (pos + size + 3) &^ 3
			name, ok := cstr(nameAt)
			if !ok || size > len(dtb)-pos || end > len(dtb) {
				return errDTB
			}
			if err := visit(path, name, pos, size); err != nil {
				return err
			}
			pos = end
		case nop:
		case 9: // Ende
			return nil
		default:
			return errDTB
		}
	}
}

// fixDTB passt Debians Beschreibung der DS212 an die DS212+ an. Alles davon ist am Gerät geprüft:
//   - Der Netzwerkbaustein sitzt an Adresse 1 statt 8 (Synologys Board-Tabelle, SYNO_DS212_INFO).
//   - Den Lüfter stellt der Kleincontroller an ttyS1. Der Knoten gpio-fan wirkt nicht, und sein „Alarm“
//     ist der Drehzahlmesser: 65 Meldungen je Sekunde, rund 16 % Rechenleistung. Er wird abgeschaltet.
//   - Die Uhr ist ein Ricoh RS5C372 an 0x32, nicht der S35390A an 0x30.
func fixDTB(dtb []byte, phy uint32) ([]byte, error) {
	be := binary.BigEndian
	out := bytes.Clone(dtb)
	done := map[string]int{}
	err := walkDTB(dtb, func(path []string, name string, at, size int) error {
		node := path[max(len(path)-1, 0):]
		if len(node) == 0 {
			return nil
		}
		value := string(dtb[at : at+size])
		switch node[0] + "/" + name {
		case "ethernet-phy@0/reg":
			if len(path) < 2 || !strings.HasPrefix(path[len(path)-2], "mdio-bus") {
				return nil
			}
			if value != "\x00\x00\x00\x08" {
				return fmt.Errorf("der Netzwerkbaustein steht auf Adresse %x, erwartet war 8", value)
			}
			be.PutUint32(out[at:], phy)
			done["Netzwerkbaustein"]++
		case "gpio-fan-100-15-35-1/status":
			if value != "okay\x00" {
				return fmt.Errorf("der Lüftertreiber steht auf %q, erwartet war okay", value)
			}
			copy(out[at:], "fail\x00") // gleich lang, alles außer okay heißt aus
			done["Lüfter"]++
		case "rs5c372@32/status":
			if value != "disabled\x00" {
				return fmt.Errorf("die Uhr RS5C372 steht auf %q, erwartet war disabled", value)
			}
			be.PutUint32(out[at-8:], 5)
			copy(out[at:], "okay\x00\x00\x00\x00")
			be.PutUint32(out[at+8:], nop)
			done["Uhr an"]++
		case "s35390a@30/status":
			if value != "okay\x00" {
				return fmt.Errorf("die Uhr S35390A steht auf %q, erwartet war okay", value)
			}
			copy(out[at:], "fail\x00")
			done["Uhr aus"]++
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, k := range []string{"Netzwerkbaustein", "Lüfter", "Uhr an", "Uhr aus"} {
		if done[k] != 1 {
			return nil, fmt.Errorf("Korrektur %q passt %d-mal, erwartet war 1", k, done[k])
		}
	}
	return out, nil
}
