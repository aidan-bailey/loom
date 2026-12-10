package costs

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/session/transcript"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const fixtureProject = "testdata/project"

// scriptTotal is agent_costs.py's Usage as its comment's `total` writes it.
type scriptTotal struct {
	Requests        int64   `json:"requests"`
	Input           int64   `json:"input"`
	Output          int64   `json:"output"`
	CacheRead       int64   `json:"cache_read"`
	Write5m         int64   `json:"write_5m"`
	Write1h         int64   `json:"write_1h"`
	Over100k        int64   `json:"over_100k"`
	Unpriced        int64   `json:"unpriced"`
	OutputEstimated int64   `json:"output_estimated"`
	Thinking        int64   `json:"thinking"`
	USD             float64 `json:"usd"`
	USDThinking     float64 `json:"usd_thinking"`
}

func loadPrices(t *testing.T) Prices {
	t.Helper()
	p, err := LoadPrices()
	require.NoError(t, err)
	return p
}

// figuresOf reads path in one Update.
func figuresOf(t *testing.T, path string, p Prices) FileFigures {
	t.Helper()
	var f File
	require.NoError(t, f.Update(path))
	return f.Figures(p)
}

var commentRE = regexp.MustCompile(`(?s)<!-- agent-costs (\{.*?\}) -->`)

func TestFile_MatchesTheScript(t *testing.T) {
	p := loadPrices(t)
	raw, err := os.ReadFile("testdata/script_figures.json")
	require.NoError(t, err)
	var golden map[string]scriptTotal
	require.NoError(t, json.Unmarshal(raw, &golden))

	conversations, agents, err := transcript.Paths(fixtureProject)
	require.NoError(t, err)
	require.Len(t, conversations, len(golden))
	for _, main := range conversations {
		id := strings.TrimSuffix(filepath.Base(main), ".jsonl")
		want, ok := golden[id]
		require.True(t, ok, id)
		require.NotEmpty(t, agents[main], "each fixture conversation has a subagent")

		var got Usage
		for _, path := range append([]string{main}, agents[main]...) {
			got.Add(figuresOf(t, path, p).Total)
		}
		assert.Equal(t, scriptTotal{
			Requests: got.Requests, Input: got.Input, Output: got.Output, CacheRead: got.CacheRead,
			Write5m: got.Write5m, Write1h: got.Write1h, Over100k: got.Over100k, Unpriced: got.Unpriced,
			OutputEstimated: got.OutputEstimated, Thinking: got.Thinking, USD: want.USD, USDThinking: want.USDThinking,
		}, want, id)
		assert.InDelta(t, want.USD, got.USD, 1e-9, id)
		assert.InDelta(t, want.USDThinking, got.USDThinking, 1e-9, id)
	}

	t.Run("the golden file equals the script", func(t *testing.T) {
		if _, err := exec.LookPath("python3"); err != nil {
			t.Skip("python3 not installed: the golden file is not checked against the script")
		}
		for _, main := range conversations {
			id := strings.TrimSuffix(filepath.Base(main), ".jsonl")
			abs, err := filepath.Abs(main)
			require.NoError(t, err)
			cmd := exec.Command("python3", "flow/lib/agent_costs.py", "session", abs)
			cmd.Dir = filepath.Join("..", "..")
			cmd.Env = append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1")
			out, err := cmd.Output()
			require.NoError(t, err, id)
			m := commentRE.FindSubmatch(out)
			require.NotNil(t, m, "the script's agent-costs comment: %s", out)
			var comment struct {
				Total scriptTotal `json:"total"`
			}
			require.NoError(t, json.Unmarshal(m[1], &comment))
			assert.Equal(t, golden[id], comment.Total, "%s: testdata/script_figures.json has drifted from agent_costs.py", id)
		}
	})
}

func TestFile_ThePartsOfTheFixture(t *testing.T) {
	p := loadPrices(t)
	conversations, agents, err := transcript.Paths(fixtureProject)
	require.NoError(t, err)
	a := conversations[0]
	main := figuresOf(t, a, p)
	assert.NotEqual(t, defaultCharsPerToken, main.Ratio, "the long transcript measures its own ratio")
	assert.Equal(t, defaultCharsPerToken, figuresOf(t, agents[a][0], p).Ratio, "a short one keeps the default")
	assert.Contains(t, main.ByModel, "claude-opus-5-5")
	assert.Len(t, main.Spend, int(main.Total.Requests)-1, "the request without a timestamp has no spend")
	sub := figuresOf(t, agents[a][0], p)
	assert.Equal(t, int64(1), sub.ByModel["claude-unknown-1"].Unpriced)
	assert.Equal(t, int64(3), sub.ByModel["claude-haiku-5-5"].Over100k)
}

// copyInChunks appends src to dst size bytes at a time, calling each after
// every chunk.
func copyInChunks(t *testing.T, src, dst string, size int, each func()) {
	t.Helper()
	data, err := os.ReadFile(src)
	require.NoError(t, err)
	fh, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	require.NoError(t, err)
	defer fh.Close()
	for i := 0; i < len(data); i += size {
		_, err := fh.Write(data[i:min(i+size, len(data))])
		require.NoError(t, err)
		each()
	}
}

func TestFile_IncrementalEqualsOneShot(t *testing.T) {
	p := loadPrices(t)
	conversations, agents, err := transcript.Paths(fixtureProject)
	require.NoError(t, err)
	for _, src := range append(conversations, agents[conversations[0]]...) {
		dst := filepath.Join(t.TempDir(), "t.jsonl")
		var f File
		updates := 0
		copyInChunks(t, src, dst, 97, func() {
			require.NoError(t, f.Update(dst))
			updates++
		})
		require.Greater(t, updates, 10, "the copy is split into many chunks")
		assert.Equal(t, figuresOf(t, src, p), f.Figures(p), src)
	}
}

// line is one assistant record of message id with the given output.
func line(id, ts string, output int) string {
	return `{"timestamp":"` + ts + `","message":{"id":"` + id + `","role":"assistant","model":"claude-opus-5-5",` +
		`"usage":{"input_tokens":1000,"output_tokens":` + itoa(output) + `}}}`
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

func appendFile(t *testing.T, path, content string) {
	t.Helper()
	fh, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	_, err = fh.WriteString(content)
	require.NoError(t, err)
	require.NoError(t, fh.Close())
}

func TestFile_UnterminatedLastLine(t *testing.T) {
	p := loadPrices(t)
	path := filepath.Join(t.TempDir(), "t.jsonl")
	writeFile(t, path, line("a", "2026-12-10T10:00:00Z", 10))
	var f File
	require.NoError(t, f.Update(path))
	assert.Equal(t, int64(1), f.Figures(p).Total.Requests, "a whole object without its newline is read")

	appendFile(t, path, "\n"+line("b", "2026-12-10T10:00:01Z", 20)[:30])
	require.NoError(t, f.Update(path))
	got := f.Figures(p).Total
	assert.Equal(t, int64(1), got.Requests, "the old record counts once; half a record not at all")
	assert.Equal(t, int64(10), got.Output)

	appendFile(t, path, line("b", "2026-12-10T10:00:01Z", 20)[30:]+"\n")
	require.NoError(t, f.Update(path))
	got = f.Figures(p).Total
	assert.Equal(t, int64(2), got.Requests)
	assert.Equal(t, int64(30), got.Output)
}

func TestFile_ShrunkOrReplacedFileIsReread(t *testing.T) {
	p := loadPrices(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "t.jsonl")
	writeFile(t, path, line("a", "2026-12-10T10:00:00Z", 10)+"\n"+line("b", "2026-12-10T10:00:01Z", 20)+"\n")
	var f File
	require.NoError(t, f.Update(path))
	require.Equal(t, int64(2), f.Figures(p).Total.Requests)

	writeFile(t, path, line("c", "2026-12-10T10:00:02Z", 7)+"\n") // truncated in place, smaller
	require.NoError(t, f.Update(path))
	fresh := figuresOf(t, path, p)
	assert.Equal(t, fresh, f.Figures(p), "a shrunk file is read again from the start")
	assert.Equal(t, int64(7), fresh.Total.Output)

	other := filepath.Join(dir, "new.jsonl")
	writeFile(t, other, line("d", "2026-12-10T10:00:03Z", 5)+"\n"+line("e", "2026-12-10T10:00:04Z", 6)+"\n")
	require.NoError(t, os.Rename(other, path))
	require.NoError(t, f.Update(path))
	fresh = figuresOf(t, path, p)
	assert.Equal(t, fresh, f.Figures(p), "a replaced file is read again from the start")
	assert.Equal(t, int64(11), fresh.Total.Output)
}

func TestFile_ReadsOnlyTheAppendedBytes(t *testing.T) {
	p := loadPrices(t)
	path := filepath.Join(t.TempDir(), "t.jsonl")
	first := line("a", "2026-12-10T10:00:00Z", 10) + "\n"
	writeFile(t, path, first)
	var f File
	require.NoError(t, f.Update(path))

	// Same size, same inode: output 10 becomes 90 before the offset.
	fh, err := os.OpenFile(path, os.O_WRONLY, 0o600)
	require.NoError(t, err)
	_, err = fh.WriteAt([]byte(strings.Replace(first, `"output_tokens":10`, `"output_tokens":90`, 1)), 0)
	require.NoError(t, err)
	require.NoError(t, fh.Close())
	appendFile(t, path, line("b", "2026-12-10T10:00:01Z", 20)+"\n")

	require.NoError(t, f.Update(path))
	got := f.Figures(p).Total
	assert.Equal(t, int64(2), got.Requests, "the append is counted")
	assert.Equal(t, int64(30), got.Output, "the overwritten bytes were not read again")
	assert.Equal(t, int64(110), figuresOf(t, path, p).Total.Output, "a fresh read sees them")
}

func TestFile_RepeatedIDKeepsEachIntegerAtItsLargest(t *testing.T) {
	p := loadPrices(t)
	path := filepath.Join(t.TempDir(), "t.jsonl")
	rec := func(usage string) string {
		return `{"timestamp":"2026-12-10T10:00:00Z","message":{"id":"m","role":"assistant","model":"claude-opus-5-5","usage":` + usage + `}}` + "\n"
	}
	writeFile(t, path, rec(`{"input_tokens":5,"output_tokens":9,"cache_creation":{"ephemeral_5m_input_tokens":3,"ephemeral_1h_input_tokens":0}}`)+
		rec(`{"input_tokens":4,"output_tokens":12,"cache_read_input_tokens":2.0,"cache_creation":{"ephemeral_5m_input_tokens":99,"ephemeral_1h_input_tokens":0}}`))
	got := figuresOf(t, path, p).Total
	assert.Equal(t, Usage{Requests: 1, Input: 5, Output: 12, Write5m: 3, USD: got.USD}, got,
		"each integer at its largest, a float not counted, the nested cache_creation the first record's")
}

func TestFile_AMissingFileIsAnError(t *testing.T) {
	var f File
	assert.Error(t, f.Update(filepath.Join(t.TempDir(), "gone.jsonl")))
}

// sameFigures reports whether a and b are one cached value: the same map
// and the same spend backing array.
func sameFigures(a, b FileFigures) bool {
	return reflect.ValueOf(a.ByModel).Pointer() == reflect.ValueOf(b.ByModel).Pointer() &&
		len(a.Spend) > 0 && len(b.Spend) > 0 && &a.Spend[0] == &b.Spend[0]
}

func TestFile_FiguresAreKeptWhileNothingChanges(t *testing.T) {
	p := loadPrices(t)
	path := filepath.Join(t.TempDir(), "t.jsonl")
	writeFile(t, path, line("a", "2026-12-10T10:00:00Z", 10)+"\n")
	var f File
	require.NoError(t, f.Update(path))
	first := f.Figures(p)
	assert.True(t, sameFigures(first, f.Figures(p)), "an unchanged file returns the kept value")

	require.NoError(t, f.Update(path))
	assert.True(t, sameFigures(first, f.Figures(p)), "an Update that read nothing keeps it")

	appendFile(t, path, line("b", "2026-12-10T10:00:01Z", 20)[:30])
	require.NoError(t, f.Update(path))
	assert.True(t, sameFigures(first, f.Figures(p)), "half a record consumes nothing: still kept")

	appendFile(t, path, line("b", "2026-12-10T10:00:01Z", 20)[30:]+"\n")
	require.NoError(t, f.Update(path))
	grown := f.Figures(p)
	assert.False(t, sameFigures(first, grown), "an append recomputes")
	assert.Equal(t, int64(2), grown.Total.Requests)
	assert.Equal(t, figuresOf(t, path, p), grown)

	writeFile(t, path, line("c", "2026-12-10T10:00:02Z", 5)+"\n") // shorter: a reset
	require.NoError(t, f.Update(path))
	reset := f.Figures(p)
	assert.False(t, sameFigures(grown, reset), "a reset recomputes")
	assert.Equal(t, int64(1), reset.Total.Requests)
	assert.Equal(t, int64(5), reset.Total.Output)

	other := loadPrices(t)
	again := f.Figures(other)
	assert.False(t, sameFigures(reset, again), "other prices recompute")
	assert.Equal(t, reset, again)
}
