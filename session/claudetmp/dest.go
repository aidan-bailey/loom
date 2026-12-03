package claudetmp

import "errors"

// ErrDestination marks an error from the archive side of an archive or a
// snapshot: the archive dir, its partial file, the zip being written, the
// previous zip a snapshot carries entries from, the sync and the rename.
// A failure to read the source is not marked. The two differ in what the
// caller can do: an archive dir that can't be written (an unmounted drive)
// is worth a fallback and a warning; a source loom can't read is not.
var ErrDestination = errors.New("the archive dir failed")

// destError is err marked as ErrDestination, with err's own text.
type destError struct{ err error }

func (e destError) Error() string   { return e.err.Error() }
func (e destError) Unwrap() []error { return []error{ErrDestination, e.err} }

// DestinationError marks err as coming from the archive side (see
// ErrDestination), keeping its text; nil stays nil.
func DestinationError(err error) error {
	if err == nil || IsDestination(err) {
		return err
	}
	return destError{err: err}
}

// IsDestination reports whether err came from the archive side.
func IsDestination(err error) bool { return errors.Is(err, ErrDestination) }

// destWriter is the archive file whose every failure is the archive
// side's, so a write that fails part-way through a zip (a drive that went
// away) is told from a source file that can't be read.
type destWriter struct{ f archiveFile }

func (w destWriter) Write(p []byte) (int, error) {
	n, err := w.f.Write(p)
	return n, DestinationError(err)
}

func (w destWriter) Sync() error  { return DestinationError(w.f.Sync()) }
func (w destWriter) Close() error { return DestinationError(w.f.Close()) }
