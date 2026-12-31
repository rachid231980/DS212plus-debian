#!/usr/bin/env python3
"""Zeigt oder aendert den Schreibschutz des Speicherchips M25P32 (Statusregister).

  zeigen  nur lesen
  oeffnen untere Haelfte (0-2 MB: Bootloader und Kernelbereich) freigeben, obere bleibt gesperrt
  sperren Auslieferungszustand: ganzer Chip gesperrt

Laeuft als root auf dem NAS, spi-nor darf nicht geladen sein.
"""
import ctypes
import fcntl
import os
import struct
import sys
import time

GERAET = "/sys/bus/spi/devices/spi0.0"
TREIBER = "/sys/bus/spi/drivers/spidev"
GESPERRT, HALB = 0x9C, 0x98  # Bit 7 Riegel, Bits 4-2: 7 = alles, 6 = obere Haelfte


def schreib(pfad, text):
    with open(pfad, "w") as f:
        f.write(text)


class Chip:
    def __enter__(self):
        if os.path.exists(GERAET + "/driver"):
            sys.exit("ABGELEHNT: Der Speicher ist noch angemeldet (spi-nor).")
        schreib(GERAET + "/driver_override", "spidev\n")
        schreib(TREIBER + "/bind", "spi0.0")
        self.fd = os.open("/dev/spidev0.0", os.O_RDWR)
        return self

    def __exit__(self, *_):
        os.close(self.fd)
        schreib(TREIBER + "/unbind", "spi0.0")
        schreib(GERAET + "/driver_override", "\n")

    def sende(self, daten, antwort=0):
        n = len(daten) + antwort
        tx = ctypes.create_string_buffer(daten + b"\0" * antwort, n)
        rx = ctypes.create_string_buffer(n)
        fcntl.ioctl(self.fd, 0x40206B00, struct.pack(
            "QQIIHBBBBBB", ctypes.addressof(tx), ctypes.addressof(rx), n, 10000000, 0, 8, 0, 0, 0, 0, 0))
        return rx.raw[len(daten):]


def status(chip):
    if chip.sende(b"\x9f", 3) != b"\x20\x20\x16":
        sys.exit("ABGELEHNT: unbekannter Speicherchip.")
    return chip.sende(b"\x05", 1)[0]


def setze(chip, soll):
    """Nur zwischen den zwei bekannten Zustaenden wechseln."""
    ist = status(chip)
    if ist not in (GESPERRT, HALB):
        sys.exit(f"ABGELEHNT: unerwarteter Zustand {ist:#04x}.")
    if ist != soll:
        chip.sende(b"\x06")
        chip.sende(bytes([0x01, soll]))
        for _ in range(100):
            time.sleep(0.01)
            if not chip.sende(b"\x05", 1)[0] & 1:
                break
        chip.sende(b"\x04")
    return status(chip)


def text(s):
    return {GESPERRT: "ganzer Chip gesperrt", HALB: "obere Haelfte gesperrt, untere offen"}.get(s, "unerwartet") + f" ({s:#04x})"


def main(chip, was):
    if was == "zeigen":
        print("Schreibschutz:", text(status(chip)))
        return 0
    soll = {"oeffnen": HALB, "sperren": GESPERRT}[was]
    ist = setze(chip, soll)
    print("Schreibschutz:", text(ist))
    if ist != soll:
        print("FEHLER: Der Chip nimmt die Aenderung nicht an, der Riegel ist vermutlich fest verdrahtet.")
        return 5
    return 0


if __name__ == "__main__":
    if len(sys.argv) != 2 or sys.argv[1] not in ("zeigen", "oeffnen", "sperren"):
        sys.exit(__doc__)
    with Chip() as c:
        code = main(c, sys.argv[1])
    sys.exit(code)
