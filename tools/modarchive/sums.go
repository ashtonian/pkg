package main

import (
	"archive/zip"
	"bytes"
	"errors"
	"os"
	"slices"
	"strings"

	"golang.org/x/mod/module"
)

// dropArchivedSums leaves out of the go.sum in the archive at zipPath, of
// module m, the sums of the modules this run archives at the versions it
// archives them at. A run archives modules at the version release-please
// last published, whose contents the working tree has since changed, so
// such a sum, which go mod tidy records outside the workspace, would refuse
// the candidate archive as a checksum mismatch, in a consumer's build or a
// test that copies the module's go.sum. At the real release the modules
// move to their next version together, so no go.sum names that version.
// An archive whose go.sum names none of them is left as it is.
func dropArchivedSums(zipPath string, m module.Version, archived map[module.Version]bool) (err error) {
	z, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, z.Close()) }()
	name := m.Path + "@" + m.Version + "/go.sum"
	at := slices.IndexFunc(z.File, func(f *zip.File) bool {
		named := f.Name == name
		return named
	})
	if at < 0 {
		return nil
	}
	data, err := readArchiveFile(z.File[at])
	if err != nil {
		return err
	}
	kept, dropped := withoutArchivedSums(data, archived)
	if !dropped {
		return nil
	}
	rewritten := zipPath + ".sums"
	err = rewriteArchive(rewritten, z.File, name, kept)
	if err != nil {
		return err
	}
	err = os.Rename(rewritten, zipPath)
	if err != nil {
		err = errors.Join(err, os.Remove(rewritten))
		return err
	}
	return nil
}

// withoutArchivedSums is sums without the lines of archived modules at their
// archived versions, and whether it left any out. A line it cannot read as
// a sum stays, for the go command to judge.
func withoutArchivedSums(sums []byte, archived map[module.Version]bool) ([]byte, bool) {
	var kept bytes.Buffer
	dropped := false
	for line := range bytes.Lines(sums) {
		fields := strings.Fields(string(line))
		if len(fields) == 3 {
			version := strings.TrimSuffix(fields[1], "/go.mod")
			sum := module.Version{Path: fields[0], Version: version}
			if archived[sum] {
				dropped = true
				continue
			}
		}
		kept.Write(line)
	}
	data := kept.Bytes()
	return data, dropped
}

// rewriteArchive writes files to a new archive at path as they are, but for
// the one named name, which holds data; on failure it removes the archive.
func rewriteArchive(path string, files []*zip.File, name string, data []byte) (err error) {
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, out.Close())
		if err != nil {
			err = errors.Join(err, os.Remove(path))
		}
	}()
	w := zip.NewWriter(out)
	for _, f := range files {
		if f.Name == name {
			err = writeArchiveFile(w, name, data)
		} else {
			err = w.Copy(f)
		}
		if err != nil {
			return err
		}
	}
	err = w.Close()
	return err
}

func writeArchiveFile(w *zip.Writer, name string, data []byte) error {
	fw, err := w.Create(name)
	if err != nil {
		return err
	}
	_, err = fw.Write(data)
	return err
}
