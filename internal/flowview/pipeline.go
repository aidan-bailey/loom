package flowview

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/aidan-bailey/loom/internal/flowdraft"
	"github.com/aidan-bailey/loom/internal/flowpipe"
)

// StateDir is top's flow state dir exactly as Find resolves it: the profile's
// paths.state made absolute against top, else <git-dir>/flow. It makes no
// directory and runs only git rev-parse; an error when the profile can't be
// read or git can't answer, never a guessed dir.
func StateDir(top string) (string, error) {
	state, _, err := profilePaths(top)
	if err != nil {
		return "", err
	}
	return stateDir(top, state)
}

// pipeRec is one readable pipeline record of the state dir, with its file's
// modification time (zero when the file was gone by the stat).
type pipeRec struct {
	path string
	rec  *flowpipe.Record
	mod  time.Time
}

// pipeBad is one record file that failed to load, with its modification time.
type pipeBad struct {
	file flowpipe.File
	mod  time.Time
}

// readPipelines reads state's pipeline records: the readable ones by the plan
// each names (made from top's), and the files that failed to load. A failed
// read of the directory is the error.
func readPipelines(top, state string) (map[string][]pipeRec, []pipeBad, error) {
	files, err := flowpipe.List(state)
	if err != nil {
		return nil, nil, err
	}
	byPlan := map[string][]pipeRec{}
	var bad []pipeBad
	for _, f := range files {
		// A file gone since List (a send-back removes one) has no mtime and is no error.
		var mod time.Time
		if info, err := os.Stat(f.Path); err == nil {
			mod = info.ModTime()
		}
		if f.Err != nil {
			bad = append(bad, pipeBad{file: f, mod: mod})
			continue
		}
		plan := cleanRel(top, f.Rec.Plan)
		byPlan[plan] = append(byPlan[plan], pipeRec{path: f.Path, rec: f.Rec, mod: mod})
	}
	return byPlan, bad, nil
}

// pickRecord is the record a plan's flow keeps: a live one before any other,
// then the greater Submitted, then the later file name. recs is not empty.
func pickRecord(recs []pipeRec) pipeRec {
	best := recs[0]
	for _, r := range recs[1:] {
		switch {
		case r.rec.Live() != best.rec.Live():
			if r.rec.Live() {
				best = r
			}
		case r.rec.Submitted != best.rec.Submitted:
			if r.rec.Submitted > best.rec.Submitted {
				best = r
			}
		case r.path > best.path:
			best = r
		}
	}
	return best
}

// unreadablePipeline is the summary of a record file that failed to load: its
// path from top (the path itself when the state dir is outside the tree, as a
// torn state's is), a title naming the file, the file and why it can't be
// read, and when it was last written; nothing else is derived from it.
func unreadablePipeline(top string, file flowpipe.File, mod time.Time) Summary {
	return Summary{
		Plan:         rel(top, file.Path),
		Title:        "pipeline " + strings.TrimSuffix(filepath.Base(file.Path), ".json"),
		Updated:      mod,
		PipelinePath: file.Path,
		PipelineErr:  file.Err.Error(),
	}
}

// pipelineFields fills s's record fields from f's chosen record and the engine
// states of f that name it. EnginePipeline is the caller's: it comes from the
// engine the summary shows.
func (f *flow) pipelineFields(s *Summary) {
	if f.rec == nil {
		return
	}
	rec := *f.rec
	rec.Stories = slices.Clone(rec.Stories)
	s.Pipeline, s.PipelinePath = &rec, f.recPath
	for _, d := range f.drafts {
		if d.st != nil && d.st.Pipeline == rec.ID {
			s.PipelineDraft = &flowpipe.Seen{ID: d.st.ID, Status: d.st.Status}
			break
		}
	}
	for _, r := range f.runs {
		if r.st != nil && r.st.Pipeline == rec.ID {
			s.PipelineRun = &flowpipe.Seen{ID: r.st.ID, Status: r.st.Status}
			break
		}
	}
	moved := rec
	if _, err := flowpipe.Move(&moved, s.PipelineDraft, s.PipelineRun, time.Time{}); err != nil {
		s.PipelineErr = err.Error()
	}
	if s.PipelineErr == "" && !rec.Newer() {
		var shown *draftFile
		if s.PipelineDraft != nil {
			for i := range f.drafts {
				if f.drafts[i].st != nil && f.drafts[i].st.ID == s.PipelineDraft.ID {
					shown = &f.drafts[i]
					break
				}
			}
		}
		s.GateText = gateText(&rec, shown)
	}
}

// gateText is the body of rec's gate card as plain lines, "" for a state that
// shows none. A submitted record shows its budget, stories and estimate; a
// drafted one the draft's own summary, or a line saying the draft's state
// can't be read. draft is the draft state the record's PipelineDraft names,
// nil for none.
func gateText(rec *flowpipe.Record, draft *draftFile) string {
	switch rec.State {
	case flowpipe.StateSubmitted:
		lines := []string{"Budget: " + rec.Budget}
		if len(rec.Stories) == 0 {
			lines = append(lines, "Stories: none")
		} else {
			lines = append(lines, "Stories:")
			for _, e := range rec.Stories {
				form := e.Form
				if form == "" {
					form = "full"
				}
				lines = append(lines, "Story "+e.ID+"  "+e.Title+"  "+e.Tier+"  "+form)
			}
		}
		if est := strings.TrimSuffix(rec.Estimate, "\n"); est != "" {
			lines = append(lines, "Estimate:", est)
		}
		return strings.Join(lines, "\n")
	case flowpipe.StateDrafted:
		if draft != nil && draft.st != nil {
			return strings.TrimRight(flowdraft.SummaryText(draft.st), "\n")
		}
		text := "The draft's state can't be read"
		if rec.Draft != "" {
			text += " (" + rec.Draft + ")"
		}
		return text + "."
	}
	return ""
}
