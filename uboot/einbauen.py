#!/usr/bin/env python3
"""Schreibt eine Startdatei (uImage) an die Stelle von Synologys Kernel: Bereich "zImage" (mtd1).

Laeuft als root auf dem NAS. Ohne --schreiben wird nur geprueft. Der Bereich mit dem
originalen Bootloader (mtd0) wird nie zum Schreiben geoeffnet.
"""
import argparse
import fcntl
import hashlib
import os
import signal
import struct
import sys
import zlib

MEMERASE = 0x40084D02
AUFTEILUNG = [
    ("RedBoot", 0x000000, 0x080000),
    ("zImage", 0x080000, 0x200000),
    ("rd.gz", 0x280000, 0x140000),
    ("vendor", 0x3C0000, 0x010000),
    ("RedBoot config", 0x3D0000, 0x020000),
    ("FIS directory", 0x3F0000, 0x010000),
]
ZIEL = 1


def sag(text):
    try:
        print(text, flush=True)
    except OSError:
        pass  # Verbindung weg: trotzdem sauber zu Ende schreiben


def halt(code, text):
    sag(text)
    sys.exit(code)


def summe(daten):
    return hashlib.sha256(daten).hexdigest()


def lies(fd, ab, laenge):
    teile = []
    while laenge:
        teil = os.pread(fd, min(laenge, 65536), ab)
        if not teil:
            raise OSError("Speicher endet zu frueh")
        teile.append(teil)
        ab += len(teil)
        laenge -= len(teil)
    return b"".join(teile)


def bereich(nr):
    fd = os.open(f"/dev/mtd{nr}ro", os.O_RDONLY)
    try:
        return lies(fd, 0, AUFTEILUNG[nr][2])
    finally:
        os.close(fd)


def pruefe_aufteilung(attrappe):
    for nr, (name, ab, groesse) in enumerate(AUFTEILUNG):
        def wert(was):
            with open(f"/sys/class/mtd/mtd{nr}/{was}") as f:
                return f.read().strip()
        soll = (f"NAND simulator partition {nr}", "nand") if attrappe else (name, "nor")
        try:
            ist = (wert("name"), wert("type"))
            lage = (int(wert("offset")), int(wert("size")))
        except OSError:
            halt(2, "ABGELEHNT: Der Speicher ist nicht angemeldet.")
        if ist != soll or lage != (ab, groesse):
            halt(2, f"ABGELEHNT: mtd{nr} ist {ist} bei {lage}, erwartet {soll} bei {(ab, groesse)}.")
    with open(f"/sys/class/mtd/mtd{ZIEL}/erasesize") as f:
        return int(f.read())


def pruefe_datei(daten):
    if len(daten) < 64 or len(daten) > AUFTEILUNG[ZIEL][2]:
        halt(3, "ABGELEHNT: Die Datei hat eine unpassende Groesse.")
    magic, hcrc, _, groesse, laden, start, dcrc, system, arch, typ, packung, name = struct.unpack(">7I4B32s", daten[:64])
    kopf = daten[:4] + b"\0\0\0\0" + daten[8:64]
    if magic != 0x27051956 or zlib.crc32(kopf) != hcrc:
        halt(3, "ABGELEHNT: Das ist keine Startdatei (uImage).")
    if (system, arch, typ, packung) != (5, 2, 2, 0):
        halt(3, "ABGELEHNT: Diese Startdatei ist kein ARM-Linux-Kernel.")
    if len(daten) < 64 + groesse or zlib.crc32(daten[64:64 + groesse]) != dcrc:
        halt(3, "ABGELEHNT: Die Startdatei ist beschaedigt.")
    return f'{name.rstrip(bytes(1)).decode("latin1")}, {groesse} Bytes, laedt nach {laden:#010x}, startet bei {start:#010x}'


def schreibe(fd, ab, soll):
    """Einen Block loeschen, schreiben und zuruecklesen, hoechstens dreimal."""
    for _ in range(3):
        try:
            if lies(fd, ab, len(soll)) == soll:
                return True
            fcntl.ioctl(fd, MEMERASE, struct.pack("II", ab, len(soll)))
            if lies(fd, ab, len(soll)) != b"\xff" * len(soll):
                sag(f"Block {ab:#x}: Loeschen ohne Wirkung, Schreibschutz?")
                continue
            if os.pwrite(fd, soll, ab) == len(soll) and lies(fd, ab, len(soll)) == soll:
                return True
        except OSError as e:
            sag(f"Block {ab:#x}: {e}")
    return False


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("datei")
    p.add_argument("--summe", required=True, help="SHA256 der Datei")
    p.add_argument("--vorher", required=True, help="SHA256, die der Bereich jetzt haben muss")
    p.add_argument("--schreiben", action="store_true")
    p.add_argument("--attrappe", action="store_true", help="nur am Simulator nandsim ueben")
    a = p.parse_args()
    for s in (signal.SIGHUP, signal.SIGINT, signal.SIGTERM, signal.SIGPIPE):
        signal.signal(s, signal.SIG_IGN)

    block = pruefe_aufteilung(a.attrappe)
    with open(a.datei, "rb") as f:
        neu = f.read()
    if summe(neu) != a.summe:
        halt(3, "ABGELEHNT: Die Pruefsumme der Datei stimmt nicht.")
    sag("Datei: " + pruefe_datei(neu))
    alles = [bereich(nr) for nr in range(len(AUFTEILUNG))]
    alt = alles[ZIEL]
    if summe(alt) != a.vorher:
        halt(4, "ABGELEHNT: Im Bereich steht etwas anderes als erwartet.")

    neu += b"\xff" * (-len(neu) % block)
    soll = neu + alt[len(neu):]
    sag(f"Geschrieben werden {len(neu) // block} Bloecke zu {block // 1024} KB in mtd{ZIEL}, sonst nichts.")
    if not a.schreiben:
        halt(0, "NUR GEPRUEFT: nichts geschrieben.")

    code, text = 0, "OK: geschrieben und zurueckgelesen."
    fd = os.open(f"/dev/mtd{ZIEL}", os.O_RDWR)
    try:
        for ab in range(0, len(neu), block):
            if not schreibe(fd, ab, neu[ab:ab + block]):
                sag(f"FEHLER in Block {ab:#x}, stelle den alten Inhalt wieder her.")
                heil = all([schreibe(fd, b, alt[b:b + block]) for b in range(0, ab + block, block)])
                soll = alt
                code, text = (8, "ZURUECKGENOMMEN: Der alte Inhalt steht wieder da.") if heil else (9, "FEHLER: mtd1 ist unvollstaendig. NAS nicht ausschalten.")
                break
    finally:
        os.close(fd)

    nachher = [bereich(nr) for nr in range(len(AUFTEILUNG))]
    if code != 9 and nachher[ZIEL] != soll:
        code, text = 9, "FEHLER: mtd1 stimmt beim zweiten Lesen nicht. NAS nicht ausschalten."
    for nr in range(len(AUFTEILUNG)):
        if nr != ZIEL and nachher[nr] != alles[nr]:
            code, text = 9, f"FEHLER: mtd{nr} hat sich veraendert. NAS nicht ausschalten."
    sag(f"mtd0 (Bootloader) unveraendert: {'ja' if nachher[0] == alles[0] else 'NEIN'}")
    sag(f"mtd1 jetzt: {summe(nachher[ZIEL])}")
    halt(code, text)


main()
