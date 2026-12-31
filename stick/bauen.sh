#!/bin/bash
# Baut das Debian-Abbild fuer den USB-Stick der DS212+.
# Laeuft als root in einer Debian-12-Umgebung. Arbeitet nur mit Dateien
# unter /root/stick und fasst keine Laufwerke an.
# Erwartet in /root/stick/ein: nas-web-arm, nas-web.service, nas-luefter.service, extlinux.conf,
#   ds212p.dtb       aus "nas-start bauen"
#   mac              Netzwerkadresse vom Aufkleber des NAS, etwa 00:11:32:aa:bb:cc
#   authorized_keys  dein oeffentlicher SSH-Schluessel, der einzige Zugang zur Eingabezeile
# SERIELL_OFFEN=1  zusaetzlich: Wer das serielle Kabel ansteckt, ist ohne Passwort root. Nur zum Testen.
# ZEITZONE=...     Vorgabe Europe/Berlin
set -euo pipefail
export DEBIAN_FRONTEND=noninteractive LC_ALL=C

B=${BAU:-/root/stick}
R=$B/root
SPIEGEL=http://deb.debian.org/debian
MAC=$(cat $B/ein/mac)
[[ $MAC =~ ^00:11:32(:[0-9a-f]{2}){3}$ ]] || { echo "FEHLER: Netzwerkadresse fehlt"; exit 1; }
SERIELL_OFFEN=${SERIELL_OFFEN:-}; ZEITZONE=${ZEITZONE:-Europe/Berlin}
if [ -s $B/ein/authorized_keys ]; then
  { grep -qE '^(ssh-|ecdsa-|sk-)' $B/ein/authorized_keys && ! grep -q PRIVATE $B/ein/authorized_keys; } || { echo "FEHLER: authorized_keys ist kein oeffentlicher Schluessel"; exit 1; }
elif [ "$SERIELL_OFFEN" != 1 ]; then
  echo "FEHLER: ein/authorized_keys fehlt, sonst kommst du nicht hinein"; exit 1
fi

aufraeumen() { for m in dev/pts dev proc sys; do mountpoint -q "$R/$m" && umount "$R/$m"; done; true; }
trap aufraeumen EXIT
im() { chroot "$R" /usr/bin/env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin HOME=/root LC_ALL=C DEBIAN_FRONTEND=noninteractive "$@"; }

echo "SCHRITT 1: Werkzeug"
command -v debootstrap >/dev/null && command -v sfdisk >/dev/null || { apt-get -qq update; apt-get -qq install -y --no-install-recommends debootstrap fdisk >/dev/null; }

# Aufruf mit "abbild": nur das Abbild aus dem fertigen System neu erzeugen.
if [ "${1:-}" != abbild ]; then

echo "SCHRITT 2: Grundsystem"
aufraeumen
# Ein fertiges Grundsystem wird wiederverwendet. Ganz neu: grundsystem.ok loeschen.
if [ ! -e $B/grundsystem.ok ]; then
rm -rf --one-file-system "$R"
debootstrap --arch=armel --variant=minbase --keyring=/usr/share/keyrings/debian-archive-keyring.gpg \
  bookworm "$R" $SPIEGEL > $B/debootstrap.log 2>&1 || { tail -20 $B/debootstrap.log; exit 1; }
touch $B/grundsystem.ok
fi

echo "SCHRITT 3: Vorgaben"
cat > "$R/etc/apt/sources.list" <<EOF
deb $SPIEGEL bookworm main
deb $SPIEGEL bookworm-updates main
deb http://deb.debian.org/debian-security bookworm-security main
EOF
# flash-kernel wuerde den eingebauten Speicher des NAS beschreiben. Nie installieren.
printf 'Package: flash-kernel flash-kernel-installer\nPin: release *\nPin-Priority: -1\n' > "$R/etc/apt/preferences.d/kein-flash"
mkdir -p "$R/etc/modprobe.d"
printf 'blacklist spi_nor\ninstall spi_nor /bin/false\n' > "$R/etc/modprobe.d/kein-flash.conf"
printf '#!/bin/sh\nexit 101\n' > "$R/usr/sbin/policy-rc.d"; chmod 755 "$R/usr/sbin/policy-rc.d"
mount -t proc proc "$R/proc"; mount -t sysfs -o ro sys "$R/sys"; mount --bind /dev "$R/dev"; mount -t devpts devpts "$R/dev/pts"

echo "SCHRITT 4: Pakete"
im apt-get -qq update
im apt-get -y --no-install-recommends install \
  systemd-sysv udev kmod dbus systemd-resolved systemd-timesyncd tzdata \
  linux-image-marvell initramfs-tools zstd \
  procps iproute2 iputils-ping openssh-server ca-certificates curl nano less usbutils fdisk mdadm \
  ntfs-3g minidlna samba samba-vfs-modules logrotate smartmontools hdparm ethtool wsdd2 avahi-daemon \
  > $B/pakete.log 2>&1 || { tail -30 $B/pakete.log; exit 1; }
# systemd-resolved hat resolv.conf ersetzt, im Bau gibt es den Dienst nicht.
rm -f "$R/etc/resolv.conf"; cat /etc/resolv.conf > "$R/etc/resolv.conf"
im apt-get -y --no-install-recommends dist-upgrade >> $B/pakete.log 2>&1

echo "SCHRITT 5: Einstellungen"
echo nas > "$R/etc/hostname"
printf '127.0.0.1 localhost\n127.0.1.1 nas\n::1 localhost ip6-localhost ip6-loopback\n' > "$R/etc/hosts"
ln -sf "/usr/share/zoneinfo/$ZEITZONE" "$R/etc/localtime"; echo "$ZEITZONE" > "$R/etc/timezone"
cat > "$R/etc/fstab" <<EOF
LABEL=nas-stick  /         ext4  noatime,errors=remount-ro  0 1
LABEL=nas-test   /srv/nas  ext4  noatime,nofail             0 2
EOF
mkdir -p "$R/etc/systemd/network" "$R/etc/systemd/resolved.conf.d" "$R/etc/systemd/journald.conf.d" \
  "$R/etc/systemd/system/minidlna.service.d" "$R/etc/systemd/system/serial-getty@ttyS0.service.d" \
  "$R/etc/systemd/system/systemd-networkd-wait-online.service.d"
# Echte Netzwerkadresse vom Aufkleber, der Bootloader meldet nur einen Platzhalter.
printf '[Match]\nType=ether\n\n[Link]\nMACAddress=%s\n\n[Network]\nDHCP=yes\n\n[DHCPv4]\nUseDomains=yes\nClientIdentifier=mac\n' "$MAC" > "$R/etc/systemd/network/10-lan.network"
# ClientIdentifier=mac: Sonst halten manche Router (FritzBox) das NAS fuer ein neues Geraet und geben ihm eine andere Adresse.
: > "$R/etc/default/locale"
# wsdd2 und avahi kuemmern sich um die Namen im Heimnetz.
printf '[Resolve]\nLLMNR=no\nMulticastDNS=no\n' > "$R/etc/systemd/resolved.conf.d/nas.conf"
printf '[Service]\nExecStart=\nExecStart=/lib/systemd/systemd-networkd-wait-online --any --timeout=30\n' > "$R/etc/systemd/system/systemd-networkd-wait-online.service.d/nas.conf"
printf '[Journal]\nStorage=volatile\nRuntimeMaxUse=16M\n' > "$R/etc/systemd/journald.conf.d/nas.conf"
printf '[Unit]\nRequiresMountsFor=/srv/nas\n' > "$R/etc/systemd/system/minidlna.service.d/nas.conf"
# Nur fuer die Testphase: Wer das serielle Kabel ansteckt, ist ohne Passwort angemeldet.
rm -f "$R/etc/systemd/system/serial-getty@ttyS0.service.d/test.conf"
[ "$SERIELL_OFFEN" != 1 ] || printf '[Service]\nExecStart=\nExecStart=-/sbin/agetty --autologin root --keep-baud 115200 - $TERM\n' > "$R/etc/systemd/system/serial-getty@ttyS0.service.d/test.conf"
im passwd -l root >/dev/null
rm -rf "$R/root/.ssh"
if [ -s $B/ein/authorized_keys ]; then install -d -m 700 "$R/root/.ssh"; install -m 600 $B/ein/authorized_keys "$R/root/.ssh/authorized_keys"; fi
# SSH nur mit Schluessel
printf 'PasswordAuthentication no\nX11Forwarding no\n' > "$R/etc/ssh/sshd_config.d/nas.conf"

echo "SCHRITT 6: Oberflaeche"
im id -u nasdaten >/dev/null 2>&1 || im useradd --system --no-create-home --shell /usr/sbin/nologin nasdaten
install -m 755 $B/ein/nas-web-arm "$R/usr/local/bin/nas-web"
install -m 644 $B/ein/nas-web.service $B/ein/nas-luefter.service "$R/etc/systemd/system/"
mkdir -p "$R/srv/nas"
touch "$R/etc/samba/nas-web-shares.conf"
[ -e "$R/etc/samba/smb.conf.original" ] || cp "$R/etc/samba/smb.conf" "$R/etc/samba/smb.conf.original"
cat > "$R/etc/samba/smb.conf" <<EOF
[global]
   server role = standalone server
   workgroup = WORKGROUP
   map to guest = never
   load printers = no
   disable spoolss = yes
   disable netbios = yes
   include = /etc/samba/nas-web-shares.conf
EOF
for d in minidlna nmbd smartmontools; do im systemctl -q disable $d; done
im systemctl -q enable systemd-networkd systemd-resolved systemd-timesyncd nas-web nas-luefter ssh smbd wsdd2 avahi-daemon

echo "SCHRITT 7: Startdateien"
K=$(basename "$(ls -d "$R"/lib/modules/*-marvell)")
printf 'MODULES=most\nCOMPRESS=zstd\n' > "$R/etc/initramfs-tools/conf.d/nas.conf"
# Keine fremden Platten (Synology) von selbst starten. Ohne ARRAY-Zeile ersetzt Debian die Datei im Startsystem durch eine eigene.
printf 'HOMEHOST <system>\nMAILADDR root\nAUTO -all\nARRAY <ignore> UUID=00000000:00000000:00000000:00000000\n' > "$R/etc/mdadm/mdadm.conf"
im update-initramfs -u -k "$K" > $B/initramfs.log 2>&1 || { tail -20 $B/initramfs.log; exit 1; }
# Damit Stufe 2 (eigenes U-Boot im NAS) Debian ohne Netzwerk findet
mkdir -p "$R/boot/extlinux"
install -m 644 $B/ein/extlinux.conf "$R/boot/extlinux/extlinux.conf"
install -m 644 $B/ein/ds212p.dtb "$R/boot/ds212p.dtb"
rm -rf $B/aus; mkdir -p $B/aus/start
cp "$R/boot/vmlinuz-$K" $B/aus/start/
cp "$R/boot/initrd.img-$K" $B/aus/start/initrd.img
cp "$R/usr/lib/linux-image-$K/kirkwood-ds212.dtb" $B/aus/start/

echo "SCHRITT 8: Aufraeumen"
im apt-get clean
aufraeumen
rm -f "$R/usr/sbin/policy-rc.d" "$R/var/lib/dbus/machine-id" "$R"/var/lib/apt/lists/*_* "$R/etc/resolv.conf"
: > "$R/etc/machine-id"
ln -s ../run/systemd/resolve/stub-resolv.conf "$R/etc/resolv.conf"

fi

echo "SCHRITT 9: Abbild"
K=$(basename "$(ls -d "$R"/lib/modules/*-marvell)")
# 5 GB: 1 MB frei, System 3,5 GB, Testdaten 1,5 GB. Ohne Einhaengen gebaut.
SYS=3584; DAT=1535
rm -f $B/p1 $B/p2 $B/aus/nas-stick.img
truncate -s ${SYS}M $B/p1; truncate -s ${DAT}M $B/p2
mke2fs -q -F -t ext4 -L nas-stick -d "$R" $B/p1
D=$(mktemp -d); chown "$(im id -u nasdaten):$(im id -g nasdaten)" "$D"; chmod 755 "$D"
mke2fs -q -F -t ext4 -m 0 -L nas-test -d "$D" -E root_owner="$(stat -c %u:%g "$D")" $B/p2
rmdir "$D"
truncate -s 5120M $B/aus/nas-stick.img
printf 'label: dos\nstart=1MiB, size=%sMiB, type=83\nstart=%sMiB, size=%sMiB, type=83\n' $SYS $((SYS+1)) $DAT | sfdisk -q $B/aus/nas-stick.img
dd if=$B/p1 of=$B/aus/nas-stick.img bs=1M seek=1 conv=notrunc,sparse status=none
dd if=$B/p2 of=$B/aus/nas-stick.img bs=1M seek=$((SYS+1)) conv=notrunc,sparse status=none
im dpkg-query -W -f '${Package} ${Version}\n' > $B/aus/pakete.txt
rm -f $B/p1 $B/p2
echo "FERTIG: Kernel $K, $(wc -l < $B/aus/pakete.txt) Pakete, System $(du -sm "$R" | cut -f1) MB"
ls -l $B/aus $B/aus/start
