// Package recipe works out how to run a user's project that has no Dockerfile
// (#688, APP_HOSTING.md # No Dockerfile), and writes the text of one. The
// project is not trusted: it is read through an os.Root, as plain files of at
// most 1 MB, never through a link, and nothing of it runs here. It only reads
// and returns bytes; internal/lifecycle does the writing.
package recipe

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"

	"github.com/onmoose/os/internal/manifest"
)

var errNotPlain = errors.New("must be a plain file inside the project, not a link")

// PlainPath looks at a path inside root with no link followed.
func PlainPath(root *os.Root, name string) (fs.FileInfo, error) {
	var fi fs.FileInfo
	at := ""
	for _, part := range strings.Split(name, "/") {
		at = path.Join(at, part)
		var err error
		if fi, err = root.Lstat(at); err != nil {
			return nil, err
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			return nil, errNotPlain
		}
	}
	return fi, nil
}

// ReadPlainFile reads a plain file of at most 1 MB inside root.
func ReadPlainFile(root *os.Root, name string) ([]byte, error) {
	fi, err := PlainPath(root, name)
	if err != nil {
		return nil, err
	}
	// Before the open: a pipe would block it.
	if !fi.Mode().IsRegular() {
		return nil, errNotPlain
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, manifest.MaxProjectFile+1))
	if err == nil && len(b) > manifest.MaxProjectFile {
		err = errors.New("is bigger than 1 MB")
	}
	return b, err
}

// FileError is a file of the project that moose needs and cannot use.
type FileError struct {
	Name string
	Err  error
}

func (e *FileError) Error() string { return e.Name + " " + e.Err.Error() }
func (e *FileError) Unwrap() error { return e.Err }

// read is a file that may not be there: nil and no error then.
func read(root *os.Root, name string) ([]byte, error) {
	b, err := ReadPlainFile(root, name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, &FileError{Name: name, Err: err}
	}
	// An empty file is there too.
	if b == nil {
		b = []byte{}
	}
	return b, nil
}

// has reports whether root has an entry of that name, of any kind. A link
// counts, so that reading it says what is wrong.
func has(root *os.Root, name string) bool {
	_, err := root.Lstat(name)
	return err == nil
}
