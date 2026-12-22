package flowcore

import "strings"

// PartialNote is what follows a cost that leaves out usage with no price,
// naming its models: ` (partial: no price for a, b)`, or "" for none. The
// Python cost reports' tools word it the same.
func PartialNote(models []string) string {
	if len(models) == 0 {
		return ""
	}
	return " (partial: no price for " + strings.Join(models, ", ") + ")"
}
