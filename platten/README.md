# Umzug auf die Festplatten

Das System zieht von der Speicherkarte auf die Platten, danach kommt die Karte heraus. Die Skripte laufen als root auf dem NAS.

| Datei | Zweck |
|---|---|
| `umzug.sh` | richtet die erste Platte ein und kopiert das laufende System samt Dateien darauf |
| `spiegel.sh` | nimmt die zweite Platte auf, später auch eine Ersatzplatte |
| `gemeinsam.sh` | gemeinsame Teile, wird von beiden gebraucht |

**Beide löschen die gewählte Platte.** Schutz dagegen, die falsche zu treffen:

- Ohne Angabe zeigen sie nur die Platten, mit Seriennummer nur, was passieren würde. Gelöscht wird erst mit `--loeschen`.
- Es zählt die ganze Seriennummer. USB-Platten und die Speicherkarte stehen nie zur Wahl.
- Benutzte Platten und der laufende Spiegel sind gesperrt.
- Seriennummern in der Datei `nicht-loeschen` (eine je Zeile, selbst anlegen) lehnt `umzug.sh` immer ab.

## Aufteilung

| Teil | Größe | Name | Inhalt |
|---|---|---|---|
| 1 | 1 GB | `nas-start` | `/boot`, Spiegel im Format 1.0. Die Startstufe sieht darin ein normales ext4 |
| 2 | 10 GB | `nas-system` | Debian, Spiegel im Format 1.2 |
| 3 | Rest | `nas-daten` | `/srv/nas`, Spiegel im Format 1.2 |

Partitionstabelle GPT. 200 MB bleiben am Ende frei, falls eine Ersatzplatte etwas kleiner ausfällt.

## Ablauf mit den zwei alten Platten aus DSM

Bei einem Spiegel unter DSM (RAID 1 oder SHR mit zwei Platten) enthält jede Platte alle Daten. Darum erst eine umstellen und die andere als Reserve weglegen, am besten mit ihrer Seriennummer in `nicht-loeschen`. **Vorher in DSM nachsehen, ob es wirklich ein Spiegel ist.** Bei „Basic“, JBOD oder RAID 0 liegt auf jeder Platte etwas anderes.

1. Sicherung prüfen: Stichproben öffnen.
2. NAS ausschalten, **eine** Platte einsetzen, Karte stecken lassen, einschalten.
3. `bash umzug.sh` zeigt die Platte. Seriennummer mit dem Aufkleber vergleichen.
4. `bash umzug.sh SERIENNUMMER --loeschen`. Am Ende muss `FERTIG` stehen, sonst Karte stecken lassen.
5. Ausschalten, Karte abziehen, einschalten. Startet es nicht: Karte wieder hinein, die Startstufe sucht immer zuerst auf USB.
6. Dateien aufspielen, einige Tage laufen lassen. Die Oberfläche meldet so lange „nur 1 von 2 Platten“. Das stimmt auch, es gibt noch keinen Schutz.
7. Ausschalten, zweite Platte einsetzen, einschalten, `bash spiegel.sh SERIENNUMMER --loeschen`. Der Abgleich dauert mehrere Stunden. Ab hier gibt es keine alte DSM-Platte mehr.

**Bis der Abgleich fertig ist, liegen die Daten vollständig nur auf der ersten Platte.** Die Sicherung bis dahin aufheben.

## Platte defekt

Ausschalten, defekte Platte tauschen, einschalten, `bash spiegel.sh SERIENNUMMER --loeschen` mit der neuen. Mit nur einer Platte startet das NAS auch, wartet dann aber rund 20 Sekunden länger. Bricht das Aufnehmen ab, denselben Befehl noch einmal geben.

## Was geprüft ist

- **An der DS212+:** Umzug auf die erste Platte (7 Minuten), Kaltstart ohne Karte.
- **An nachgestellten Platten unter Debian 12:** falsche, zu kleine und benutzte Platte werden abgelehnt, zweite Platte aufnehmen, Ausfall beim Schreiben, Start mit nur einer Platte, Ersatzplatte, abgebrochenes Aufnehmen, veraltete Platte steckt wieder mit drin.
- **Noch offen am Gerät:** zwei Platten zugleich, Schlaf der Platten mit dem System darauf.

Üben: `PROBE=1` nimmt statt echter Platten nur Schleifengeräte aus `/root/uebung`, `QUELLE=` das System, das kopiert wird.
