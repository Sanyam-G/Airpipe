package transfer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"unicode/utf8"
)

// partSuffix marks a file that is still being received.
const partSuffix = ".part"

// partFile is a file being received. Bytes go to "<name>.part"; the final
// name appears only once every byte is on disk, and never replaces a file
// that is already there.
type partFile struct {
	f       *os.File
	path    string
	destDir string
	name    string
}

// createExclusive creates path for writing and fails when anything already
// has that name, including a symlink that points nowhere.
func createExclusive(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|oNoFollow, 0o666)
}

func newPartFile(destDir, name string) (*partFile, error) {
	// Leave room for the suffix under the usual 255-byte name limit.
	stem := name
	for len(stem) > 200 {
		_, size := utf8.DecodeLastRuneInString(stem)
		stem = stem[:len(stem)-size]
	}
	for i := 0; i < 1000; i++ {
		candidate := stem + partSuffix
		if i > 0 {
			candidate = fmt.Sprintf("%s.%d%s", stem, i, partSuffix)
		}
		path := filepath.Join(destDir, candidate)
		f, err := createExclusive(path)
		if err == nil {
			return &partFile{f: f, path: path, destDir: destDir, name: name}, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	return nil, fmt.Errorf("too many leftover %s files for %q", partSuffix, name)
}

func (p *partFile) Write(b []byte) (int, error) { return p.f.Write(b) }

// Abort closes and removes the part file. It is safe after Commit.
func (p *partFile) Abort() {
	if p.f != nil {
		p.f.Close()
		p.f = nil
	}
	if p.path != "" {
		os.Remove(p.path)
		p.path = ""
	}
}

// Commit closes the part file and gives it its final name: name itself, or
// name(1), name(2), ... when that is taken.
func (p *partFile) Commit() (string, error) {
	err := p.f.Close()
	p.f = nil
	if err != nil {
		p.Abort()
		return "", err
	}
	final, err := moveNoReplace(p.path, filepath.Join(p.destDir, p.name))
	if err != nil {
		p.Abort()
		return "", err
	}
	p.path = ""
	return final, nil
}

// numberedPath is path for i == 0 and "base(i).ext" after that.
func numberedPath(path string, i int) string {
	if i == 0 {
		return path
	}
	ext := filepath.Ext(path)
	return fmt.Sprintf("%s(%d)%s", path[:len(path)-len(ext)], i, ext)
}

// moveNoReplace moves from to the first free numbered variant of want. A hard
// link fails when the target exists, so nothing is ever replaced; file
// systems without links get a check followed by a rename.
func moveNoReplace(from, want string) (string, error) {
	for i := 0; i < 100000; i++ {
		candidate := numberedPath(want, i)
		err := os.Link(from, candidate)
		if err == nil {
			os.Remove(from)
			return candidate, nil
		}
		if errors.Is(err, os.ErrExist) {
			continue
		}
		// Lstat, so a symlink that points nowhere still counts as taken.
		if _, statErr := os.Lstat(candidate); statErr == nil {
			continue
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return "", statErr
		}
		if renameErr := os.Rename(from, candidate); renameErr != nil {
			return "", renameErr
		}
		return candidate, nil
	}
	return "", fmt.Errorf("no free name for %q", filepath.Base(want))
}

// SaveFile writes content to destDir under name (already passed through
// SafeFilename) with the same rules as a streamed file: no half-written file
// under the final name, no existing file or symlink replaced or followed.
func SaveFile(destDir, name string, content []byte) (string, error) {
	p, err := newPartFile(destDir, name)
	if err != nil {
		return "", err
	}
	if _, err := p.Write(content); err != nil {
		p.Abort()
		return "", err
	}
	return p.Commit()
}
