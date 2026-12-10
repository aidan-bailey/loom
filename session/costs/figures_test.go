package costs

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestSummarize(t *testing.T) {
	at := func(s int) time.Time { return time.Date(2026, 12, 10, 10, 0, s, 0, time.UTC) }
	a := FileFigures{
		Total: Usage{Requests: 2, Input: 10, Output: 20, CacheRead: 30, Write5m: 4, Write1h: 5, Thinking: 6, Unpriced: 1, USD: 1.5, USDThinking: 0.5},
		ByModel: map[string]Usage{
			"claude-sonnet-5-5": {Requests: 1, Input: 10, Output: 20, USD: 1.5, USDThinking: 0.5},
			"claude-unknown-1":  {Requests: 1, CacheRead: 30, Unpriced: 1},
		},
		Spend: []Spend{{At: at(1), USD: 1}, {At: at(5), USD: 1}},
	}
	b := FileFigures{
		Total:   Usage{Requests: 1, Input: 1, Write5m: 1, USD: 3, USDThinking: 0},
		ByModel: map[string]Usage{"claude-opus-5-5": {Requests: 1, Input: 1, Write5m: 1, USD: 3}},
		Spend:   []Spend{{At: at(3), USD: 3}},
	}

	got, spend := Summarize("default", []FileFigures{a, b})

	opus, opusThinking, sonnet, sonnetThinking := 3.0, 0.0, 1.5, 0.5
	assert.Equal(t, SessionUsage{
		Account: "default", USD: 4.5, USDThinking: 0.5, Unpriced: []string{"claude-unknown-1"},
		Tokens: Tokens{Input: 11, Output: 20, CacheRead: 30, CacheWrite: 10, Thinking: 6},
		ByModel: []ModelUsage{
			{Model: "claude-opus-5-5", USD: &opus, USDThinking: &opusThinking, Tokens: Tokens{Input: 1, CacheWrite: 1}},
			{Model: "claude-sonnet-5-5", USD: &sonnet, USDThinking: &sonnetThinking, Tokens: Tokens{Input: 10, Output: 20}},
			{Model: "claude-unknown-1", Tokens: Tokens{CacheRead: 30}},
		},
	}, got)
	assert.Equal(t, []Spend{{At: at(1), USD: 1}, {At: at(3), USD: 3}, {At: at(5), USD: 1}}, spend, "merged and sorted")

	none, _ := Summarize("x", []FileFigures{b})
	assert.NotNil(t, none.Unpriced)
	assert.Empty(t, none.Unpriced)
}

func TestSummarize_TiesByName(t *testing.T) {
	f := FileFigures{ByModel: map[string]Usage{"b": {USD: 1}, "a": {USD: 0.5, USDThinking: 0.5}, "c": {USD: 2}}}
	got, _ := Summarize("x", []FileFigures{f})
	var names []string
	for _, m := range got.ByModel {
		names = append(names, m.Model)
	}
	assert.Equal(t, []string{"c", "a", "b"}, names)
}

func TestThinkingEstimate_RoundsHalfToEven(t *testing.T) {
	// Ten steps without thinking measure 2 characters a token; then thinking steps whose growth less
	// their characters' tokens is 6.5 and 7.5, which Python's round takes to 6 and 8.
	var steps []step
	for i := 0; i < 10; i++ {
		steps = append(steps, step{context: int64(10 * i), chars: 20})
	}
	steps = append(steps, step{context: 100, chars: 7, thinking: true}, step{context: 110, chars: 5, thinking: true}, step{context: 120})
	est, ratio := thinkingEstimate(steps)
	assert.Equal(t, 2.0, ratio)
	assert.Equal(t, []int64{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 6, 8, 0}, est)
}
