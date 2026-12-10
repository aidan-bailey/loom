package costs

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParsePrices_TheShippedTable(t *testing.T) {
	p, err := LoadPrices()
	require.NoError(t, err)

	name, row, ok := p.price("claude-opus-5-5-20261201")
	require.True(t, ok)
	assert.Equal(t, "claude-opus-5-5", name)
	assert.Equal(t, [5]float64{4.0, 5.0, 8.0, 0.20, 20.0}, row)

	tier, ok := p.tiers["claude-haiku-5-5"]
	require.True(t, ok)
	assert.Equal(t, int64(100000), tier.over)
	assert.Equal(t, [5]float64{0.50, 0.625, 1.0, 0.05, 2.50}, tier.prices)
	assert.True(t, p.isLongPrompt("claude-haiku-5-5", 100001))
	assert.False(t, p.isLongPrompt("claude-haiku-5-5", 100000))
	assert.Equal(t, 1.1, p.usOnly)

	_, _, ok = p.price("claude-unknown-1")
	assert.False(t, ok)
}

func TestParsePrices_TheFirstPrefixMatchWins(t *testing.T) {
	p, err := ParsePrices([]byte("us_only = 1.1\n[models]\nclaude-x = [1, 1, 1, 1, 1]\nclaude-x-2 = [2, 2, 2, 2, 2]\n[long_prompt]\n"))
	require.NoError(t, err)
	name, _, _ := p.price("claude-x-2")
	assert.Equal(t, "claude-x", name, "file order, as price_of iterates the dict")
}

func TestParsePrices_RefusesWhatLoadPricesRefuses(t *testing.T) {
	const models = "[models]\nm = [1.0, 2.0, 3.0, 0.1, 5.0]\n"
	const tier = "[long_prompt.m]\nover = 100_000\nprices = [1, 2, 3, 4, 5]\n"
	good := "read = 2026-11-30\nus_only = 1.1 # trailing\n" + models + tier
	_, err := ParsePrices([]byte(good))
	require.NoError(t, err, "the base case parses")

	for name, text := range map[string]string{
		"no us_only":                strings.Replace(good, "us_only = 1.1 # trailing\n", "", 1),
		"no models":                 "us_only = 1.1\n" + tier,
		"no long_prompt":            "us_only = 1.1\n" + models,
		"a row of 4 numbers":        "us_only = 1.1\n[models]\nm = [1, 2, 3, 4]\n[long_prompt]\n",
		"a row holding a string":    "us_only = 1.1\n[models]\nm = [1, 2, \"3\", 4, 5]\n[long_prompt]\n",
		"a tier missing over":       "us_only = 1.1\n" + models + "[long_prompt.m]\nprices = [1, 2, 3, 4, 5]\n",
		"a tier missing prices":     "us_only = 1.1\n" + models + "[long_prompt.m]\nover = 5\n",
		"a non-integer over":        "us_only = 1.1\n" + models + "[long_prompt.m]\nover = 1.5\nprices = [1, 2, 3, 4, 5]\n",
		"a value under long_prompt": "us_only = 1.1\n" + models + "[long_prompt]\nm = 5\n",
		"an unknown line":           good + "what is this\n",
		"an unknown table":          good + "[other]\n",
		"a quoted key":              "us_only = 1.1\n[models]\n\"m\" = [1, 2, 3, 4, 5]\n[long_prompt]\n",
		"a multi-line array":        "us_only = 1.1\n[models]\nm = [\n1, 2, 3, 4, 5]\n[long_prompt]\n",
		"a string us_only":          strings.Replace(good, "us_only = 1.1", "us_only = \"1.1\"", 1),
		"a duplicate model":         good + "[models]\n",
	} {
		_, err := ParsePrices([]byte(text))
		assert.Error(t, err, name)
	}
}

func TestParsePrices_ATierNamedLikeATableIsStillATier(t *testing.T) {
	p, err := ParsePrices([]byte("us_only = 1.1\n[models]\nmodels = [1, 1, 1, 1, 1]\n[long_prompt.models]\nover = 10\nprices = [2, 2, 2, 2, 2]\n"))
	require.NoError(t, err)
	assert.Len(t, p.rows, 1)
	assert.Equal(t, tier{over: 10, prices: [5]float64{2, 2, 2, 2, 2}}, p.tiers["models"])
}
