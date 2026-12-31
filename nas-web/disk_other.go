//go:build !linux

package main

import (
	"io/fs"
	"os"
	"time"
)

const largeFile = 0

func diskUsage(string) usage { return usage{} }

func foreign(fs.FileInfo, int) bool { return false }

func changed(info fs.FileInfo) time.Time { return info.ModTime() }

func openSerial(port string) (*os.File, error) { return os.OpenFile(port, os.O_RDWR|os.O_APPEND, 0) }

func fadviseDrop(*os.File, string) {}
