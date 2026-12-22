package flowcore

import (
	"math"
	"strings"
)

// AnyIndent is OutsideFences' maxIndent for a plan: a fence opens at any
// indent, as check_plan.py reads one, because plans nest blocks in lists.
const AnyIndent = math.MaxInt

// fence is a line that may open or close a fenced code block.
type fence struct {
	mark   string // its run of three or more backticks or tildes
	indent int    // the columns before it, a tab counting four
	rest   string // the text after it
}

// fenceOf reads line as a fence; ok is false when it is none.
func fenceOf(line string) (f fence, ok bool) {
	t := strings.TrimLeft(line, " \t")
	if t == "" || (t[0] != '`' && t[0] != '~') {
		return fence{}, false
	}
	rest := strings.TrimLeft(t, t[:1])
	f = fence{mark: t[:len(t)-len(rest)], rest: rest}
	for _, c := range line[:len(line)-len(t)] {
		if c == '\t' {
			f.indent += 4
		} else {
			f.indent++
		}
	}
	return f, len(f.mark) >= 3
}

// opens reports whether f opens a block: an info string after backticks
// holds no backtick (a line that does is prose with a code span).
func (f fence) opens() bool {
	return f.mark[0] != '`' || !strings.Contains(f.rest, "`")
}

// closes reports whether f closes the block open opened: the same character,
// at least as long, indented at most three columns more, and nothing but
// white space after it.
func (f fence) closes(open fence) bool {
	return strings.HasPrefix(f.mark, open.mark) && f.indent <= open.indent+3 && strings.Trim(f.rest, " \t\r\n\v\f") == ""
}

// OutsideFences calls visit with the index of each line of lines, from from
// on, that is neither inside a fenced code block nor a fence that opens or
// closes one, until visit says to stop. A line indented more than maxIndent
// columns opens no block (AnyIndent sets no limit). The rule is
// check_plan.py's Fences: change both, and flow/testdata/fences.md, which
// both sides' tests read.
func OutsideFences(lines []string, from, maxIndent int, visit func(i int) bool) {
	var open fence // its mark is "" outside a block
	for i := from; i < len(lines); i++ {
		f, ok := fenceOf(lines[i])
		switch {
		case open.mark != "":
			if ok && f.closes(open) {
				open = fence{}
			}
		case ok && f.indent <= maxIndent && f.opens():
			open = f
		case !visit(i):
			return
		}
	}
}
