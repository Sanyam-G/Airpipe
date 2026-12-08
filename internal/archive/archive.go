package archive

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const (
	// probeSize is how much of a file is test-compressed to choose between
	// storing and deflating it.
	probeSize = 64 << 10
	// A file whose probe does not shrink below this share is stored as is:
	// deflating data that is already compressed costs time and saves nothing.
	storeAbovePercent = 90
	copyBufferSize    = 1 << 20
)

// ZipPaths bundles the given paths into a temporary zip file and returns its
// path. Symlinks are skipped rather than followed: zipping a symlink to
// /etc/passwd would otherwise include the target file's contents.
func ZipPaths(paths []string) (string, error) {
	return ZipPathsContext(context.Background(), paths)
}

// ZipPathsContext is ZipPaths that stops, and removes the temporary file,
// when ctx is cancelled.
//
// Entries keep each file's modification time and permission bits, use forward
// slashes on every platform, and are stored without compression when the
// content does not compress.
func ZipPathsContext(ctx context.Context, paths []string) (string, error) {
	tmp, err := os.CreateTemp("", "airpipe-*.zip")
	if err != nil {
		return "", err
	}
	defer func() {
		tmp.Close()
		if err != nil {
			os.Remove(tmp.Name())
		}
	}()

	a := &archiver{ctx: ctx, zw: zip.NewWriter(tmp), used: map[string]bool{}, buf: make([]byte, copyBufferSize)}

	for _, p := range paths {
		info, lstatErr := os.Lstat(p)
		if lstatErr != nil {
			err = lstatErr
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			err = fmt.Errorf("refusing to archive symlink %q; pass its target explicitly", p)
			return "", err
		}

		switch {
		case info.IsDir():
			// Two arguments with the same last element (a/photos and
			// b/photos) become two folders in the archive, not one.
			root := a.claim(TopName(p), true)
			err = filepath.WalkDir(p, func(fpath string, d os.DirEntry, walkErr error) error {
				if walkErr != nil {
					return walkErr
				}
				if ctxErr := ctx.Err(); ctxErr != nil {
					return ctxErr
				}
				if d.IsDir() {
					return nil
				}
				fi, infoErr := d.Info()
				if infoErr != nil {
					return infoErr
				}
				if !fi.Mode().IsRegular() { // symlinks, devices, sockets
					return nil
				}
				rel, relErr := filepath.Rel(p, fpath)
				if relErr != nil {
					return relErr
				}
				return a.add(fpath, a.claim(path.Join(root, filepath.ToSlash(rel)), false), fi)
			})
		case info.Mode().IsRegular():
			err = a.add(p, a.claim(filepath.Base(p), false), info)
		default:
			err = fmt.Errorf("refusing to archive non-regular file %q", p)
		}
		if err != nil {
			return "", err
		}
	}

	if err = a.zw.Close(); err != nil {
		return "", err
	}
	return tmp.Name(), nil
}

// TopName is the folder name a directory argument gets inside the archive:
// its real last element, also for ".", ".." and a trailing separator. A
// filesystem root has none and gets "files".
func TopName(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	base := filepath.Base(abs)
	if base == "." || base == string(filepath.Separator) || strings.HasSuffix(base, ":") || base == "" {
		return "files"
	}
	return base
}

type archiver struct {
	ctx  context.Context
	zw   *zip.Writer
	used map[string]bool // entry names and top-level folder names taken so far
	buf  []byte
}

// claim returns name, or name with " (1)", " (2)"... added when an earlier
// entry already has it, and marks the result as taken. For a file the number
// goes before the extension.
func (a *archiver) claim(name string, dir bool) string {
	candidate := name
	for n := 1; a.used[candidate]; n++ {
		if dir {
			candidate = fmt.Sprintf("%s (%d)", name, n)
			continue
		}
		ext := path.Ext(name)
		candidate = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(name, ext), n, ext)
	}
	a.used[candidate] = true
	return candidate
}

func (a *archiver) add(srcPath, name string, info os.FileInfo) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()

	probe := make([]byte, probeSize)
	n, err := io.ReadFull(src, probe)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return err
	}
	probe = probe[:n]

	header, err := zip.FileInfoHeader(info)
	if err != nil {
		return err
	}
	header.Name = name
	header.Method = zip.Deflate
	if !compressible(probe) {
		header.Method = zip.Store
	}
	w, err := a.zw.CreateHeader(header)
	if err != nil {
		return err
	}
	_, err = io.CopyBuffer(writerOnly{w}, ctxReader{ctx: a.ctx, r: io.MultiReader(bytes.NewReader(probe), src)}, a.buf)
	return err
}

// compressible reports whether the fastest deflate level shrinks the sample
// below storeAbovePercent of its size.
func compressible(sample []byte) bool {
	if len(sample) == 0 {
		return false
	}
	var out countingWriter
	fw, err := flate.NewWriter(&out, flate.BestSpeed)
	if err != nil {
		return true
	}
	fw.Write(sample)
	fw.Close()
	return out.n*100 < int64(len(sample))*storeAbovePercent
}

type countingWriter struct{ n int64 }

func (c *countingWriter) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	return len(p), nil
}

// writerOnly hides any ReadFrom on the destination so io.CopyBuffer uses the
// buffer it is given.
type writerOnly struct{ io.Writer }

// ctxReader fails once its context is cancelled, so a long copy stops.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
