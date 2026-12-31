// SPDX-License-Identifier: GPL-2.0+
/*
 * Synology DS212+ (Marvell 88F6282, 512 MB, 4 MB SPI NOR)
 *
 * Adapted from the DS-212j port by lepirlouit
 * (https://github.com/lepirlouit/debian-synology-ds212j), which is based on
 * board/Synology/ds109/ds109.c.
 * Disk power GPIOs from Synology's GPL kernel (KW_6282_211_GPIO_init).
 * Tested on a DS212pv20, only as a second stage started by the original U-Boot.
 */

#include <config.h>
#include <env.h>
#include <init.h>
#include <net.h>
#include <spi_flash.h>
#include <linux/delay.h>
#include <asm/global_data.h>
#include <asm/io.h>
#include <asm/arch/cpu.h>
#include <asm/arch/soc.h>
#include <asm/arch/mpp.h>

DECLARE_GLOBAL_DATA_PTR;

/* GPIO 20..23: HDD LEDs (active low) -> outputs, high = off */
#define DS212P_HDD_LEDS		(0xf << 20)
/* HDD1 = GPIO 30 (bank 0), HDD2 = GPIO 34 (bank 1, bit 2), active high */
#define DS212P_HDD1_POWER	BIT(30)
#define DS212P_HDD2_POWER	BIT(34 - 32)

/*
 * The fan is not a GPIO here: the microcontroller on UART1 drives it and
 * runs it at about 23 % until Linux takes over.
 */
int board_early_init_f(void)
{
	/* LEDs off, HDD1 powered now, HDD2 later. OE bit 0 = output. */
	mvebu_config_gpio(DS212P_HDD_LEDS | DS212P_HDD1_POWER, 0,
			  ~(DS212P_HDD_LEDS | DS212P_HDD1_POWER),
			  ~DS212P_HDD2_POWER);

	static const u32 kwmpp_config[] = {
		MPP0_SPI_SCn,		/* SPI flash */
		MPP1_SPI_MOSI,
		MPP2_SPI_SCK,
		MPP3_SPI_MISO,
		MPP6_SYSRST_OUTn,
		MPP8_TW_SDA,		/* I2C: RTC */
		MPP9_TW_SCK,
		MPP10_UART0_TXD,	/* console */
		MPP11_UART0_RXD,
		MPP13_UART1_TXD,	/* power/LED microcontroller */
		MPP14_UART1_RXD,
		MPP20_GPIO,		/* disk LEDs */
		MPP21_GPIO,
		MPP22_GPIO,
		MPP23_GPIO,
		MPP30_GPIO,		/* HDD1 power */
		MPP34_GPIO,		/* HDD2 power */
		0
	};
	kirkwood_mpp_conf(kwmpp_config, NULL);
	return 0;
}

int board_init(void)
{
	/* address of boot parameters */
	gd->bd->bi_boot_params = mvebu_sdram_bar(0) + 0x100;

	return 0;
}

/* "vendor" sector of the SPI flash: 6 bytes MAC + checksum (their sum) */
#define DS212P_VENDOR_OFFSET	0x3c0000

int board_late_init(void)
{
	struct kwgpio_registers *gpio1 = (void *)MVEBU_GPIO1_BASE;
	struct udevice *flash;
	u8 buf[7], sum = 0;
	int i;

	/* spin the drives up one at a time, like DSM */
	mdelay(3000);
	setbits_le32(&gpio1->dout, DS212P_HDD2_POWER);

	if (env_get("ethaddr"))
		return 0;

	if (spi_flash_probe_bus_cs(0, 0, &flash) ||
	    spi_flash_read_dm(flash, DS212P_VENDOR_OFFSET, sizeof(buf), buf))
		return 0;

	for (i = 0; i < 6; i++)
		sum += buf[i];

	if (sum == buf[6] && is_valid_ethaddr(buf))
		eth_env_set_enetaddr("ethaddr", buf);
	else
		printf("vendor sector: no valid MAC address\n");

	return 0;
}
