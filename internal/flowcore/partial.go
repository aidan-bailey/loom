package flowcore

import "strings"

// What PartialNote writes around the models' names, and between them.
const (
	partialOpen  = " (partial: no price for "
	partialSep   = ", "
	partialClose = ")"
)

// PartialNote is what follows a cost that leaves out usage with no price,
// naming its models: ` (partial: no price for a, b)`, or "" for none.
// partial_mark in flow/lib/agent_costs.py words the Python cost reports' note
// the same: change both.
func PartialNote(models []string) string {
	if len(models) == 0 {
		return ""
	}
	return partialOpen + strings.Join(models, partialSep) + partialClose
}

// PartialModels is the models the note s starts with names, nil when s starts
// with none: what follows a cost, read back.
func PartialModels(s string) []string {
	rest, ok := strings.CutPrefix(s, partialOpen)
	if !ok {
		return nil
	}
	names, _, ok := strings.Cut(rest, partialClose)
	if !ok {
		return nil
	}
	return strings.Split(names, partialSep)
}
