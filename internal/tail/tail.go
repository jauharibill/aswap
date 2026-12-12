// Package tail reads lines appended to a file after the moment the
// reader was created. Claude Code and Codex both record a session as
// JSON lines appended to a file while the tool runs, so both watchers
// read their transcripts through this.
package tail

import (
	"bytes"
	"io"
	"os"
)

// File follows one append-only file. A partial last line is held back
// until the rest of it is written.
type File struct {
	Path    string
	off     int64
	partial []byte
}

// Open starts following path. The file need not exist yet; one created
// later is read from its start. An existing file is read from its end,
// so records written before this run are ignored.
func Open(path string) *File {
	f := &File{Path: path}
	if fi, err := os.Stat(path); err == nil {
		f.off = fi.Size()
	}
	return f
}

// FromStart follows path and reads it from the beginning, including
// what was already there.
func FromStart(path string) *File { return &File{Path: path} }

// Lines returns the complete lines appended since the last call.
func (f *File) Lines() [][]byte {
	fi, err := os.Stat(f.Path)
	if err != nil {
		return nil
	}
	if fi.Size() < f.off { // truncated or rewritten: start over
		f.off, f.partial = 0, nil
	}
	if fi.Size() == f.off {
		return nil
	}
	fh, err := os.Open(f.Path)
	if err != nil {
		return nil
	}
	defer fh.Close()
	if _, err := fh.Seek(f.off, io.SeekStart); err != nil {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(fh, fi.Size()-f.off))
	if err != nil {
		return nil
	}
	f.off += int64(len(data))
	data = append(f.partial, data...)
	var out [][]byte
	for {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			break
		}
		out = append(out, data[:i])
		data = data[i+1:]
	}
	f.partial = append([]byte(nil), data...)
	return out
}
