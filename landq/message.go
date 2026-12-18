package landq

import "fmt"

// MergeMessages returns the values of the merge's -m arguments, subject first:
// "[KEY] Merge branch 'b'" (no prefix without a key), then one paragraph of
// trailers, which git interpret-trailers reads as one block. Each value is one
// argument, so no branch name needs quoting.
func MergeMessages(e Entry) []string {
	subject := fmt.Sprintf("Merge branch '%s'", e.Branch)
	if e.Key != "" {
		subject = "[" + e.Key + "] " + subject
	}
	trailers := "Landed-by: loom land queue"
	if e.PullRequest != "" {
		trailers += "\nPull-request: " + e.PullRequest
	}
	return []string{subject, trailers}
}
