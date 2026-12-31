// Ordner oder mehrere Dateien zusammen herunterladen, als eine ZIP-Datei.
package main

import (
	"archive/zip"
	"compress/flate"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"path"
	"slices"
	"strings"
)

// zipChoice prüft die Auswahl. dir ist der Ordner, der alles enthält: Die Namen in der ZIP-Datei gelten ab dort.
func (a *app) zipChoice(paths []string) (list []string, dir string, err error) {
	for _, p := range paths {
		p = cleanPath(p)
		if _, err := a.volume(p); err != nil {
			return nil, "", err
		}
		info, err := a.data.Lstat(p)
		if err != nil || p == "." || hidden(p) || !info.IsDir() && !info.Mode().IsRegular() {
			return nil, "", fmt.Errorf("„%s“ gibt es nicht mehr", path.Base(p))
		}
		list = append(list, p)
	}
	if len(list) == 0 {
		return nil, "", errors.New("nichts ausgewählt")
	}
	slices.Sort(list)
	// Suchtreffer können einen Ordner und etwas daraus enthalten. Es kommt nur einmal mit.
	list = slices.DeleteFunc(slices.Compact(list), func(p string) bool {
		return slices.ContainsFunc(paths, func(o string) bool { o = cleanPath(o); return o != p && under(p, o) })
	})
	dir = path.Dir(list[0])
	for dir != "." && slices.ContainsFunc(list, func(p string) bool { return !under(p, dir) }) {
		dir = path.Dir(dir)
	}
	return list, dir, nil
}

// zipDownload schickt die ZIP-Datei, während sie entsteht. Sie belegt auf dem NAS keinen Platz.
func (a *app) zipDownload(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	list, dir, err := a.zipChoice(r.Form["pfad"])
	if err != nil {
		back(w, r, folderURL(cleanPath(r.Form.Get("von"))), "", err)
		return
	}
	name := "Auswahl"
	if len(list) == 1 {
		name = path.Base(list[0])
	}
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name + ".zip"}))
	w.Header().Set("Content-Type", "application/zip")
	if r.Method == http.MethodHead {
		return
	}
	if err := a.writeZip(w, list, dir); err != nil {
		if r.Context().Err() == nil {
			log.Printf("ZIP „%s“ abgebrochen: %v", name, err)
		}
		panic(http.ErrAbortHandler) // der Browser meldet die halbe Datei dann als fehlgeschlagen
	}
}

func (a *app) writeZip(w io.Writer, list []string, dir string) error {
	z := zip.NewWriter(w)
	// Nur verpacken, nicht verkleinern: Fotos und Filme werden nicht kleiner, das alte NAS wäre aber lange beschäftigt.
	// Als "Deflate" gekennzeichnet, weil manche Programme unverkleinerte Dateien ohne Größe am Anfang nicht lesen.
	pack, err := flate.NewWriter(io.Discard, flate.NoCompression)
	if err != nil {
		return err
	}
	z.RegisterCompressor(zip.Deflate, func(out io.Writer) (io.WriteCloser, error) {
		pack.Reset(out)
		return pack, nil
	})
	for _, top := range list {
		err := fs.WalkDir(a.data.FS(), top, func(p string, e fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if take, _ := usbTake(e); p != top && !take {
				if e.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			return a.zipAdd(z, p, strings.TrimPrefix(p, dir+"/"), e)
		})
		if err != nil {
			return err
		}
	}
	return z.Close()
}

func (a *app) zipAdd(z *zip.Writer, p, name string, e fs.DirEntry) error {
	info, err := e.Info()
	if err != nil {
		return err
	}
	// Windows liest „\“ als Ordner: „a\..\..\b.bat“ von einem Linux-Stick könnte beim Entpacken sonst woanders landen.
	name = strings.ReplaceAll(name, `\`, "_")
	h := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: info.ModTime()}
	if e.IsDir() {
		h.Name, h.Method = name+"/", zip.Store
		_, err = z.CreateHeader(h)
		return err
	}
	f, err := a.data.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	out, err := z.CreateHeader(h)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, f)
	return err
}
