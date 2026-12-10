package costs

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestPyDumpsLen pins each length to Python's, measured with
// python3 -c 'import json,sys; print(len(json.dumps(json.loads(sys.argv[1]))))' '<raw>'.
func TestPyDumpsLen(t *testing.T) {
	for _, c := range []struct {
		raw  string
		want int64
	}{
		{`{}`, 2},
		{`[]`, 2},
		{`{"a":1,"b":[1,2]}`, 21},
		{`"é"`, 8},
		{`"😀"`, 14},
		{"\"\x7f\"", 8}, // DEL written raw
		{`"a/b"`, 5},
		{`"\n\t\u0001"`, 12},
		{`1.50`, 3},
		{`1e5`, 8},
		{`1E400`, 8}, // Infinity
		{`-0`, 1},
		{`0.00001`, 5}, // 1e-05
		{`1e16`, 5},    // 1e+16
		{`123456789012345678901234567890`, 30},
		{`true`, 4},
		{`null`, 4},
		{`{"x":{"k":1,"k":"longer"},"y":[{"z":null}]}`, 42}, // the duplicate key keeps its last value
		{`1e-400`, 3},              // 0.0
		{`-0.0`, 4},                // -0.0
		{`0.0001`, 6},              // positional down to e-4
		{`1234567890123456.0`, 18}, // positional up to e+15
		{`12345678901234567.0`, 22},
		{`[1.5e300,-2.5e-7,100.0]`, 27},
		{"{\"é\":\"x\u2028y\"}", 22}, // a raw U+2028
		{`"\ud800"`, 8},              // a lone surrogate
	} {
		assert.Equal(t, c.want, pyDumpsLen(json.RawMessage(c.raw)), "%s", c.raw)
	}
}

func TestPyFalsy(t *testing.T) {
	for raw, want := range map[string]bool{
		`null`: true, `false`: true, `0`: true, `-0`: true, `0.0`: true, `""`: true, `[]`: true, `{ }`: true,
		`true`: false, `1`: false, `" "`: false, `[0]`: false, `{"a":1}`: false,
	} {
		assert.Equal(t, want, pyFalsy(json.RawMessage(raw)), raw)
	}
}

// TestPyDecodeReplace pins Python's bytes.decode("utf-8", "replace"):
// one U+FFFD per maximal invalid subpart.
func TestPyDecodeReplace(t *testing.T) {
	for in, want := range map[string]string{
		"ok é":             "ok é",
		"a\xe2\x80b":       "a�b", // a truncated 3-byte sequence is one subpart
		"\xff\xfe":         "��",  // bytes that start nothing, one each
		"\xed\xa0\x80":     "���", // an encoded surrogate: ED's second byte stops at 9F
		"\xf0\x9f\x98x":    "�x",  // a truncated 4-byte sequence
		"\xe0\x80\x80":     "���", // an overlong: E0's second byte starts at A0
		"\xc0\xaf\xf4\x90": "����",
	} {
		assert.Equal(t, want, string(pyDecodeReplace([]byte(in))), "%q", in)
	}
}
