package costs

import (
	"math"
	"sort"
	"time"
)

// The constants of agent_costs.py's counting.
const (
	charsPerToken        = 4   // CHARS_PER_TOKEN: the visible-output floor
	defaultCharsPerToken = 2.2 // DEFAULT_CHARS_PER_TOKEN
	minRatioSteps        = 10  // MIN_RATIO_STEPS
	minCharsPerToken     = 1.5 // MIN_CHARS_PER_TOKEN
	maxCharsPerToken     = 4.0 // MAX_CHARS_PER_TOKEN
)

// Usage is agent_costs.py's Usage dataclass, field for field: token counts
// and cost summed over requests. Thinking is the estimated hidden output,
// not in Output; USDThinking prices it, not in USD.
type Usage struct {
	Requests, Input, Output, CacheRead, Write5m, Write1h, Over100k, Unpriced, OutputEstimated, Thinking int64
	USD, USDThinking                                                                                    float64
}

// Add adds o to u, field by field.
func (u *Usage) Add(o Usage) {
	u.Requests += o.Requests
	u.Input += o.Input
	u.Output += o.Output
	u.CacheRead += o.CacheRead
	u.Write5m += o.Write5m
	u.Write1h += o.Write1h
	u.Over100k += o.Over100k
	u.Unpriced += o.Unpriced
	u.OutputEstimated += o.OutputEstimated
	u.Thinking += o.Thinking
	u.USD += o.USD
	u.USDThinking += o.USDThinking
}

// Spend is one priced request's place in time: its first record's
// timestamp and usd + usd_thinking.
type Spend struct {
	At  time.Time
	USD float64
}

// FileFigures is what transcript_usage returns for one transcript, with
// the per-model split and each request's spend.
type FileFigures struct {
	Total   Usage
	ByModel map[string]Usage // keyed by the record's model, "?" when it has none
	Spend   []Spend          // one per request that has a parseable timestamp, in message order
	Ratio   float64          // characters per token used by the thinking estimate
}

// step is thinking_estimate's (context, chars_added, has_thinking).
type step struct {
	context, chars int64
	thinking       bool
}

// Figures prices the file's messages as transcript_usage's second half
// does. The thinking ratio is the whole file's, so a request's estimate can
// change as the file grows. The result is kept and handed out again, maps
// and slices shared, until Update consumes a line or resets, or other
// prices are given: callers must not change it.
func (f *File) Figures(p Prices) FileFigures {
	if f.figures != nil && f.figuresFor == p.id {
		return *f.figures
	}
	out := f.figuresOf(p)
	f.figures, f.figuresFor = &out, p.id
	return out
}

func (f *File) figuresOf(p Prices) FileFigures {
	out := FileFigures{ByModel: map[string]Usage{}}
	requests := make([]Usage, len(f.messages))
	hidden := make([]int64, len(f.messages))
	steps := make([]step, len(f.messages))
	for i, m := range f.messages {
		floor := (m.visible + charsPerToken - 1) / charsPerToken
		logged := m.usage["output_tokens"].count()
		estimated := floor > logged
		output := logged
		if estimated {
			output = floor
		}
		r := requestUsage(p, m, output)
		if estimated {
			r.OutputEstimated = 1
		}
		requests[i] = r
		hidden[i] = max(0, logged-floor)
		steps[i] = step{r.Input + r.CacheRead + r.Write5m + r.Write1h, m.visible + m.results, m.thinking}
	}
	estimates, ratio := thinkingEstimate(steps)
	out.Ratio = ratio
	for i, m := range f.messages {
		r := requests[i]
		r.Thinking = max(0, estimates[i]-hidden[i]) // the logged count above the visible floor is already in output
		if prices, ok := p.tierPrices(m.model, r.Over100k != 0); ok {
			r.USDThinking = float64(float64(r.Thinking)*prices[4]) / 1e6 * p.geoFactor(m.us)
		}
		out.Total.Add(r)
		byModel := out.ByModel[m.model]
		byModel.Add(r)
		out.ByModel[m.model] = byModel
		if !m.at.IsZero() {
			out.Spend = append(out.Spend, Spend{At: m.at, USD: r.USD + r.USDThinking})
		}
	}
	return out
}

// requestUsage is request_usage, with output the count transcript_usage
// set (the logged value raised to the visible floor).
func requestUsage(p Prices, m *message, output int64) Usage {
	u := Usage{
		Requests:  1,
		Input:     m.usage["input_tokens"].count(),
		Output:    output,
		CacheRead: m.usage["cache_read_input_tokens"].count(),
	}
	if m.creation != nil {
		u.Write5m, u.Write1h = m.creation[0], m.creation[1]
	} else {
		u.Write5m = m.usage["cache_creation_input_tokens"].count()
	}
	long := p.isLongPrompt(m.model, u.Input+u.CacheRead+u.Write5m+u.Write1h)
	pr, ok := p.tierPrices(m.model, long)
	if !ok {
		u.Unpriced = 1
		return u
	}
	if long {
		u.Over100k = 1
	}
	// Python's left-to-right order; each conversion rounds, so no step fuses.
	usd := float64(float64(u.Input) * pr[0])
	usd = usd + float64(float64(u.Write5m)*pr[1])
	usd = usd + float64(float64(u.Write1h)*pr[2])
	usd = usd + float64(float64(u.CacheRead)*pr[3])
	usd = usd + float64(float64(u.Output)*pr[4])
	u.USD = float64(usd/1e6) * p.geoFactor(m.us)
	return u
}

// thinkingEstimate is thinking_estimate: each request's estimated hidden
// output tokens and the characters-per-token ratio used.
func thinkingEstimate(steps []step) ([]int64, float64) {
	estimates := make([]int64, len(steps))
	if len(steps) < 2 {
		return estimates, defaultCharsPerToken
	}
	growth := make([]int64, len(steps)-1)
	var sampled int
	var chars, grown int64
	for i := range growth {
		growth[i] = steps[i+1].context - steps[i].context
		if growth[i] > 0 && !steps[i].thinking {
			sampled++
			chars += steps[i].chars
			grown += growth[i]
		}
	}
	ratio := defaultCharsPerToken
	if sampled >= minRatioSteps {
		if measured := float64(chars) / float64(grown); minCharsPerToken <= measured && measured <= maxCharsPerToken {
			ratio = measured
		}
	}
	for i, g := range growth {
		if steps[i].thinking {
			explained := float64(steps[i].chars) / ratio
			estimates[i] = max(0, int64(math.RoundToEven(float64(g)-explained)))
		}
	}
	return estimates, ratio
}

// SessionUsage is a session's usage block: its transcripts' figures summed,
// and its share of its account's plan windows.
type SessionUsage struct {
	Account          string
	USD, USDThinking float64
	Unpriced         []string // sorted; never nil
	Tokens           Tokens
	ByModel          []ModelUsage // most expensive first (usd + usd_thinking), unpriced last, ties by name
	Plan             *Plan        // nil: the account has no samples, or its latest sample is not Available
	At               time.Time
}

// Tokens are a usage block's token counts; CacheWrite is both cache
// lifetimes, and Thinking the estimate.
type Tokens struct{ Input, Output, CacheRead, CacheWrite, Thinking int64 }

// ModelUsage is one model's part of a session's usage.
type ModelUsage struct {
	Model            string
	USD, USDThinking *float64 // nil for an unpriced model
	Tokens           Tokens
}

// Plan is a session's estimated share, in percentage points, of each plan
// window; nil for a window no sample has.
type Plan struct{ FiveHour, SevenDay *float64 }

func tokensOf(u Usage) Tokens {
	return Tokens{Input: u.Input, Output: u.Output, CacheRead: u.CacheRead, CacheWrite: u.Write5m + u.Write1h, Thinking: u.Thinking}
}

// Summarize sums files' figures (in the order given) into a SessionUsage
// without Plan and At, and returns the files' spend merged and sorted by
// time.
func Summarize(account string, files []FileFigures) (SessionUsage, []Spend) {
	var total Usage
	byModel := map[string]Usage{}
	var names []string
	var spend []Spend
	for _, ff := range files {
		total.Add(ff.Total)
		models := make([]string, 0, len(ff.ByModel))
		for name := range ff.ByModel {
			models = append(models, name)
		}
		sort.Strings(models)
		for _, name := range models {
			u, seen := byModel[name]
			if !seen {
				names = append(names, name)
			}
			u.Add(ff.ByModel[name])
			byModel[name] = u
		}
		spend = append(spend, ff.Spend...)
	}
	sort.SliceStable(spend, func(i, j int) bool { return spend[i].At.Before(spend[j].At) })

	s := SessionUsage{
		Account:     account,
		USD:         total.USD,
		USDThinking: total.USDThinking,
		Unpriced:    []string{},
		Tokens:      tokensOf(total),
		ByModel:     make([]ModelUsage, 0, len(names)),
	}
	for _, name := range names {
		u := byModel[name]
		mu := ModelUsage{Model: name, Tokens: tokensOf(u)}
		if u.Unpriced > 0 {
			s.Unpriced = append(s.Unpriced, name)
		} else {
			usd, thinking := u.USD, u.USDThinking
			mu.USD, mu.USDThinking = &usd, &thinking
		}
		s.ByModel = append(s.ByModel, mu)
	}
	sort.Strings(s.Unpriced)
	sort.Slice(s.ByModel, func(i, j int) bool {
		a, b := s.ByModel[i], s.ByModel[j]
		if (a.USD == nil) != (b.USD == nil) {
			return a.USD != nil
		}
		if a.USD != nil {
			if ca, cb := *a.USD+*a.USDThinking, *b.USD+*b.USDThinking; ca != cb {
				return ca > cb
			}
		}
		return a.Model < b.Model
	})
	return s, spend
}
