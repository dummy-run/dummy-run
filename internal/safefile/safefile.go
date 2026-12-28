// Package safefile opens files inside a folder that may have come from someone else, such as a run folder a
// colleague sent or a set of baselines from a repository. A name in the folder reaches a regular file in that folder
// or nothing: a symbolic link, a pipe, a device or a path that leads out of the folder is refused.
//
// The folder itself is the one the user named, so it may be a link.
package safefile

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// ErrNotRegular means the name is a link, a folder, a pipe or a device and not a regular file.
var ErrNotRegular = errors.New("not a regular file (a link, folder, pipe or device), so it isn't used")

// ErrTooLarge means the file is larger than the caller's limit.
var ErrTooLarge = errors.New("the file is too large")

// openAttempts is how many times Open starts again when a file appears or goes between its check and its open, as
// when two people create the same log at once.
const openAttempts = 10

// Check returns nil when name is a regular file inside dir. A missing file gives an error that is fs.ErrNotExist.
func Check(dir, name string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	_, err = stat(root, dir, name)
	return err
}

func stat(root *os.Root, dir, name string) (fs.FileInfo, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, notRegular(dir, name)
	}
	return info, nil
}

func notRegular(dir, name string) error {
	return &fs.PathError{Op: "open", Path: filepath.Join(dir, name), Err: ErrNotRegular}
}

// Open opens the regular file name inside dir. With os.O_CREATE in flag it creates the file when there is none, and
// never creates or opens one through a link.
func Open(dir, name string, flag int, perm fs.FileMode) (*os.File, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	for range openAttempts {
		f, again, oerr := openOnce(root, dir, name, flag, perm)
		if !again {
			return f, oerr
		}
		err = oerr
	}
	return nil, err
}

// openOnce looks at the name, opens it and checks that it opened what it looked at. again says the name changed in
// between, so the caller should start over.
func openOnce(root *os.Root, dir, name string, flag int, perm fs.FileMode) (f *os.File, again bool, err error) {
	before, err := stat(root, dir, name)
	switch {
	case err == nil:
		flag &^= os.O_CREATE | os.O_EXCL
	case errors.Is(err, fs.ErrNotExist) && flag&os.O_CREATE != 0:
		// O_EXCL refuses a name that exists by now, a link included.
		flag |= os.O_EXCL
	default:
		return nil, false, err
	}
	f, err = root.OpenFile(name, flag|nonblock, perm)
	if err != nil {
		return nil, errors.Is(err, fs.ErrExist) || (before != nil && errors.Is(err, fs.ErrNotExist)), err
	}
	after, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, false, err
	}
	if !after.Mode().IsRegular() || (before != nil && !os.SameFile(before, after)) {
		_ = f.Close()
		return nil, true, notRegular(dir, name)
	}
	return f, false, nil
}

// Read returns the contents of the regular file name inside dir, or ErrTooLarge when it holds more than limit bytes.
func Read(dir, name string, limit int64) ([]byte, error) {
	f, err := Open(dir, name, os.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s: %w: more than %d bytes", filepath.Join(dir, name), ErrTooLarge, limit)
	}
	return data, nil
}

// Append adds data to the end of the regular file name inside dir in one write, and creates the file with perm when
// there is none. The data is on disk when it returns.
func Append(dir, name string, data []byte, perm fs.FileMode) error {
	f, err := Open(dir, name, os.O_APPEND|os.O_CREATE|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	if serr := f.Sync(); werr == nil {
		werr = serr
	}
	return errors.Join(werr, f.Close())
}
