#!/bin/sh
# Laeuft auf dem NAS: Schutz unten oeffnen, Datei nach mtd1 schreiben, Schutz immer wieder schliessen.
# Aufruf: sh einbauen.sh DATEI SHA256-DATEI SHA256-JETZT
cd "$(dirname "$0")" || exit 1
trap '' HUP INT TERM PIPE
weg() { modprobe -r spi-nor ofpart 2>/dev/null; }
weg
python3 schreibschutz.py zeigen || exit 1
python3 schreibschutz.py oeffnen || { python3 schreibschutz.py sperren; exit 5; }
modprobe -C /dev/null ofpart && modprobe -C /dev/null spi-nor && sleep 1
python3 einbauen.py "$1" --summe "$2" --vorher "$3" --schreiben
code=$?
weg
python3 schreibschutz.py sperren || code=6
echo "Ende, Code $code"
exit $code
