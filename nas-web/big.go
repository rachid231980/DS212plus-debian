package main

import (
	"io/fs"
	"os"
)

// bigRoot ist os.Root, das auch auf 32-Bit-Geräten Dateien über 2 GB öffnet und schreibt.
// os.OpenFile setzt das Kennzeichen O_LARGEFILE selbst, os.Root nicht (Go 1.27). Der Kern lehnt dann mit EOVERFLOW oder EFBIG ab.
type bigRoot struct{ *os.Root }

func openRoot(dir string) (bigRoot, error) {
	r, err := os.OpenRoot(dir)
	return bigRoot{r}, err
}

func (r bigRoot) OpenRoot(name string) (bigRoot, error) {
	sub, err := r.Root.OpenRoot(name)
	return bigRoot{sub}, err
}

func (r bigRoot) OpenFile(name string, flag int, perm fs.FileMode) (*os.File, error) {
	return r.Root.OpenFile(name, flag|largeFile, perm)
}

func (r bigRoot) Open(name string) (*os.File, error) { return r.OpenFile(name, os.O_RDONLY, 0) }

func (r bigRoot) FS() fs.FS { return bigFS{r.Root.FS().(rootFiles), r} }

type rootFiles interface {
	fs.ReadDirFS
	fs.StatFS
	fs.ReadLinkFS
}

type bigFS struct {
	rootFiles
	root bigRoot
}

func (b bigFS) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	f, err := b.root.Open(name)
	if err != nil {
		return nil, err
	}
	return f, nil
}
