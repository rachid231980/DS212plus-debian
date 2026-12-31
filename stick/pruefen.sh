#!/bin/bash
# Prueft das fertige Abbild, ohne es zu veraendern. Laeuft als root dort, wo es gebaut wurde.
set -u
export LC_ALL=C
B=${BAU:-/root/stick}; R=$B/root; A=$B/aus; IMG=$A/nas-stick.img
schlecht=0
K=$(basename $R/lib/modules/*-marvell)
ok() { if eval "$2" >/tmp/pruef.out 2>&1; then echo "OK      $1"; else echo "FEHLER  $1"; head -5 /tmp/pruef.out; schlecht=$((schlecht+1)); fi; }
im() { chroot "$R" /usr/bin/env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin HOME=/root LC_ALL=C "$@"; }
P2=$(( (3584 + 1) * 1048576 ))

ok "Groesse genau 5120 MB" '[ $(stat -c %s $IMG) = 5368709120 ]'
ok "zwei Partitionen" '[ $(sfdisk -d $IMG | grep -c "type=83") = 2 ]'
ok "Dateisystem System in Ordnung" 'e2fsck -fn "$IMG?offset=1048576"'
ok "Dateisystem Daten in Ordnung" 'e2fsck -fn "$IMG?offset=$P2"'
ok "Name nas-stick" 'dumpe2fs -h "$IMG?offset=1048576" 2>/dev/null | grep -q "volume name: *nas-stick$"'
ok "Name nas-test" 'dumpe2fs -h "$IMG?offset=$P2" 2>/dev/null | grep -q "volume name: *nas-test$"'
ok "Inhalt im Abbild: nas-web gleich" '[ "$(debugfs -R "cat /usr/local/bin/nas-web" "$IMG?offset=1048576" 2>/dev/null | sha256sum)" = "$(sha256sum < $B/ein/nas-web-arm)" ]'

for d in extlinux/extlinux.conf ds212p.dtb; do
  ok "Startdatei im Abbild gleich: $d" '[ "$(debugfs -R "cat /boot/$d" "$IMG?offset=1048576" 2>/dev/null | sha256sum)" = "$(sha256sum < $B/ein/${d##*/})" ]'
done
ok "Verknuepfungen zum Kernel" '[ "$(readlink $R/vmlinuz) $(readlink $R/initrd.img)" = "boot/vmlinuz-$K boot/initrd.img-$K" ]'

ok "flash-kernel nicht installiert" '! im dpkg -s flash-kernel'
ok "flash-kernel gesperrt" 'grep -q "Pin-Priority: -1" $R/etc/apt/preferences.d/kein-flash'
ok "mtd-utils nicht installiert" '! im dpkg -s mtd-utils'
ok "Flash-Treiber gesperrt" 'im modprobe -n -v spi-nor 2>&1 | grep -q "/bin/false"'
ok "Flash-Treiber gesperrt im Startsystem" 'im lsinitramfs /boot/initrd.img-$K | grep -q "modprobe.d/kein-flash.conf"'

im lsinitramfs /boot/initrd.img-$K > /tmp/initrd.txt 2>/dev/null
for m in usb-storage xhci-pci ehci-orion sd_mod ext4 crc32c_generic sata_mv raid1 mv643xx_eth; do
  ok "Startsystem enthaelt $m" "grep -q '/$m.ko' /tmp/initrd.txt || grep -q '/$m.ko' $R/lib/modules/$K/modules.builtin"
done
ok "Startsystem passt durch TFTP" '[ $(stat -c %s $A/start/initrd.img) -lt 33553920 ]'
ok "Kernel mit angehaengter Beschreibung passt" '[ $(stat -c %s $A/start/vmlinuz-$K) -lt 6000000 ]'

for u in nas-web nas-luefter ssh smbd wsdd2 avahi-daemon systemd-networkd systemd-resolved systemd-timesyncd; do
  ok "startet von selbst: $u" "im systemctl is-enabled $u | grep -qx enabled"
done
for u in minidlna nmbd smartmontools; do ok "bleibt aus: $u" "im systemctl is-enabled $u | grep -qx disabled"; done
ok "Dienstdateien fehlerfrei" 'im systemd-analyze verify /etc/systemd/system/nas-web.service /etc/systemd/system/nas-luefter.service 2>&1 | grep -v "Failed to\|SO_PASSCRED" | (! grep .)'
ok "Samba-Vorgaben gueltig" 'im testparm -s'
ok "nas-web startet als ARM-Programm" 'im /usr/local/bin/nas-web -h 2>&1 | grep -q luefter'
ok "root hat kein Passwort" 'grep -q "^root:[!*]" $R/etc/shadow'
ok "nur dein SSH-Schluessel hinterlegt" 'if [ -s $B/ein/authorized_keys ]; then cmp $B/ein/authorized_keys $R/root/.ssh/authorized_keys; else [ ! -e $R/root/.ssh ]; fi'
if [ "${SERIELL_OFFEN:-}" = 1 ]; then echo "ACHTUNG Am seriellen Kabel ist root ohne Passwort angemeldet"
else ok "seriell nur mit Passwort" '! grep -r autologin $R/etc/systemd/system'; fi
ok "SSH nimmt keine Passwoerter" 'im sshd -T 2>&1 | grep -qx "passwordauthentication no"'
ok "SSH laesst root nicht mit Passwort hinein" 'mkdir -p $R/run/sshd; im sshd -T 2>&1 | tee /tmp/sshd.txt | grep -q "^permitrootlogin \(without-password\|prohibit-password\)" || { head -3 /tmp/sshd.txt; false; }'
ok "Netzwerkadresse eingetragen" 'grep -q "^MACAddress=00:11:32:" $R/etc/systemd/network/10-lan.network'
ok "keine Reste vom Bau" '[ ! -e $R/usr/sbin/policy-rc.d ] && [ ! -s $R/etc/machine-id ] && ! mount | grep -q $R'
echo "Fehler: $schlecht | Kernel $K | Startsystem $(( $(stat -c %s $A/start/initrd.img) / 1048576 )) MB | belegt: $(dumpe2fs -h "$IMG?offset=1048576" 2>/dev/null | awk '/^Block count/{b=$3}/^Free blocks/{f=$3}END{print int((b-f)*4/1024)}') MB"
