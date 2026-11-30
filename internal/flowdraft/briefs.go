package flowdraft

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/aidan-bailey/loom/internal/flowcore"
)

// briefHead opens every drafter's brief: the plan's path (its names contract
// sits above its `## Stories`), the spec's, the drafts directory and the
// file of the drafter's profile block, which the agent reads itself.
func briefHead(st *State, profile string) string {
	return fmt.Sprintf("The plan is %s, a skeleton whose names contract sits above its `## Stories`. The spec is %s. The drafts directory D is %s. The drafter's profile block is the file %s: read it in full before anything else; it is part of this brief.\n", st.Plan, st.Spec, st.Drafts, profile)
}

// questionBrief is a drafter's brief for the question round: only the
// questions file, then a report.
func questionBrief(st *State, s *Story, profile string) string {
	return briefHead(st, profile) + fmt.Sprintf("\nYour story: Story %s (%s), whose draft goes to %s.\nQuestion round: write only %s, then report.\n",
		s.ID, s.Title, filepath.Join(st.Drafts, draftFile(s.ID)), filepath.Join(st.Drafts, questionsFile(s.ID)))
}

// draftBrief is the brief of a drafter that drafts a story from a settled
// contract with no question round: a split's second half, or a story whose
// form the owner kept full.
func draftBrief(st *State, s *Story, profile string) string {
	var b strings.Builder
	b.WriteString(briefHead(st, profile))
	fmt.Fprintf(&b, "\nYour story: Story %s (%s), whose draft goes to %s. The contract is settled: read `## Names contract` and your entry, and draft the story. There is no question round.\n",
		s.ID, s.Title, filepath.Join(st.Drafts, draftFile(s.ID)))
	if len(s.After) > 0 {
		b.WriteString(afterNote(st, s))
	}
	return b.String()
}

// resumeBrief is the text that resumes a question-round drafter once the
// contract is settled. The diff of what the settlement changed is the file
// settled.diff, named by its path and never pasted in (changed says it has
// lines); a story with a **Drafts after:** line is told where to read the
// drafts it uses.
func resumeBrief(st *State, s *Story, changed bool) string {
	var b strings.Builder
	b.WriteString("The contract is settled. Re-read `## Names contract` and your entries, and draft.")
	if changed {
		fmt.Fprintf(&b, " The lines the settlement changed are the unified diff in %s: read it.", filepath.Join(st.Drafts, settledDiffFile))
	} else {
		b.WriteString(" The settlement changed no line of the skeleton.")
	}
	fmt.Fprintf(&b, " If %s already holds a draft, finish it against the settled contract without redoing what is there.\n", filepath.Join(st.Drafts, draftFile(s.ID)))
	if len(s.After) > 0 {
		b.WriteString(afterNote(st, s))
	}
	return b.String()
}

// afterNote tells a story's drafter that the stories on its **Drafts
// after:** line are drafted, and where.
func afterNote(st *State, s *Story) string {
	paths := make([]string, len(s.After))
	for i, id := range s.After {
		paths[i] = filepath.Join(st.Drafts, draftFile(id))
	}
	return fmt.Sprintf("The stories on your **Drafts after:** line (%s) are drafted: read what you use from them in their drafts (%s).\n", strings.Join(s.After, ", "), strings.Join(paths, ", "))
}

// reviewBrief is the skeleton reviewer's brief: the plan, the spec, the
// commit the draft starts from and the profile block's file.
func reviewBrief(st *State, profile string) string {
	return fmt.Sprintf("Review the design of the plan %s, a skeleton the design session committed beside its spec. The spec is %s. REV is %s, the commit the draft starts from. The drafter's profile block is the file %s. Report as your definition says, ending with the COVERAGE line.\n", st.Plan, st.Spec, st.Base, profile)
}

// managerBrief is the manager's brief for question q of the draft (the
// judge's Brief once st is bound): the answers the spec holds since its
// prefix, the question with the form its answer takes, the notes of q's
// kind, and how to report. The plan is the skeleton. earlier is the failure
// a second attempt is told of, or "".
func managerBrief(st *State, q flowcore.Question, answers string, earlier string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Judge one question of the draft %s, as the manager. The spec is in your system prompt, as it stood at the draft's base commit; the answers recorded since are below. The plan is %s: a skeleton, and the one file you may edit, above its `## Stories` marker line only (the names contract and the story entries). You never commit, and you never edit a story's draft in %s.\n\n", st.ID, st.Plan, st.Drafts)
	b.WriteString("## Answers so far\n\n")
	if a := strings.TrimSpace(answers); a != "" {
		b.WriteString(a + "\n")
	} else {
		b.WriteString("None yet.\n")
	}
	b.WriteString("\n## The question\n\n")
	fmt.Fprintf(&b, "Kind: %s\n", q.Kind)
	if q.Story != "" {
		fmt.Fprintf(&b, "Story: %s\n", q.Story)
	}
	fmt.Fprintf(&b, "Question key: %s\n", q.Key)
	if len(q.Paths) > 0 {
		b.WriteString("Paths it names, which you may read:\n")
		for _, p := range q.Paths {
			fmt.Fprintf(&b, "- %s\n", p)
		}
	}
	takes := flowcore.DraftTakes(q.Kind) // the draft's words, never run-only accept
	if q.Kind == flowcore.KindNeedsContext {
		takes = "an answer" // a drafter's gap: the manager answers it in words, and continue and stop are the owner's
	}
	fmt.Fprintf(&b, "Its answer takes: %s.\n\n%s\n", takes, q.Text)
	if n := roundOf(q.Key); n > 1 {
		fmt.Fprintf(&b, "\nThis is round %d of the question: the owner's answer to the round before is in the answers above. Apply it to the skeleton and answer with `ANSWER:`.\n", n)
	}
	if note := kindNote(q); note != "" {
		b.WriteString("\n" + note)
	}
	b.WriteString("\n## Your report\n\nAnswer in the form the question takes with `ANSWER: <the decision>`, and add `AMEND: <the text that records it in the spec>` when the spec should keep it; or hand the question to the owner with `OWNER: <the question, as the owner should read it>`, `READING: <what the spec says on it>` and `RECOMMEND: <the answer you would give>`. Never answer `stop` or `continue`: those are the owner's. Each value is one line. End with `STATUS: DONE`.\n")
	if e := strings.TrimSpace(earlier); e != "" {
		fmt.Fprintf(&b, "\n## Your last attempt failed\n\n%s\n\nFix it, or hand the question to the owner.\n", e)
	}
	return b.String()
}

// kindNote is what the manager is told about q's kind: the lines its report
// adds, and what the engine checks.
func kindNote(q flowcore.Question) string {
	switch q.Kind {
	case flowcore.KindSettle:
		return "This is the settlement after the question round; the questions files and `findings/skeleton.md` are named above by path. Settle every finding of `findings/skeleton.md`: edit the names contract or the entry, and report `SETTLED: <finding id>: <what changed>`, or report `CLOSE: <finding id>: <why it is wrong>` for a finding you judge wrong. Every id needs one of the two lines, and the engine sends a report that leaves one out back once. Write each decision of the questions files into the names contract, choosing where a user's proposal and a definer's differ, and amend the entries. Accept a proposed split by replacing the entry with its two halves (ids `<id>` and `<id>b`) and moving each contract owner (`Story <id>`) to the half that defines the name, and report `SPLIT: <story id>: <half id>, <half id>`; reject one by saying why in `AMEND:`. A split is the only change you make to the story list. A gap in the spec, and a story count over the profile's budget, go to the owner with `OWNER:`: the owner gives a `**Size:**` reason or stops the draft.\n"
	case flowcore.KindNeedsContext:
		return "A drafter reports a gap in the names contract. Amend the names contract (in the skeleton, above `## Stories`) and answer the drafter's question. When the amendment changes a name, or what a named thing does, that another story's draft uses, add a `FIX: <story id>: <what changed for it>` line for each such story; an amended entry needs none, since the join writes the entries.\n"
	case flowcore.KindPlanCheck:
		return "A check failed on the skeleton, or a drafter reports an entry line that cannot hold. Amend the entry or the names contract so that it holds, and answer with what you changed. Add `FIX: <story id>: <what changed for it>` lines as for a gap in the contract.\n"
	case flowcore.KindTriage:
		return "Write each cross-story decision into the names contract, and name there each text a later story quotes. Report `CLOSE: <finding id>: <why it is wrong>` for each finding that is wrong. When fixers left findings unapplied, settle each with `CLOSE: <finding id>: <why it is wrong>` or `WAVE: <finding id>: <story id>[, <story id>]`, the stories whose fix waits for the wave.\n"
	case flowcore.KindForm:
		if roundOf(q.Key) == 1 {
			return "A story's Form is the owner's to choose, so a `form` question's first round is always the owner's: report `OWNER:` with your reading and your recommendation, never `ANSWER:`.\n"
		}
		return "The owner's answer is in the answers above: `full` makes the story full; any other text is the reason to write into the entry's **Form** line. Edit the entry and answer.\n"
	}
	return ""
}

// roundOf is the round a draft question's key names: the number after its
// last colon, 1 when it has none.
func roundOf(key string) int {
	if i := strings.LastIndex(key, ":"); i >= 0 {
		if n, err := strconv.Atoi(key[i+1:]); err == nil && n > 0 {
			return n
		}
	}
	return 1
}

// premiseBrief is a premise-check's brief: the flags of one group, the plan
// they are on and the commit they are checked against.
func premiseBrief(st *State, g flowcore.PremiseGroup) string {
	return fmt.Sprintf("Settle these flags of loom flow premises on the plan %s, against the base commit %s:\n\n%s", st.Plan, st.Base, g.Text)
}

// reconBrief is the seams recon's brief: the packet, the plan whose names
// contract it checks, the spec, the profile block (which lists the design
// registries) and the questions; the fourth only when the skeleton declares
// pairs. It repeats the lines the engine reads.
func reconBrief(st *State, profile, packet string, pairs []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Check the seams between the stories of the plan %s, a joined plan whose names contract sits above its `## Stories`. The seams packet is %s: every name one story's added code defines and another uses, cited to draft lines, the premises the drafters could not check, and every story's Files line. The spec is %s. The drafter's profile block is the file %s: the design registries are in it.\n\n", st.Plan, packet, st.Spec, profile)
	b.WriteString("Answer these questions:\n")
	b.WriteString("1. Do the contracts between stories match? Every name a story uses from another must be defined there, with the same name, type, signature and visibility.\n")
	b.WriteString("2. Does the behaviour across them match? Where a story's code or test mocks, fakes, documents or asserts another story's behaviour (a status and its envelope, an order of events, what renders when, what a value means), does that story's code do it? Check first each premise the packet's \"Premises the drafters couldn't check\" section lists, against the draft of the story it names, citing both lines for each that fails.\n")
	b.WriteString("3. Which files outside every story's Files line list or count what the plan adds or changes? Start from the design registries.\n")
	if len(pairs) > 0 {
		fmt.Fprintf(&b, "4. The skeleton declares the **Parallel:** pairs %s: does each pair's second story use anything its first creates? The packet's Declared pairs section lists the names; check files, flags and behaviour too.\n", strings.Join(pairs, ", "))
	}
	b.WriteString("\nYou do not re-check quotes of the tree, which a premise check settled, and you do not review a story's code on its own.\n\n")
	b.WriteString("Report one line a defect: `FINDING <Critical|Important> Story <id>[, Story <id>]: <the defect, citing both lines>`, with ` ENTRY` after the last id when the defect is in a story's entry (the lines under its `## Story` heading) and not in its draft; report a file outside every Files line against the story that should edit it; write `FINDING none` when there is nothing to report; and end with one line that starts `COVERAGE`, saying what you read.\n")
	return b.String()
}

// riskBrief is a risk reviewer's brief for story s: the plan and the story's
// lines in it (its heading through its last line, from the join), the spec,
// the commit, the profile block, the story's line of `plan-review --select`
// (why is the text after `Story <id>: `) and its drafter's risk file.
func riskBrief(st *State, profile string, s *Story, jr Joined, why, risk string) string {
	return fmt.Sprintf("Review the riskiest tasks of Story %s (%s) of the plan %s. The story's plan lines are the plan lines %d to %d. The spec is %s. REV is %s, the commit the draft starts from. The drafter's profile block is the file %s. Its line of `loom flow plan-review --select` is: Story %s: %s. Its drafter's risk file is %s (one line a task, `none`, or missing, which `--select` says). Report as your definition says, ending with the COVERAGE line.\n",
		s.ID, s.Title, st.Plan, jr.Entry[0]-2, jr.Start+jr.Lines-1, st.Spec, st.Base, profile, s.ID, why, risk)
}

// fixBrief is the brief of a fix job on story s: its draft, the profile block
// and the findings. When a file holds the findings (inFile: the note after the
// brief names it, each finding there with its id, severity and draft line) the
// brief names no finding text, which every resume and retry would read again;
// otherwise it lists them, each with its id, its severity and the draft line it
// is on when it has one (the engine has turned a plan line into a draft line,
// so the fixer reads no join.json).
func fixBrief(st *State, s *Story, profile string, fs []Finding, inFile bool) string {
	var b strings.Builder
	b.WriteString(briefHead(st, profile))
	fmt.Fprintf(&b, "\nYour story: Story %s (%s), whose draft is %s. This is a fix job: fix the draft in place, edit it and nothing else, and read only what a finding sends you to.", s.ID, s.Title, filepath.Join(st.Drafts, draftFile(s.ID)))
	if inFile {
		b.WriteString(" Its findings are in the file named below, each with its id, its severity and its draft line.\n")
	} else {
		b.WriteString(" Its findings:\n")
		for _, f := range fs {
			fmt.Fprintf(&b, "- %s", f.ID)
			if f.Severity != "" {
				fmt.Fprintf(&b, " [%s]", f.Severity)
			}
			if f.Line > 0 {
				fmt.Fprintf(&b, " (draft line %d)", f.Line)
			}
			fmt.Fprintf(&b, ": %s\n", f.Text)
		}
	}
	b.WriteString("\nA finding states the defect and the result it needs, and a `plan:<n>` in its text is a line of the joined plan: its draft line is given beside it. Fix what your fixes make false in your own draft: grep it for each name whose code or behaviour you changed. Leave unchanged every text the names contract names as quoted by another story. Report each finding you leave unapplied as `UNAPPLIED: <finding id>: <why>`, one line each, then end with `STATUS: DONE`.\n")
	return b.String()
}

// findingsNote is what a fix job's brief says of its findings: the file they
// are in.
func findingsNote(path string) string {
	return fmt.Sprintf("\nThe findings are in the file %s.\n", path)
}

// waveNote is a wave job's note: the findings are the seams re-check's and the
// ones settled for the wave, the wave runs once, and a fix that would change a
// text another story uses is reported as unapplied instead.
func waveNote(path string) string {
	return fmt.Sprintf("\nThis is a wave job: its findings are in the file %s. The wave runs once. A fix that would change a name, a type or a behaviour another story's draft uses is not yours to make: report it as `UNAPPLIED: <finding id>: <why>` instead, and it goes to the owner.\n", path)
}

// ownerNote is the note of a fix job on the owner's decision: the findings
// carry it, and the file holds them.
func ownerNote(path string) string {
	return fmt.Sprintf("\nThe owner decided what to do about these findings, and each carries the owner's decision: apply it. They are in the file %s. Your fix is joined and checked once and is not reviewed again.\n", path)
}

// reconChangedBrief is the brief of the seams re-check's recon when the
// contract did not change: the packet lists the names one story defines and
// another uses where a fix changed the definition or a line that uses it, and
// the recon asks the first two questions of the pairs it lists.
func reconChangedBrief(st *State, profile, packet string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Re-check the seams of the plan %s after the fixes. The changed-names packet is %s: the names one story defines and another uses where a fix since the plan review changed the definition or a line that uses it. The spec is %s. The drafter's profile block is the file %s.\n\n", st.Plan, packet, st.Spec, profile)
	b.WriteString("Answer these questions of the listed pairs only:\n")
	b.WriteString("1. Do the pairs' contracts still match: is every listed name defined where its users expect, with the same name, type, signature and visibility?\n")
	b.WriteString("2. Does the behaviour across them still match: where a story's code or test mocks, fakes, documents or asserts another story's behaviour (a status and its envelope, an order of events, what renders when, what a value means), does that story's code do it?\n")
	b.WriteString("\nReport one line a defect: `FINDING <Critical|Important> Story <id>[, Story <id>]: <the defect, citing both lines>`, with ` ENTRY` after the last id when the defect is in a story's entry and not its draft; write `FINDING none` when there is nothing to report; and end with one line that starts `COVERAGE`, saying what you read.\n")
	return b.String()
}

// recheckBrief is a risk reviewer's brief for the re-check of story s after
// its fixes: the review's brief without its select line (the reviewer reads
// the tasks the diff touches), the diff to run, and the story's earlier
// Critical and Important findings by id, each to be answered FIXED or OPEN.
// When reviewFile (a path) is not empty it holds those findings' texts and the
// brief names it, listing only each id and severity; otherwise the brief lists
// the texts.
func recheckBrief(st *State, profile string, s *Story, jr Joined, risk string, fs []Finding, reviewFile string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Re-check the fixes to Story %s (%s) of the plan %s. The story's plan lines are the plan lines %d to %d of the plan as it stands. The spec is %s. REV is %s, the commit the draft starts from. The drafter's profile block is the file %s. Its drafter's risk file is %s.\n\n",
		s.ID, s.Title, st.Plan, jr.Entry[0]-2, jr.Start+jr.Lines-1, st.Spec, st.Base, profile, risk)
	fmt.Fprintf(&b, "This is a re-check: re-check: `diff -u %s %s`. Its earlier findings that are Critical or Important",
		filepath.Join(st.Drafts, reviewingDir, draftFile(s.ID)), filepath.Join(st.Drafts, recheckingDir, draftFile(s.ID)))
	if reviewFile != "" {
		fmt.Fprintf(&b, " are in the file %s, each by its id:\n", reviewFile)
		for _, f := range fs {
			fmt.Fprintf(&b, "- %s [%s]\n", f.ID, f.Severity)
		}
	} else {
		b.WriteString(":\n")
		for _, f := range fs {
			fmt.Fprintf(&b, "- %s [%s]: %s\n", f.ID, f.Severity, f.Text)
		}
	}
	b.WriteString("\nAnswer each by its id, one line each: `FIXED <id>` or `OPEN <id>: <why>`. Then check the changed spans as your definition says, and report anything new as a `FINDING` line, its plan line one of the plan as it stands; end with the COVERAGE line.\n")
	return b.String()
}
