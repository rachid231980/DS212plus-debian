#!/bin/sh
# Laeuft auf dem NAS, aufgerufen von einspielen.ps1. $1 = erwartete Pruefsumme.
# Tauscht nas-web aus. Startet die neue Version nicht richtig, kommt die alte zurueck.
NEU=/usr/local/bin/nas-web.neu # nicht in /run, dort darf nichts ausgefuehrt werden
ZIEL=/usr/local/bin/nas-web
ende() { rm -f "$NEU" /run/einspielen.sh; echo "$2"; exit "$1"; }

# Der Dienst haengt USB-Platten in seinem eigenen Bereich ein, "mountpoint" sieht sie von hier nicht.
# Offene Dateien unter /srv/nas: Hochladen, Herunterladen, Verschieben oder Kopieren.
beschaeftigt() {
  p=$(systemctl show -p MainPID --value nas-web)
  [ "${p:-0}" -gt 0 ] || return 1
  grep -q ' /run/nas-web/usb ' "/proc/$p/mountinfo" || ls -l "/proc/$p/fd" 2>/dev/null | grep -q -- '-> /srv/nas/'
}

laeuft() {
  rm -f /run/nas-luefter
  systemctl reset-failed nas-web nas-luefter 2>/dev/null
  systemctl restart nas-luefter nas-web
  n=0
  while [ $n -lt 30 ]; do
    sleep 1; n=$((n+1))
    if [ -s /run/nas-luefter ] && curl -ksf -m 3 -o /dev/null https://127.0.0.1/; then
      sleep 4
      systemctl -q is-active nas-web && systemctl -q is-active nas-luefter && return 0
    fi
  done
  return 1
}

beschaeftigt && ende 8 "WARTET: Das NAS kopiert gerade oder uebertraegt Dateien. Nichts geaendert, spaeter nochmal."
[ "$(sha256sum < "$NEU" | cut -d' ' -f1)" = "$1" ] || ende 3 "ABGELEHNT: Die Datei kam nicht vollstaendig an. Nichts geaendert."
chmod 755 "$NEU"
"$NEU" -h 2>&1 | grep -q luefter || ende 4 "ABGELEHNT: Das ist kein nas-web fuer dieses NAS. Nichts geaendert."

cp -p "$ZIEL" "$ZIEL.alt" && mv "$NEU" "$ZIEL" && sync || ende 5 "FEHLER: Schreiben auf die Karte ging nicht."
laeuft && ende 0 "OK: Neue Version laeuft."

journalctl -u nas-web -u nas-luefter -n 15 --no-pager -o cat
mv "$ZIEL.alt" "$ZIEL"; sync
laeuft && ende 6 "ZURUECKGENOMMEN: Die neue Version startete nicht, die alte laeuft wieder."
ende 7 "FEHLER: Auch die alte Version startet nicht."
