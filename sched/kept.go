package sched

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// A job's result outlives its place in the list (feedback batch 3 spec,
// ADEVT-1922): its folder stays with its log and ResultFile, the record of how
// it ended. A folder with no ResultFile holds no result, and nothing here
// touches it.

// ResultFile is the file of a job's folder that holds its record once it has
// ended, written before the job leaves jobs.json.
const ResultFile = "record.json"

// resultVersion is the version of ResultFile this build reads and writes.
const resultVersion = 1

// What is kept of the jobs that have left the list: this many results, and
// this many bytes of them in all.
const (
	KeepResults      = 500
	KeepResultsBytes = 500 << 20
)

// Kept is a job's result kept on disk after the job left the list.
type Kept struct {
	Record  Record
	Bytes   int64 // of its log and record.json
	Unclean bool  // the folder holds more than those two: it was never stripped, or a strip was cut short
}

// resultFile is ResultFile's shape. The record stays raw until the version is
// known, since a newer one may not parse here.
type resultFile struct {
	Version int             `json:"version"`
	Record  json.RawMessage `json:"record"`
}

// WriteResult writes r, a job that has ended, as its folder's ResultFile. The
// error for a folder that is gone wraps fs.ErrNotExist; the folder is never
// made again.
func WriteResult(dir string, r Record) (Kept, error) {
	if !r.State.Finished() {
		return Kept{}, fmt.Errorf("job %d is %s: only a job that has ended has a result", r.ID, r.State)
	}
	jobDir, err := ownJobDir(dir, r.ID)
	if err != nil {
		return Kept{}, err
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return Kept{}, fmt.Errorf("encode job %d's record: %w", r.ID, err)
	}
	if err := saveJSON(filepath.Join(jobDir, ResultFile), resultFile{Version: resultVersion, Record: raw}); err != nil {
		return Kept{}, fmt.Errorf("write job %d's result: %w", r.ID, err)
	}
	return keptIn(jobDir, r)
}

// ReadResult reads the result of job id, whose folder is under dir. The error
// for one that has none wraps fs.ErrNotExist. A newer version, a record of
// another job and one of a job that hadn't ended are errors.
func ReadResult(dir string, id JobID) (Record, error) {
	path := filepath.Join(JobDir(dir, id), ResultFile)
	var f resultFile
	if err := loadJSON(path, &f); err != nil {
		return Record{}, err
	}
	if f.Version < 1 || f.Version > resultVersion {
		return Record{}, fmt.Errorf("%s has version %d: this loom reads 1 to %d", path, f.Version, resultVersion)
	}
	var r Record
	if err := json.Unmarshal(f.Record, &r); err != nil {
		return Record{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if r.ID != id {
		return Record{}, fmt.Errorf("%s holds job %d's record", path, r.ID)
	}
	if !r.State.Finished() {
		return Record{}, fmt.Errorf("%s says job %d is %q: it holds no result", path, id, r.State)
	}
	return r, nil
}

// LoadResults reads every result under dir whose job isn't listed. A folder
// with no ResultFile, or with one that can't be read, is left alone and isn't
// counted; a dir that doesn't exist holds none. The results come back beside
// an error too: one that joins (errors.Join) an error for each job whose
// ResultFile is there and can't be read.
func LoadResults(dir string, listed func(JobID) bool) ([]Kept, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", dir, err)
	}
	var out []Kept
	var errs []error
	for _, e := range entries {
		id, ok := jobDirID(e)
		if !ok || listed(id) {
			continue
		}
		var k Kept
		r, err := ReadResult(dir, id)
		if err == nil {
			k, err = keptIn(JobDir(dir, id), r)
		}
		switch {
		case err == nil:
			out = append(out, k)
		case !errors.Is(err, fs.ErrNotExist):
			errs = append(errs, fmt.Errorf("job %d's result: %w", id, err))
		}
	}
	return out, errors.Join(errs...)
}

// StripJobDir removes everything in job id's folder but its log and
// ResultFile: spec.json holds the submitter's environment, and source/ can
// hold uncommitted work. It refuses what RemoveJobDir refuses, a folder that
// is a link, and one without a result ReadResult takes. A link inside the
// folder is removed, never what it points at. The caller proves that the job
// has left jobs.json.
func StripJobDir(dir string, id JobID) error {
	jobDir, err := ownJobDir(dir, id)
	if err != nil {
		return err
	}
	if _, err := ReadResult(dir, id); err != nil {
		return fmt.Errorf("refusing to strip job %d's directory, which holds no result: %w", id, err)
	}
	entries, err := os.ReadDir(jobDir)
	if err != nil {
		return fmt.Errorf("list job %d's directory: %w", id, err)
	}
	var errs []error
	for _, e := range entries {
		if keptFile(e.Name()) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(jobDir, e.Name())); err != nil {
			errs = append(errs, fmt.Errorf("strip job %d's directory: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

// keptFile reports whether a strip leaves the file name in a job's folder.
func keptFile(name string) bool { return name == LogFile || name == ResultFile }

// ownJobDir is job id's folder under dir, proved to be one: the path passes
// checkJobPath and is a directory, not a link to one. The error for a folder
// that is gone wraps fs.ErrNotExist.
func ownJobDir(dir string, id JobID) (string, error) {
	if err := checkJobPath(dir, id); err != nil {
		return "", err
	}
	jobDir := JobDir(dir, id)
	info, err := os.Lstat(jobDir)
	if err != nil {
		return "", fmt.Errorf("find job %d's directory: %w", id, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("refusing to use %s as job %d's directory: it is not a directory of its own", jobDir, id)
	}
	return jobDir, nil
}

// keptIn is the result r whose folder is jobDir: what its two files weigh, and
// whether the folder holds anything else.
func keptIn(jobDir string, r Record) (Kept, error) {
	entries, err := os.ReadDir(jobDir)
	if err != nil {
		return Kept{}, fmt.Errorf("list job %d's directory: %w", r.ID, err)
	}
	k := Kept{Record: r}
	for _, e := range entries {
		if !keptFile(e.Name()) {
			k.Unclean = true
			continue
		}
		info, err := e.Info()
		if err != nil {
			return Kept{}, fmt.Errorf("measure job %d's result: %w", r.ID, err)
		}
		k.Bytes += info.Size()
	}
	return k, nil
}

// NoJobText says that id was never given to a job.
func NoJobText(id JobID) string { return fmt.Sprintf("there is no job %d", id) }

// GoneJobText says that id was given to a job of which nothing is left. It
// must not let the reader conclude anything about how the job ended.
func GoneJobText(id JobID) string {
	return fmt.Sprintf("job %d is no longer kept: its record and log are gone, and this says nothing of how it ended", id)
}
