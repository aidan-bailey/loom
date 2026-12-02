package flowpipe

import (
	"fmt"
	"time"

	"github.com/aidan-bailey/loom/internal/flowcore"
)

// Move applies the engine-driven moves to r from the engine states that name
// the pipeline, one at a time until none applies, and reports whether r
// changed. It changes only r, never the disk.
//
//	submitted + a draft state            -> drafting (Draft, Approved when empty)
//	drafting  + draft done               -> drafted  (DraftedAt)
//	drafting  + draft stopped/cancelled  -> ended    (EndedAt, Outcome "draft <status>")
//	drafted   + a run state              -> running  (Run, Started)
//	running   + run ended                -> ended    (EndedAt, Outcome "run <status>")
//
// A running or parked engine moves nothing, and every move clears Failure. A
// record that is not Live, or is Newer, is unchanged. A drafting record with a
// nil draft, and a running one with a nil run, is ErrEngineGone, returned after
// any earlier move of the call has been applied.
func Move(r *Record, draft *Seen, run *Seen, now time.Time) (bool, error) {
	if !r.Live() || r.Newer() {
		return false, nil
	}
	stamp := now.UTC().Format(time.RFC3339)
	changed := false
	for {
		switch r.State {
		case StateSubmitted:
			if draft == nil {
				return changed, nil
			}
			r.State = StateDrafting
			r.Draft = draft.ID
			if r.Approved == "" {
				r.Approved = stamp
			}
		case StateDrafting:
			if draft == nil {
				return changed, fmt.Errorf("pipeline %s: %w", r.ID, ErrEngineGone)
			}
			switch draft.Status {
			case flowcore.Done:
				r.State = StateDrafted
				r.DraftedAt = stamp
			case flowcore.Stopped, flowcore.Cancelled:
				r.State = StateEnded
				r.EndedAt = stamp
				r.Outcome = "draft " + draft.Status
			default:
				return changed, nil
			}
		case StateDrafted:
			if run == nil {
				return changed, nil
			}
			r.State = StateRunning
			r.Run = run.ID
			r.Started = stamp
		case StateRunning:
			if run == nil {
				return changed, fmt.Errorf("pipeline %s: %w", r.ID, ErrEngineGone)
			}
			if !flowcore.Ended(run.Status) {
				return changed, nil
			}
			r.State = StateEnded
			r.EndedAt = stamp
			r.Outcome = "run " + run.Status
		default:
			return changed, nil
		}
		r.Failure = ""
		changed = true
	}
}
