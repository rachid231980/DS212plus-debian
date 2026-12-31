#!/bin/sh
# Unter Linux oder in WSL: sh bauen-stufe2.sh   Baut nur eine Datei, schreibt nichts auf das NAS.
# Stufe 2 startet vom originalen Bootloader aus wie ein Kernel (bootm) und laedt dann Debian von USB oder Platte.
# Sie kennt keinen Befehl, der in den eingebauten Speicher schreibt.
set -e
QUELLE=u-boot-v2026.07.tar.gz # von https://github.com/u-boot/u-boot/archive/refs/tags/v2026.07.tar.gz
HIER=$(cd "$(dirname "$0")" && pwd)
ZIEL="$HOME/u-boot-ds212p-stufe2"
echo "21463d6d4498768d01fa192f6027468c04480d0daa99cd546f9a75a4d9ec353c  $HIER/$QUELLE" | sha256sum -c -
rm -rf "$ZIEL" && mkdir -p "$ZIEL"
tar -xzf "$HIER/$QUELLE" -C "$ZIEL" --strip-components=1
cd "$ZIEL"
cat "$HIER"/000[234]-*.patch | patch -p1
cp -r "$HIER/dateien/." .
sed -i 's|^config TARGET_GURUPLUG|config TARGET_DS212P\n\tbool "Synology DS212+"\n\tselect KW88F6281\n\tselect SHEEVA_88SV131\n\tselect KIRKWOOD_COMMON\n\n&|; s|^source "board/Synology/ds109/Kconfig"|&\nsource "board/Synology/ds212p/Kconfig"|' arch/arm/mach-kirkwood/Kconfig
make CROSS_COMPILE=arm-linux-gnueabi- ds212p_stufe2_defconfig
make CROSS_COMPILE=arm-linux-gnueabi- -j"$(nproc)" u-boot.bin tools
tools/mkimage -A arm -O linux -T kernel -C none -a 0x1000000 -e 0x1000000 -n "DS212+ Stufe 2" -d u-boot.bin "$HIER/stufe2.uImage"
cp .config "$HIER/stufe2.config"
