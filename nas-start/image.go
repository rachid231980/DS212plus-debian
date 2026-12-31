package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"strings"
	"time"
)

const (
	imageMagic   = 0x27051956
	imageHeader  = 64
	uBootStart   = 0x00600000 // ab hier liegt U-Boot selbst im RAM
	maxImageData = uBootStart - kernelLoad
)

// buildImage hängt die Gerätebeschreibung an den Kernel und setzt den
// Vorspann davor, den das alte U-Boot erwartet (wie mkimage -T kernel).
func buildImage(kernel, dtb []byte, name string, t time.Time) ([]byte, error) {
	if len(kernel) < 0x30 || binary.LittleEndian.Uint32(kernel[0x24:]) != 0x016f2818 {
		return nil, errors.New("der Kernel ist kein ARM-zImage")
	}
	// Der Kernel sucht die Gerätebeschreibung genau an seinem Ende.
	if size := binary.LittleEndian.Uint32(kernel[0x2c:]) - binary.LittleEndian.Uint32(kernel[0x28:]); int(size) != len(kernel) {
		return nil, fmt.Errorf("Kernel-Datei hat %d Bytes, laut Vorspann sind es %d", len(kernel), size)
	}
	if len(dtb) < 8 || binary.BigEndian.Uint32(dtb) != 0xd00dfeed || int(binary.BigEndian.Uint32(dtb[4:])) != len(dtb) {
		return nil, errors.New("die Gerätebeschreibung ist beschädigt")
	}
	data := append(append([]byte{}, kernel...), dtb...)
	if len(data) > maxImageData {
		return nil, fmt.Errorf("Startdatei zu groß: %d Bytes würden U-Boot überschreiben", len(data))
	}
	h := make([]byte, imageHeader, imageHeader+len(data))
	be := binary.BigEndian
	be.PutUint32(h[0:], imageMagic)
	be.PutUint32(h[8:], uint32(t.Unix()))
	be.PutUint32(h[12:], uint32(len(data)))
	be.PutUint32(h[16:], kernelLoad)
	be.PutUint32(h[20:], kernelLoad)
	be.PutUint32(h[24:], crc32.ChecksumIEEE(data))
	h[28], h[29], h[30], h[31] = 5, 2, 2, 0 // Linux, ARM, Kernel, nicht gepackt
	copy(h[32:63], name)
	be.PutUint32(h[4:], crc32.ChecksumIEEE(h)) // Prüfsumme mit leerem Feld
	return append(h, data...), nil
}

type imageInfo struct {
	Name         string
	Size         int
	Load, Entry  uint32
	OS, Arch     byte
	Type, Packed byte
}

// readImage prüft beide Prüfsummen und liest den Vorspann.
func readImage(b []byte) (imageInfo, error) {
	var i imageInfo
	be := binary.BigEndian
	if len(b) < imageHeader || be.Uint32(b) != imageMagic {
		return i, errors.New("kein U-Boot-Image")
	}
	h := append([]byte{}, b[:imageHeader]...)
	want := be.Uint32(h[4:])
	be.PutUint32(h[4:], 0)
	if crc32.ChecksumIEEE(h) != want {
		return i, errors.New("Prüfsumme des Vorspanns falsch")
	}
	i = imageInfo{Name: strings.TrimRight(string(h[32:]), "\x00"), Size: int(be.Uint32(h[12:])),
		Load: be.Uint32(h[16:]), Entry: be.Uint32(h[20:]), OS: h[28], Arch: h[29], Type: h[30], Packed: h[31]}
	if len(b) < imageHeader+i.Size || crc32.ChecksumIEEE(b[imageHeader:imageHeader+i.Size]) != be.Uint32(h[24:]) {
		return i, errors.New("Prüfsumme der Daten falsch")
	}
	return i, nil
}
