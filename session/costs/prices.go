package costs

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/aidan-bailey/loom/flow"
)

// Prices is prices.toml: rows in file order (the first prefix match wins, as
// agent_costs.py's price_of does), the long-prompt tiers and the US-only
// multiplier. Prices are USD per million tokens: input, 5-minute cache
// write, 1-hour cache write, cache read, output.
type Prices struct {
	id     uint64 // this parse's, never 0: File.Figures' cache key
	rows   []priceRow
	tiers  map[string]tier
	usOnly float64
}

type priceRow struct {
	name   string
	prices [5]float64
}

type tier struct {
	over   int64
	prices [5]float64
}

// LoadPrices parses the price table loom ships (flow/lib/prices.toml).
func LoadPrices() (Prices, error) { return ParsePrices(flow.Prices()) }

var (
	bareKey    = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	dateValue  = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
	tierHeader = regexp.MustCompile(`^\[long_prompt\.([A-Za-z0-9_-]+)\]$`)
)

// pricesSeq numbers the parses (Prices.id).
var pricesSeq atomic.Uint64

// ParsePrices parses the TOML subset prices.toml uses: comments, bare keys,
// `key = number|date|[numbers]`, and the [models], [long_prompt] and
// [long_prompt.<model>] tables. Anything else is an error, as is any check
// agent_costs.py's load_prices makes: a price is never guessed.
func ParsePrices(data []byte) (Prices, error) {
	p := Prices{id: pricesSeq.Add(1), tiers: map[string]tier{}}
	section := ""             // "", "models", "long_prompt" or "long_prompt.<model>"
	seen := map[string]bool{} // "[table]" headers and "table\x00key" keys
	var tierNames []string
	for i, raw := range strings.Split(string(data), "\n") {
		n := i + 1
		fail := func(format string, args ...any) (Prices, error) {
			return Prices{}, fmt.Errorf("prices.toml:%d: "+format, append([]any{n}, args...)...)
		}
		line, _, _ := strings.Cut(raw, "#")
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") && !strings.Contains(line, "=") {
			if seen[line] {
				return fail("table %s defined twice", line)
			}
			seen[line] = true
			switch {
			case line == "[models]":
				section = "models"
			case line == "[long_prompt]":
				section = "long_prompt"
			case tierHeader.MatchString(line):
				name := tierHeader.FindStringSubmatch(line)[1]
				section = "long_prompt." + name
				tierNames = append(tierNames, name)
			default:
				return fail("unknown table %s", line)
			}
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return fail("not a key = value line: %q", raw)
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if !bareKey.MatchString(key) {
			return fail("not a bare key: %q", key)
		}
		if seen[section+"\x00"+key] {
			return fail("%s given twice", key)
		}
		seen[section+"\x00"+key] = true
		switch section {
		case "":
			if key == "us_only" {
				f, err := parseNumber(value)
				if err != nil {
					return fail("us_only must be a number, got %q", value)
				}
				p.usOnly = f
				continue
			}
			if _, err := parseNumber(value); err != nil && !dateValue.MatchString(value) {
				if _, err := parseRow(value); err != nil {
					return fail("a value prices.toml's subset doesn't know: %q", value)
				}
			}
		case "models":
			row, err := parseRow(value)
			if err != nil {
				return fail(wrongPriceRow, key)
			}
			p.rows = append(p.rows, priceRow{name: key, prices: row})
		case "long_prompt":
			return fail("the long_prompt tier of %s needs `over` and `prices`", key)
		default: // a tier
			name := strings.TrimPrefix(section, "long_prompt.")
			t := p.tiers[name]
			switch key {
			case "over":
				over, err := strconv.ParseInt(strings.ReplaceAll(value, "_", ""), 10, 64)
				if !integerLiteral.MatchString(value) || err != nil {
					return fail("the long_prompt `over` of %s must be an integer token count", name)
				}
				t.over = over
			case "prices":
				row, err := parseRow(value)
				if err != nil {
					return fail(wrongPriceRow, name)
				}
				t.prices = row
			default:
				return fail("a long_prompt tier holds only `over` and `prices`, not %s", key)
			}
			p.tiers[name] = t
		}
	}
	defined := map[string]bool{"us_only": seen["\x00us_only"], "models": seen["[models]"],
		"long_prompt": seen["[long_prompt]"] || len(tierNames) > 0} // a sub-table defines its parent, as in TOML
	for _, key := range []string{"us_only", "models", "long_prompt"} {
		if !defined[key] {
			return Prices{}, fmt.Errorf("prices.toml: no `%s` (prices.toml needs it; nothing defaults)", key)
		}
	}
	for _, name := range tierNames {
		if !seen["long_prompt."+name+"\x00over"] || !seen["long_prompt."+name+"\x00prices"] {
			return Prices{}, fmt.Errorf("prices.toml: the long_prompt tier of %s needs `over` and `prices`", name)
		}
	}
	return p, nil
}

const wrongPriceRow = "the price row of %s must be 5 numbers (input, 5-minute cache write, 1-hour cache write, cache read, output)"

var errNotANumber = errors.New("not a number")

// integerLiteral is a TOML decimal integer: an optional sign, no leading
// zero, and underscores only between digits.
var integerLiteral = regexp.MustCompile(`^[+-]?(0|[1-9](_?[0-9])*)$`)

// floatLiteral is a TOML decimal float with a fraction, an exponent or both.
var floatLiteral = regexp.MustCompile(`^[+-]?(0|[1-9](_?[0-9])*)(\.[0-9](_?[0-9])*)?([eE][+-]?[0-9](_?[0-9])*)?$`)

// parseNumber parses a TOML decimal integer or float.
func parseNumber(s string) (float64, error) {
	if !floatLiteral.MatchString(s) {
		return 0, errNotANumber
	}
	f, err := strconv.ParseFloat(strings.ReplaceAll(s, "_", ""), 64)
	if err != nil {
		return 0, errNotANumber
	}
	return f, nil
}

// parseRow parses a one-line array of exactly 5 numbers.
func parseRow(s string) ([5]float64, error) {
	var row [5]float64
	inner, ok := strings.CutPrefix(s, "[")
	if !ok {
		return row, errNotANumber
	}
	inner, ok = strings.CutSuffix(inner, "]")
	if !ok {
		return row, errNotANumber
	}
	parts := strings.Split(inner, ",")
	if len(parts) > 0 && strings.TrimSpace(parts[len(parts)-1]) == "" {
		parts = parts[:len(parts)-1] // a trailing comma
	}
	if len(parts) != 5 {
		return row, errNotANumber
	}
	for i, part := range parts {
		f, err := parseNumber(strings.TrimSpace(part))
		if err != nil {
			return row, err
		}
		row[i] = f
	}
	return row, nil
}

// price is the first row in file order whose name prefixes model: its name
// and prices, false for an unpriced model.
func (p Prices) price(model string) (string, [5]float64, bool) {
	for _, r := range p.rows {
		if strings.HasPrefix(model, r.name) {
			return r.name, r.prices, true
		}
	}
	return "", [5]float64{}, false
}

// isLongPrompt is is_long_prompt: whether a prompt of this many tokens is
// priced at the model's long-prompt tier.
func (p Prices) isLongPrompt(model string, prompt int64) bool {
	name, _, ok := p.price(model)
	if !ok {
		return false
	}
	t, ok := p.tiers[name]
	return ok && prompt > t.over
}

// tierPrices is tier_prices: a model's prices at the tier a request's
// prompt put it in, false for an unpriced model.
func (p Prices) tierPrices(model string, longPrompt bool) ([5]float64, bool) {
	name, prices, ok := p.price(model)
	if !ok {
		return prices, false
	}
	if t, ok := p.tiers[name]; longPrompt && ok {
		return t.prices, true
	}
	return prices, true
}

// geoFactor is geo_factor: the price multiplier of a request's inference
// geography.
func (p Prices) geoFactor(us bool) float64 {
	if us {
		return p.usOnly
	}
	return 1.0
}
