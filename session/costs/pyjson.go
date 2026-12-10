package costs

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

// This file reproduces the Python measures agent_costs.py takes of decoded
// JSON: len() of a str, which counts code points, and len(json.dumps(x))
// with Python's defaults (ensure_ascii, separators ", " and ": ").

// pyLen is Python's len of the str s decodes to.
func pyLen(s string) int64 { return int64(utf8.RuneCountInString(s)) }

// pyDumpsLen is len(json.dumps(json.loads(raw))). raw must be valid JSON.
// An object's length doesn't depend on its key order, and a duplicate key
// keeps its last value, as json.loads does.
func pyDumpsLen(raw json.RawMessage) int64 {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return 0
	}
	switch raw[0] {
	case '{':
		var obj map[string]json.RawMessage
		if json.Unmarshal(raw, &obj) != nil {
			return 0
		}
		return pyObjectLen(obj, nil)
	case '[':
		var arr []json.RawMessage
		if json.Unmarshal(raw, &arr) != nil {
			return 0
		}
		n := int64(2)
		for i, v := range arr {
			if i > 0 {
				n += 2
			}
			n += pyDumpsLen(v)
		}
		return n
	case '"':
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return 0
		}
		return pyStrDumpsLen(s)
	case 't':
		return 4
	case 'f':
		return 5
	case 'n':
		return 4
	}
	return pyNumberDumpsLen(string(raw))
}

// pyObjectLen is the json.dumps length of obj without the keys skip drops.
func pyObjectLen(obj map[string]json.RawMessage, skip func(string) bool) int64 {
	n, kept := int64(2), 0
	for k, v := range obj {
		if skip != nil && skip(k) {
			continue
		}
		if kept > 0 {
			n += 2
		}
		kept++
		n += pyStrDumpsLen(k) + 2 + pyDumpsLen(v)
	}
	return n
}

// pyStrDumpsLen is the length of json.dumps of the str s: its quotes, a
// two-character escape for each of " \ \n \r \t \b \f, a \uXXXX for every
// other control character, DEL and every non-ASCII BMP code point, and a
// surrogate pair of them for each astral one.
func pyStrDumpsLen(s string) int64 {
	n := int64(2)
	for _, r := range s {
		switch {
		case r == '"' || r == '\\' || r == '\n' || r == '\r' || r == '\t' || r == '\b' || r == '\f':
			n += 2
		case r < 0x20:
			n += 6
		case r < 0x7f:
			n++
		case r <= 0xffff:
			n += 6
		default:
			n += 12
		}
	}
	return n
}

// pyNumberDumpsLen is the json.dumps length of a JSON number literal: an
// integer keeps its digits (Python's ints are exact; -0 is 0), and a float
// is Python's repr of it.
func pyNumberDumpsLen(lit string) int64 {
	if !strings.ContainsAny(lit, ".eE") {
		if lit == "-0" {
			return 1
		}
		return int64(len(lit))
	}
	f, err := strconv.ParseFloat(lit, 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) { // out of range is float()'s inf or 0.0
		return 0
	}
	return int64(len(pyFloatRepr(f)))
}

// pyFloatRepr is Python's repr of a float: the shortest digits that round
// trip, positional when the decimal exponent lies in -4..15 (with ".0" when
// there is no fraction), else d[.ddd]e±XX; infinities are json.dumps's
// Infinity and -Infinity.
func pyFloatRepr(f float64) string {
	switch {
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	case math.IsNaN(f):
		return "NaN"
	}
	e := strconv.FormatFloat(f, 'e', -1, 64) // -d.ddde±XX
	sign := ""
	if strings.HasPrefix(e, "-") {
		sign, e = "-", e[1:]
	}
	mant, expStr, _ := strings.Cut(e, "e")
	exp, _ := strconv.Atoi(expStr)
	digits := strings.Replace(mant, ".", "", 1)
	if exp < -4 || exp >= 16 {
		m := digits[:1]
		if len(digits) > 1 {
			m += "." + digits[1:]
		}
		es := strconv.Itoa(abs(exp))
		if len(es) < 2 {
			es = "0" + es
		}
		if exp < 0 {
			return sign + m + "e-" + es
		}
		return sign + m + "e+" + es
	}
	if exp < 0 {
		return sign + "0." + strings.Repeat("0", -exp-1) + digits
	}
	if len(digits) <= exp+1 {
		return sign + digits + strings.Repeat("0", exp+1-len(digits)) + ".0"
	}
	return sign + digits[:exp+1] + "." + digits[exp+1:]
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// pyFalsy reports whether the JSON value raw decodes to something Python
// reads as false: null, false, 0, "", [] or {}.
func pyFalsy(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return true
	}
	switch raw[0] {
	case 'n', 'f':
		return true
	case 't':
		return false
	case '"':
		return len(raw) == 2
	case '[', '{':
		inner := bytes.TrimSpace(raw[1 : len(raw)-1])
		return len(inner) == 0
	}
	f, err := strconv.ParseFloat(string(raw), 64)
	return err == nil && f == 0
}

// pyDecodeReplace is what Python's bytes.decode("utf-8", errors="replace")
// gives b, as UTF-8: every maximal invalid subpart becomes one U+FFFD (Go's
// decoders make one per byte). Valid input is returned as is.
func pyDecodeReplace(b []byte) []byte {
	if utf8.Valid(b) {
		return b
	}
	out := make([]byte, 0, len(b)+8)
	for i := 0; i < len(b); {
		r, size := utf8.DecodeRune(b[i:])
		if r != utf8.RuneError || size > 1 {
			out = append(out, b[i:i+size]...)
			i += size
			continue
		}
		i += maximalSubpart(b[i:])
		out = utf8.AppendRune(out, utf8.RuneError)
	}
	return out
}

// maximalSubpart is the length of the invalid sequence at the start of b
// that the Unicode "maximal subpart" practice replaces with one U+FFFD: the
// longest prefix that starts a well-formed sequence, or 1.
func maximalSubpart(b []byte) int {
	c := b[0]
	var need int
	lo, hi := byte(0x80), byte(0xbf) // the second byte's range
	switch {
	case c >= 0xc2 && c <= 0xdf:
		need = 1
	case c == 0xe0:
		need, lo = 2, 0xa0
	case c >= 0xe1 && c <= 0xec, c == 0xee, c == 0xef:
		need = 2
	case c == 0xed:
		need, hi = 2, 0x9f
	case c == 0xf0:
		need, lo = 3, 0x90
	case c >= 0xf1 && c <= 0xf3:
		need = 3
	case c == 0xf4:
		need, hi = 3, 0x8f
	default:
		return 1
	}
	n := 1
	for k := 0; k < need && n < len(b); k++ {
		x := b[n]
		if k == 0 && (x < lo || x > hi) || k > 0 && (x < 0x80 || x > 0xbf) {
			break
		}
		n++
	}
	return n
}
