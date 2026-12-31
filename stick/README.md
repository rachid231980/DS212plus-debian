# Debian für Speicherkarte oder USB-Stick

Debian 12 (armel) mit `nas-web`, Lüfterregelung und Samba. Der Flash-Speicher und die Platten bleiben unberührt: Das Paket `flash-kernel` ist gesperrt, der Treiber `spi_nor` abgeschaltet.

| Datei | Zweck |
|---|---|
| `bauen.sh` | baut das Abbild, arbeitet nur mit Dateien |
| `pruefen.sh` | prüft das fertige Abbild |
| `schreiben.ps1` | **löscht den Stick** und schreibt das Abbild |
| `start/extlinux.conf` | sagt der zweiten Startstufe, wo Debian liegt |

## Bauen

In einer Debian-12-Umgebung als root, zum Beispiel WSL. Auf einem PC muss sie ARM-Programme ausführen können (Paket `qemu-user-static`).

```sh
mkdir -p /root/stick/ein
# hineinlegen: nas-web-arm, nas-web.service, nas-luefter.service, extlinux.conf, dazu:
cp debian-start/senden/ds212p.dtb  /root/stick/ein/          # aus "nas-start bauen"
echo 00:11:32:aa:bb:cc           > /root/stick/ein/mac        # vom Aufkleber deines NAS
cp ~/.ssh/id_ed25519_nas.pub       /root/stick/ein/authorized_keys
ZEITZONE=Europe/Berlin bash bauen.sh && bash pruefen.sh
```

Das Abbild liegt danach in `/root/stick/aus/nas-stick.img`, Kernel und Startsystem für den Netzwerkstart in `aus/start`.

**Zugang:** root hat kein Passwort und kommt nur mit deinem SSH-Schlüssel hinein. Am seriellen Kabel fragt das NAS nach einer Anmeldung.
Für den allerersten Test gibt es `SERIELL_OFFEN=1`: Dann ist jeder, der das Kabel ansteckt, ohne Passwort root. Vor dem echten Einsatz `/etc/systemd/system/serial-getty@ttyS0.service.d/test.conf` löschen.

`nas-web` startet erst richtig, wenn mit `nas-web -passwort` ein Passwort gesetzt ist.

**Das Abbild enthält deine Netzwerkadresse. Nicht weitergeben.**

## Schreiben

In einer PowerShell mit Administratorrechten. Kennung und Größe zeigt `Get-Disk | Format-List Number, FriendlyName, UniqueId, Size`. Passt eine Angabe nicht, bricht das Skript ab.

```powershell
.\schreiben.ps1 -Nummer 2 -Kennung "UNIQUEID" -Groesse 32000000000 -Abbild nas-stick.img -Sha256 PRUEFSUMME -Protokoll schreiben.log -NurPruefen
```

`-NurPruefen` schreibt nichts. Ohne diesen Zusatz wird das Laufwerk gelöscht. Danach liest das Skript alles zurück und vergleicht.

Aufteilung: 3,5 GB System (`nas-stick`), 1,5 GB Testdaten unter `/srv/nas` (`nas-test`).
