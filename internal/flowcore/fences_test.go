package flowcore

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// outside is the text of the lines OutsideFences visits.
func outside(lines []string, from, maxIndent int) []string {
	var got []string
	OutsideFences(lines, from, maxIndent, func(i int) bool {
		got = append(got, lines[i])
		return true
	})
	return got
}

// The table is check_plan_test.py's test_the_fence_rule: the board and
// check-plan read a plan's fences by one rule.
func TestOutsideFences(t *testing.T) {
	f3, f4 := strings.Repeat("`", 3), strings.Repeat("`", 4)
	for _, c := range []struct {
		name, opener, line string
		closes             bool
	}{
		{"the same fence", f3, f3, true},
		{"a longer one", f3, f4, true},
		{"a shorter one", f4, f3, false},
		{"the other character", f3, "~~~", false},
		{"backticks for tildes", "~~~", f3, false},
		{"an info word", f3, f3 + "rust", false},
		{"trailing white space", f3, f3 + " \t", true},
		{"a non-breaking space", f3, f3 + "\u00a0", false},
		{"a carriage return", f3 + "\r", f3 + "\r", true},
		{"three columns more", f3, "   " + f3, true},
		{"four columns more", f3, "    " + f3, false},
		{"a tab more", f3, "\t" + f3, false},
		{"three more than an indented opener", "    " + f3, "       " + f3, true},
		{"four more than an indented opener", "\t" + f3, "        " + f3, false},
		{"less than an indented opener", "\t" + f3, f3, true},
	} {
		t.Run("closes: "+c.name, func(t *testing.T) {
			want := []string{"before"}
			if c.closes {
				want = append(want, "after")
			}
			assert.Equal(t, want, outside([]string{"before", c.opener, "code", c.line, "after"}, 0, AnyIndent))
		})
	}
	for _, c := range []struct {
		name, line string
		maxIndent  int
		opens      bool
	}{
		{"a backtick in the info string", f3 + "a`b", AnyIndent, false},
		{"a code span", f3 + "x" + f3, AnyIndent, false},
		{"two backticks", "``", AnyIndent, false},
		{"a backtick after tildes", "~~~a`b", AnyIndent, true},
		{"any indent", " \t      " + f3, AnyIndent, true},
		{"four columns under a limit of three", "    " + f3, 3, false},
		{"a tab under a limit of three", "\t" + f3, 3, false},
		{"three columns under a limit of three", "   " + f3, 3, true},
		{"four columns under no limit", "    " + f3, AnyIndent, true},
	} {
		t.Run("opens: "+c.name, func(t *testing.T) {
			want := []string{c.line, "after"}
			if c.opens {
				want = nil
			}
			assert.Equal(t, want, outside([]string{c.line, "after"}, 0, c.maxIndent))
		})
	}
}

// The limit is the opener's: a closer may sit three columns past its opener,
// so past the limit too.
func TestOutsideFences_TheLimitIsTheOpeners(t *testing.T) {
	assert.Equal(t, []string{"after"}, outside([]string{"  ~~~", "code", "     ~~~", "after"}, 0, 3))
}

func TestOutsideFences_StartsAtFromAndStopsWhenTold(t *testing.T) {
	lines := []string{"~~~", "a", "b", "c"}
	assert.Equal(t, []string{"a", "b", "c"}, outside(lines, 1, AnyIndent), "a fence above from is not read")
	var got []int
	OutsideFences(lines, 1, AnyIndent, func(i int) bool {
		got = append(got, i)
		return i < 2
	})
	assert.Equal(t, []int{1, 2}, got)
}
