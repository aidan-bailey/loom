package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
)

// jobOutput is a job's log, held open with its place in it, and what it
// copies goes to out. The daemon renames an attempt's log when it requeues
// the job (sched.ArchiveAttempt) and the next attempt's takes its path, so a
// reader that opened the path at each look would lose the old log's last
// lines and take the new one's up from the old one's place.
type jobOutput struct {
	out io.Writer
	// tail is how many of the last lines to begin with, of a log that is
	// there at the first copy; nil for all of it.
	tail *int
	// file is the open log, its offset the place in it; nil until there is
	// one.
	file *os.File
	// next says that a later attempt has begun, so the path may hold another
	// log than file.
	next bool
	// until ends a copy short of the log's end when it ends, with its error:
	// the job of an interrupted follower can write faster than the output is
	// read. nil copies to the end.
	until context.Context
}

// copy writes what the open log gained since the last call to out, opening
// path when none is open. A log that does not exist yet (a job still queued)
// has gained nothing.
func (o *jobOutput) copy(path string) error {
	if err := o.open(path); err != nil {
		return err
	}
	return o.rest()
}

// nextAttempt writes the rest of the open log, now renamed, to out; the next
// copy opens the path again.
func (o *jobOutput) nextAttempt() error {
	o.next = true
	return o.rest()
}

// opened reports whether the log of the latest attempt seen is open: it was
// there, and what it held has been written to out, wherever it is now.
func (o *jobOutput) opened() bool { return o.file != nil && !o.next }

// close closes the open log.
func (o *jobOutput) close() {
	if o.file != nil {
		o.file.Close()
		o.file = nil
	}
}

// open opens the log at path when none is open, or when a later attempt has
// begun. A path that holds the log already open leaves it at its place: the
// job was requeued between the view that named the old attempt and the
// open, so what is open is the new attempt's.
func (o *jobOutput) open(path string) error {
	tail := o.tail
	o.tail = nil
	if path == "" || (o.file != nil && !o.next) {
		return nil
	}
	file, err := os.Open(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("read the job's output: %w", err)
	}
	if o.file != nil {
		same, err := sameFile(o.file, file)
		if err != nil {
			file.Close()
			return err
		}
		if same {
			file.Close()
			o.next = false
			return nil
		}
	}
	// Nothing writes to the renamed log any more: its last lines go out first.
	if err := o.rest(); err != nil {
		file.Close()
		return err
	}
	o.close()
	o.file, o.next = file, false
	if tail != nil {
		return skipToTail(file, *tail)
	}
	return nil
}

// skipToTail moves file's offset to where its last n lines begin.
func skipToTail(file *os.File, n int) error {
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("read the job's output: %w", err)
	}
	off, err := tailOffset(file, info.Size(), n)
	if err != nil {
		return err
	}
	if _, err := file.Seek(off, io.SeekStart); err != nil {
		return fmt.Errorf("read the job's output: %w", err)
	}
	return nil
}

// tailOffset is the offset in r (size bytes long) where its last n lines
// begin: 0 when it has no more than n lines, size when n is 0. A final
// newline ends the last line rather than starting another. It reads backwards
// in blocks, so a large log costs only its tail.
func tailOffset(r io.ReaderAt, size int64, n int) (int64, error) {
	if n == 0 {
		return size, nil
	}
	end := size
	if size > 0 {
		last := make([]byte, 1)
		if _, err := r.ReadAt(last, size-1); err != nil && !errors.Is(err, io.EOF) {
			return 0, fmt.Errorf("read the job's output: %w", err)
		}
		if last[0] == '\n' {
			end--
		}
	}
	buf := make([]byte, 32<<10)
	seen := 0
	for end > 0 {
		step := min(int64(len(buf)), end)
		start := end - step
		if _, err := r.ReadAt(buf[:step], start); err != nil && !errors.Is(err, io.EOF) {
			return 0, fmt.Errorf("read the job's output: %w", err)
		}
		for i := step - 1; i >= 0; i-- {
			if buf[i] != '\n' {
				continue
			}
			seen++
			if seen == n {
				return start + i + 1, nil
			}
		}
		end = start
	}
	return 0, nil
}

// sameFile reports whether a and b are one file, whatever its name is now.
func sameFile(a, b *os.File) (bool, error) {
	ai, err := a.Stat()
	if err != nil {
		return false, fmt.Errorf("read the job's output: %w", err)
	}
	bi, err := b.Stat()
	if err != nil {
		return false, fmt.Errorf("read the job's output: %w", err)
	}
	return os.SameFile(ai, bi), nil
}

// rest writes the open log's content from its place on to out.
func (o *jobOutput) rest() error {
	if o.file == nil {
		return nil
	}
	var from io.Reader = o.file
	if o.until != nil {
		from = readUntil{ctx: o.until, Reader: o.file}
	}
	if _, err := io.Copy(o.out, from); err != nil {
		if o.until != nil && o.until.Err() != nil {
			err = o.until.Err() // a write under way at the interrupt can fail for it
		}
		return fmt.Errorf("copy the job's output: %w", err)
	}
	return nil
}

// readUntil is a reader that fails with ctx's error once ctx has ended.
type readUntil struct {
	ctx context.Context
	io.Reader
}

func (r readUntil) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}
