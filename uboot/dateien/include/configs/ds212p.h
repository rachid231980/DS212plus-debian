/* SPDX-License-Identifier: GPL-2.0+ */
/*
 * Synology DS212+
 */

#ifndef _CONFIG_DS212P_H
#define _CONFIG_DS212P_H

#include "mv-common.h"

#define KERNEL_ADDR_R	__stringify(0x800000)
#define FDT_ADDR_R	__stringify(0x2c00000)
#define RAMDISK_ADDR_R	__stringify(0x3000000)
#define SCRIPT_ADDR_R	__stringify(0x200000)
#define PXEFILE_ADDR_R	__stringify(0x300000)

#define CFG_EXTRA_ENV_SETTINGS \
	"kernel_addr_r=" KERNEL_ADDR_R "\0" \
	"fdt_addr_r=" FDT_ADDR_R "\0" \
	"ramdisk_addr_r=" RAMDISK_ADDR_R "\0" \
	"scriptaddr=" SCRIPT_ADDR_R "\0" \
	"pxefile_addr_r=" PXEFILE_ADDR_R "\0" \
	"fdtfile=" CONFIG_DEFAULT_DEVICE_TREE ".dtb\0" \
	"boot_targets=usb ahci\0" \
	"console=ttyS0,115200\0"

#endif /* _CONFIG_DS212P_H */
