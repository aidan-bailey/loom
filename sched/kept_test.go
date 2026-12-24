package sched

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// keptEnded is a finished job's record.
func keptEnded(id JobID) Record {
	t0 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	return Record{
		ID: id, Description: "unit tests", Argv: []string{"go", "test"}, Cwd: "/work",
		State: Done, Submitted: t0, Started: t0, Ended: t0.Add(time.Minute), Exit: &Exit{Ended: t0.Add(time.Minute)},
	}
}

// keptFull fills job id's folder with everything a finished job's can hold.
func keptFull(t *testing.T, dir string, id JobID) {
	t.Helper()
	for _, name := range []string{
		SpecFile, LogFile, LockFile, StartedFile, ExitFile,
		"attempt-1/" + LogFile, "source/0/head.bundle", "source/0/changes.patch",
	} {
		writeFixtureFile(t, filepath.Join(JobDir(dir, id), name))
	}
}

// keptNames is the names job id's folder holds.
func keptNames(t *testing.T, dir string, id JobID) []string {
	t.Helper()
	entries, err := os.ReadDir(JobDir(dir, id))
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// keptFill gives every field under v a value of its own, so that a field a
// round trip loses shows.
func keptFill(v reflect.Value, n *int) {
	*n++
	switch v.Kind() {
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		keptFill(v.Elem(), n)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		keptFill(v.Index(0), n)
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			v.Set(reflect.ValueOf(time.Date(2026, 12, 23, 10, 0, *n, 0, time.UTC)))
			return
		}
		for i := range v.NumField() {
			keptFill(v.Field(i), n)
		}
	case reflect.String:
		v.SetString(strings.Repeat("x", *n))
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(int64(*n))
	case reflect.Uint64:
		v.SetUint(uint64(*n))
	case reflect.Float64:
		v.SetFloat(float64(*n))
	default:
		panic("keptFill: a field of kind " + v.Kind().String())
	}
}

func TestResult_RoundTripsEveryFieldOfTheRecord(t *testing.T) {
	dir := t.TempDir()
	var in Record
	n := 0
	keptFill(reflect.ValueOf(&in).Elem(), &n)
	in.ID, in.State = 14, Failed
	require.NoError(t, os.MkdirAll(JobDir(dir, 14), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(JobDir(dir, 14), LogFile), []byte("0123456789"), 0o600))

	kept, err := WriteResult(dir, in)
	require.NoError(t, err)
	got, err := ReadResult(dir, 14)
	require.NoError(t, err)

	assert.Equal(t, in, got)
	assert.Equal(t, in, kept.Record)
	info, err := os.Stat(filepath.Join(JobDir(dir, 14), ResultFile))
	require.NoError(t, err)
	assert.Equal(t, 10+info.Size(), kept.Bytes, "its log and its record")
	assert.False(t, kept.Unclean, "the folder holds nothing else")
	assertJobFileMode(t, filepath.Join(JobDir(dir, 14), ResultFile), 0o600)
	assert.ElementsMatch(t, []string{LogFile, ResultFile}, keptNames(t, dir, 14), "the atomic write leaves no temp file")
}

func TestWriteResult_WhatTheFolderHoldsBeside(t *testing.T) {
	dir := t.TempDir()
	keptFull(t, dir, 14)

	kept, err := WriteResult(dir, keptEnded(14))
	require.NoError(t, err)

	assert.True(t, kept.Unclean, "it has yet to be stripped")
	assert.FileExists(t, filepath.Join(JobDir(dir, 14), SpecFile), "and writing a result removes nothing")
	info, err := os.Stat(filepath.Join(JobDir(dir, 14), ResultFile))
	require.NoError(t, err)
	assert.Equal(t, 1+info.Size(), kept.Bytes, "what a strip removes isn't counted")
}

func TestWriteResult_Refusals(t *testing.T) {
	t.Run("a job that hasn't ended", func(t *testing.T) {
		for _, state := range []State{Queued, Held, Running, ""} {
			dir := t.TempDir()
			keptFull(t, dir, 14)
			rec := keptEnded(14)
			rec.State = state

			_, err := WriteResult(dir, rec)

			assert.Error(t, err, "state %q", state)
			assert.NoFileExists(t, filepath.Join(JobDir(dir, 14), ResultFile))
		}
	})
	t.Run("a folder that is gone is not made again", func(t *testing.T) {
		dir := t.TempDir()
		_, err := WriteResult(dir, keptEnded(14))
		assert.ErrorIs(t, err, fs.ErrNotExist)
		assert.NoDirExists(t, JobDir(dir, 14))
	})
	t.Run("a directory in the file's place is no missing folder", func(t *testing.T) {
		dir := t.TempDir()
		writeFixtureFile(t, filepath.Join(JobDir(dir, 14), ResultFile, "x"))
		_, err := WriteResult(dir, keptEnded(14))
		require.Error(t, err)
		assert.NotErrorIs(t, err, fs.ErrNotExist)
	})
	t.Run("a relative dir", func(t *testing.T) {
		t.Chdir(t.TempDir())
		writeFixtureFile(t, "jobs/14/"+LogFile)
		_, err := WriteResult("jobs", keptEnded(14))
		assert.Error(t, err)
		assert.NoFileExists(t, "jobs/14/"+ResultFile)
	})
	t.Run("a folder that is a link", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("creating links needs privileges on Windows")
		}
		dir, outside := t.TempDir(), t.TempDir()
		require.NoError(t, os.Symlink(outside, JobDir(dir, 14)))
		_, err := WriteResult(dir, keptEnded(14))
		require.Error(t, err)
		assert.NotErrorIs(t, err, fs.ErrNotExist)
		assert.NoFileExists(t, filepath.Join(outside, ResultFile))
	})
}

func TestReadResult_Refusals(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"a newer version, whose record may have another shape", `{"version": 2, "record": [1]}`},
		{"no version", `{"record": {"id": 14, "state": "done"}}`},
		{"another job's record", `{"version": 1, "record": {"id": 15, "state": "done"}}`},
		{"a job that hadn't ended", `{"version": 1, "record": {"id": 14, "state": "running"}}`},
		{"no record", `{"version": 1}`},
		{"a torn file", `{"version": 1, "record": {"id": 1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFixtureFile(t, filepath.Join(JobDir(dir, 14), LogFile))
			require.NoError(t, os.WriteFile(filepath.Join(JobDir(dir, 14), ResultFile), []byte(tc.body), 0o600))
			_, err := ReadResult(dir, 14)
			require.Error(t, err)
			assert.NotErrorIs(t, err, fs.ErrNotExist)
		})
	}
	t.Run("the newer version is named", func(t *testing.T) {
		dir := t.TempDir()
		writeFixtureFile(t, filepath.Join(JobDir(dir, 14), LogFile))
		require.NoError(t, os.WriteFile(filepath.Join(JobDir(dir, 14), ResultFile), []byte(`{"version": 2, "record": [1]}`), 0o600))
		_, err := ReadResult(dir, 14)
		assert.ErrorContains(t, err, "has version 2: this loom reads 1 to 1")
	})
	t.Run("none", func(t *testing.T) {
		dir := t.TempDir()
		_, err := ReadResult(dir, 14)
		assert.ErrorIs(t, err, fs.ErrNotExist, "no folder")
		writeFixtureFile(t, filepath.Join(JobDir(dir, 14), LogFile))
		_, err = ReadResult(dir, 14)
		assert.ErrorIs(t, err, fs.ErrNotExist, "a folder without one")
	})
}

func TestLoadResults_OnlyTheResultsOfJobsThatHaveLeftTheList(t *testing.T) {
	dir := t.TempDir()
	write := func(id JobID) {
		t.Helper()
		_, err := WriteResult(dir, keptEnded(id))
		require.NoError(t, err)
	}
	keptFull(t, dir, 1) // unclean
	write(1)
	writeFixtureFile(t, filepath.Join(JobDir(dir, 2), LogFile)) // clean
	write(2)
	keptFull(t, dir, 3) // listed
	write(3)
	keptFull(t, dir, 4) // no result: a running job's, or one from before results were kept
	keptFull(t, dir, 5)
	require.NoError(t, os.WriteFile(filepath.Join(JobDir(dir, 5), ResultFile), []byte("{"), 0o600)) // broken
	keptFull(t, dir, 8)
	require.NoError(t, os.WriteFile(filepath.Join(JobDir(dir, 8), ResultFile), []byte(`{"version": 2, "record": [1]}`), 0o600)) // a newer loom's
	writeFixtureFile(t, filepath.Join(dir, StoreFile))
	for _, name := range []string{"notes", "007", "-1", "0"} { // no job's folder
		writeFixtureFile(t, filepath.Join(dir, name, LogFile))
		require.NoError(t, os.WriteFile(filepath.Join(dir, name, ResultFile), []byte(`{"version": 1, "record": {"id": 7, "state": "done"}}`), 0o600))
	}
	if runtime.GOOS != "windows" {
		require.NoError(t, os.Symlink(JobDir(dir, 2), JobDir(dir, 6)))
	}

	kept, err := LoadResults(dir, func(id JobID) bool { return id == 3 })

	var each interface{ Unwrap() []error }
	require.ErrorAs(t, err, &each, "a record that can't be read is said, beside the good results")
	require.Len(t, each.Unwrap(), 2, "a folder with no record is a live job's, and no error")
	assert.ErrorContains(t, each.Unwrap()[0], "job 5's result: ")
	assert.ErrorContains(t, each.Unwrap()[1], "job 8's result: ")
	assert.ErrorContains(t, each.Unwrap()[1], "has version 2")

	require.Len(t, kept, 2)
	assert.Equal(t, keptEnded(1), kept[0].Record)
	assert.True(t, kept[0].Unclean)
	assert.Equal(t, keptEnded(2), kept[1].Record)
	assert.False(t, kept[1].Unclean)
	assert.Equal(t, kept[0].Bytes, kept[1].Bytes, "both count their log and record alone")
	assert.Positive(t, kept[1].Bytes)
	assert.FileExists(t, filepath.Join(JobDir(dir, 1), SpecFile), "a load removes nothing")
	for _, id := range []JobID{5, 8} {
		assert.FileExists(t, filepath.Join(JobDir(dir, id), SpecFile), "job %d's folder is left alone", id)
	}

	none, err := LoadResults(filepath.Join(dir, "absent"), func(JobID) bool { return false })
	require.NoError(t, err, "no jobs directory yet")
	assert.Empty(t, none)
	_, err = LoadResults(filepath.Join(dir, StoreFile), func(JobID) bool { return false })
	assert.Error(t, err, "a dir that can't be listed")
}

func TestStripJobDir_LeavesTheLogAndTheRecord(t *testing.T) {
	dir := t.TempDir()
	for _, id := range []JobID{14, 140} {
		keptFull(t, dir, id)
		_, err := WriteResult(dir, keptEnded(id))
		require.NoError(t, err)
	}
	writeFixtureFile(t, filepath.Join(JobDir(dir, 14), ResultFile+".tmp.123")) // a write cut short

	require.NoError(t, StripJobDir(dir, 14))

	assert.ElementsMatch(t, []string{LogFile, ResultFile}, keptNames(t, dir, 14))
	got, err := ReadResult(dir, 14)
	require.NoError(t, err)
	assert.Equal(t, keptEnded(14), got)
	assert.Contains(t, keptNames(t, dir, 140), SpecFile, "another job's folder is left alone")
	require.NoError(t, StripJobDir(dir, 14), "a stripped folder has nothing more to lose")
	assert.ElementsMatch(t, []string{LogFile, ResultFile}, keptNames(t, dir, 14))
}

func TestStripJobDir_DoesNotFollowLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating links needs privileges on Windows")
	}
	dir, outside := t.TempDir(), t.TempDir()
	writeFixtureFile(t, filepath.Join(outside, "keep.txt"))
	keptFull(t, dir, 9)
	_, err := WriteResult(dir, keptEnded(9))
	require.NoError(t, err)
	require.NoError(t, os.Symlink(outside, filepath.Join(JobDir(dir, 9), "tree")))
	require.NoError(t, os.Symlink(filepath.Join(outside, "keep.txt"), filepath.Join(JobDir(dir, 9), "file")))

	require.NoError(t, StripJobDir(dir, 9))

	assert.ElementsMatch(t, []string{LogFile, ResultFile}, keptNames(t, dir, 9), "the links go")
	assert.FileExists(t, filepath.Join(outside, "keep.txt"), "what they point at stays")
}

// TestStripJobDir_RefusesWhatItCannotProve: every refusal leaves every file
// where it was.
func TestStripJobDir_RefusesWhatItCannotProve(t *testing.T) {
	// strippable is job 5's folder under dir, complete, which a strip would
	// empty were the path or the folder in order.
	strippable := func(t *testing.T, dir string) {
		t.Helper()
		keptFull(t, dir, 5)
		_, err := WriteResult(dir, keptEnded(5))
		require.NoError(t, err)
	}
	t.Run("a folder with no record", func(t *testing.T) {
		dir := t.TempDir()
		keptFull(t, dir, 5)
		assert.ErrorIs(t, StripJobDir(dir, 5), fs.ErrNotExist)
		assert.FileExists(t, filepath.Join(JobDir(dir, 5), SpecFile))
	})
	t.Run("a folder whose record is another job's", func(t *testing.T) {
		dir := t.TempDir()
		strippable(t, dir)
		require.NoError(t, os.Rename(JobDir(dir, 5), JobDir(dir, 6)))
		assert.Error(t, StripJobDir(dir, 6))
		assert.FileExists(t, filepath.Join(JobDir(dir, 6), SpecFile))
	})
	t.Run("an empty or relative dir", func(t *testing.T) {
		root := t.TempDir()
		t.Chdir(root)
		strippable(t, root)
		strippable(t, filepath.Join(root, "jobs"))
		for _, dir := range []string{"", "jobs"} {
			assert.Error(t, StripJobDir(dir, 5), "dir %q", dir)
		}
		assert.FileExists(t, filepath.Join("5", SpecFile))
		assert.FileExists(t, filepath.Join("jobs", "5", SpecFile))
	})
	t.Run("an ID below 1", func(t *testing.T) {
		dir := t.TempDir()
		for _, name := range []string{"0", "-3"} {
			writeFixtureFile(t, filepath.Join(dir, name, SpecFile))
			require.NoError(t, os.WriteFile(filepath.Join(dir, name, ResultFile), []byte(`{"version": 1, "record": {"id": `+name+`, "state": "done"}}`), 0o600))
		}
		assert.Error(t, StripJobDir(dir, 0))
		assert.Error(t, StripJobDir(dir, -3))
		assert.FileExists(t, filepath.Join(dir, "0", SpecFile))
		assert.FileExists(t, filepath.Join(dir, "-3", SpecFile))
	})
	t.Run("a dir the kernel resolves differently from its text", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("creating links needs privileges on Windows")
		}
		root := t.TempDir()
		realDir := filepath.Join(root, "real")
		require.NoError(t, os.MkdirAll(filepath.Join(realDir, "sub"), 0o700))
		require.NoError(t, os.Symlink(filepath.Join(realDir, "sub"), filepath.Join(root, "lnk")))
		strippable(t, filepath.Join(root, "jobs"))
		strippable(t, filepath.Join(realDir, "jobs"))

		assert.Error(t, StripJobDir(root+"/lnk/../jobs", 5))
		assert.FileExists(t, filepath.Join(root, "jobs", "5", SpecFile))
		assert.FileExists(t, filepath.Join(realDir, "jobs", "5", SpecFile))
	})
	t.Run("a folder that is a link", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("creating links needs privileges on Windows")
		}
		dir, outside := t.TempDir(), t.TempDir()
		strippable(t, outside)
		require.NoError(t, os.Symlink(JobDir(outside, 5), JobDir(dir, 5)))
		assert.Error(t, StripJobDir(dir, 5))
		assert.FileExists(t, filepath.Join(JobDir(outside, 5), SpecFile))
	})
}

func TestMissingJobTexts(t *testing.T) {
	assert.Equal(t, "there is no job 99999", NoJobText(99999))
	assert.Equal(t, "job 14 is no longer kept: its record and log are gone, and this says nothing of how it ended", GoneJobText(14))
}
