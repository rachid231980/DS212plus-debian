# Zweite Startstufe

Ein neues U-Boot (2026.07), das der originale Bootloader wie einen Kernel startet. Es lädt dann Debian von USB oder Festplatte. Der originale Bootloader bleibt unverändert.

- Es enthält keinen Befehl, der den Flash beschreibt (`sf`, `mtd`, `saveenv` fehlen).
- Es sucht `extlinux/extlinux.conf` zuerst auf USB, dann auf den Platten.
- **Nur für die DS212+.** Ein U-Boot, das den originalen Bootloader ersetzt, ist hier bewusst nicht dabei: Es ist nie an einem Gerät gelaufen.

## Bauen

Unter Linux oder WSL mit `gcc-arm-linux-gnueabi`, `make`, `bison`, `flex`, `bc`, `libssl-dev`, `libgnutls28-dev` und `python3`. Zuerst [`u-boot-v2026.07.tar.gz`](https://github.com/u-boot/u-boot/archive/refs/tags/v2026.07.tar.gz) in diesen Ordner laden, dann:

```sh
sh bauen-stufe2.sh
```

Das Skript prüft die Prüfsumme und baut `stufe2.uImage`, rund 323 KB. Es schreibt nichts auf das NAS.

| Änderung | Warum |
|---|---|
| `dateien/board/Synology/ds212p` | Board der DS212+: Plattenstrom, Lämpchen, Netzwerkadresse aus dem Flash |
| `0002-…patch` | wartet, bis die Platten angelaufen sind (von lepirlouit) |
| `0003-…patch` | Absturz im SPI-Treiber, weil der alte Bootloader die Prüfung für ungerade Adressen eingeschaltet lässt |
| `0004-…patch` | Sonst startet nur Platte 1, auch wenn sie ausgefallen ist |

## Einbauen

**Das kann dein NAS unbrauchbar machen, und DSM startet danach nicht mehr.** Um `mtd1` zu öffnen, muss der Schreibschutz der unteren Hälfte auf. Dort liegt auch der Bootloader. Das Programm schreibt nicht in seinen Bereich, aber der Schutz des Chips fehlt in diesen Sekunden.

Vorher muss alles davon stimmen:

- Die Flash-Sicherung liegt an zwei Orten, ihre Prüfsumme stimmt.
- Die Startstufe hat Debian aus dem Arbeitsspeicher gestartet, auch ohne Eingriff ([Schritt 5](../docs/einbau.md#5-zweite-startstufe-im-arbeitsspeicher-testen)).
- Der serielle Adapter ist angeschlossen und beide Richtungen gehen.
- Das NAS hängt an einer sicheren Steckdose. Es darf währenddessen nicht ausgehen.

Prüfsummen am PC bestimmen, die zweite aus der eigenen Sicherung:

```sh
sha256sum stufe2.uImage
dd if=spi_flash.bin bs=64k skip=8 count=32 | sha256sum     # was jetzt in mtd1 steht
```

`einbauen.py`, `schreibschutz.py`, `einbauen.sh` und `stufe2.uImage` auf das NAS kopieren, dort als root:

```sh
python3 schreibschutz.py zeigen                            # nur lesen, erwartet 0x9c
sh einbauen.sh stufe2.uImage SUMME-DER-DATEI SUMME-VON-MTD1
```

Das Programm lehnt ab, wenn Aufteilung, Datei oder Inhalt von `mtd1` nicht genau passen. Es liest jeden Block zurück, stellt bei einem Fehler den alten Inhalt wieder her und vergleicht am Ende alle Bereiche. Danach wird der Chip wieder gesperrt.

| Code | Bedeutung |
|---|---|
| 0 | eingebaut, alles geprüft |
| 1 bis 5 | abgelehnt, nichts geschrieben |
| 6 | **Chip ist noch offen:** `python3 schreibschutz.py sperren` wiederholen |
| 8 | zurückgenommen, der alte Inhalt steht wieder da |
| 9 | **NAS nicht ausschalten.** Inhalt mit der Sicherung vergleichen |

## Zurück zu DSM

Synologys Kernel aus der Sicherung holen und genauso einbauen. Die Teile sind geprüft, der ganze Weg ist noch nie gegangen worden.

```sh
dd if=spi_flash.bin of=mtd1-original.bin bs=64k skip=8 count=32
sh einbauen.sh mtd1-original.bin SUMME-DER-DATEI SUMME-VON-MTD1-JETZT
```

`SUMME-VON-MTD1-JETZT` steht am Ende der Ausgabe des ersten Einbaus („mtd1 jetzt“).

## Lizenz

Dieser Ordner steht unter der [GPL-2.0](LICENSE) wie U-Boot. Dateien mit eigenem Vermerk: GPL-2.0 oder neuer. Der Board-Code baut auf [lepirlouit/debian-synology-ds212j](https://github.com/lepirlouit/debian-synology-ds212j) und `board/Synology/ds109` aus U-Boot auf.
