// The flow board (a chunk of its own): a port of the classic board over useFlow. It draws the
// gone, empty, loading and error states, the picker, the run's header lines and, for a held
// board, the boxes the next tasks add. A value this build does not know draws its raw text.
import { useId, useState, type ReactElement } from "react";

import type {
  Flow,
  FlowCosts,
  FlowOption,
  FlowPipelineState,
  FlowQuestionKind,
  FlowStage,
  FlowStory,
  FlowTurn,
  Session,
} from "@/api/gen";
import { flowKey, useFlow } from "@/api/reads";
import { CommandButton } from "@/app/CommandButton";
import type { PanelProps } from "@/app/panels";
import { hrefFor } from "@/app/routes";
import type { FlowAnswerArgs, FlowDiscussArgs, FlowResumeArgs } from "@/commands/flow";
import { Textarea } from "@/components/ui/textarea";
import { utf8Length } from "@/lib/utf8";
import { elapsed } from "@/session/jobs";
import { NoSession } from "@/session/NoSession";
import { useSession } from "@/store/fleet";

import { Bars, planOf, usd, useClock } from "./parts";

const STAGES = ["design", "spec", "draft", "run", "record"] as const;

// Each stage state's whole class string; a state this build does not know takes NEUTRAL_STAGE
// and draws its raw text.
const STAGE_TONE: Record<string, string> = {
  done: "text-working",
  now: "bg-secondary text-foreground",
  todo: "text-faint",
  unreadable: "text-error",
};
const NEUTRAL_STAGE = "text-muted-foreground";

// KINDS are the cells a row draws, by its id: the premise row, the final row, a story.
const KINDS: Record<"story" | "P" | "F", string[]> = {
  story: ["dev", "gates", "review", "fix", "docs"],
  P: ["premise"],
  F: ["gates", "review", "fix"],
};
const LABEL: Record<string, string> = {
  dev: "dev",
  gates: "gate",
  review: "rev",
  fix: "fix",
  docs: "doc",
  premise: "prem",
};

const CELL_TONE: Record<string, string> = {
  running: "bg-secondary text-foreground",
  passed: "bg-diff-add text-working",
  failed: "bg-diff-del text-error",
  asks: "bg-attention/15 text-attention",
  skipped: "text-faint",
  todo: "bg-secondary text-faint",
};
const NEUTRAL_CELL = "bg-secondary text-muted-foreground";

// ROLE_CLASS sorts an agent role into the class the cost bar draws; a role it does not list is
// other. ROLE_ORDER is the order the bar and its legend draw the classes in.
type RoleClass = "dev" | "review" | "docs" | "manager" | "other";
const ROLE_CLASS: Record<string, RoleClass> = {
  "junior-dev": "dev",
  "intermediate-dev": "dev",
  "senior-dev": "dev",
  "code-quality-reviewer": "review",
  "story-reviewer": "review",
  "spec-reviewer": "review",
  "doc-writer": "docs",
  "premise-check": "other",
  manager: "manager",
};
const ROLE_ORDER: RoleClass[] = ["dev", "review", "docs", "manager", "other"];
const ROLE_BAR: Record<RoleClass, string> = {
  dev: "bg-turn",
  review: "bg-working",
  docs: "bg-docs",
  manager: "bg-workspace",
  other: "bg-muted-foreground",
};
const ROLE_TEXT: Record<RoleClass, string> = {
  dev: "text-turn",
  review: "text-working",
  docs: "text-docs",
  manager: "text-workspace",
  other: "text-muted-foreground",
};

const BOX = "rounded-xl border border-border bg-card p-3";
const LEGEND = "text-[11px] tracking-wide text-muted-foreground uppercase";

// Strip is the five stages, each with its document when it has one.
function Strip({ flow, id, plan }: { flow: Flow; id: string; plan: string }): ReactElement {
  return (
    <nav aria-label="Stages" className="flex gap-0.5">
      {STAGES.map((name) => {
        const stage: FlowStage = (flow.stages ?? []).find((s) => s.name === name) ?? {
          name,
          state: "todo",
          detail: "",
          doc: "",
        };
        const known = STAGE_TONE[stage.state];
        let word: string = name;
        // A draft has no count of its own; a board from an older daemon has no kind.
        if (name === "run" && flow.summary.run !== "" && flow.summary.kind !== "draft") {
          word = `run ${flow.summary.done}/${flow.summary.total}`;
        }
        if (stage.state === "done") word += " ✓";
        if (known === undefined) word += ` (${stage.state})`;
        const className = `flex min-h-[44px] min-w-0 flex-1 items-center justify-center px-1 text-center text-[11px] ${known ?? NEUTRAL_STAGE}`;
        const text = <span className="truncate">{word}</span>;
        return stage.doc !== "" ? (
          <a
            key={name}
            href={hrefFor("flowDoc", { id, doc: stage.doc }, { plan })}
            title={stage.detail}
            className={className}
          >
            {text}
          </a>
        ) : (
          <span key={name} title={stage.detail} className={className}>
            {text}
          </span>
        );
      })}
    </nav>
  );
}

// ENGINE_LOST is the kind of the card for a run whose engine is lost: its one word resumes the
// run (flow.resume), where every other card's words answer its question (flow.answer).
const ENGINE_LOST = "engine-lost";

// Labelled is a card's line with its label, drawn only when it has text.
function Labelled({ label, text }: { label: string; text: string }): ReactElement | null {
  if (text === "") return null;
  return (
    <div className="mt-2">
      <p className={LEGEND}>{label}</p>
      <p className="break-words whitespace-pre-wrap">{text}</p>
    </div>
  );
}

// Reply is the card's text field with Ask (a message to the manager, flow.discuss, when the card
// offers a discussion) and Answer with this (the text as the answer, flow.answer, when the answer
// is free). It is keyed by the card's key where it is drawn, so a new question starts with an empty
// field; the text goes once a command took it, and stays after a refusal. Ask is off while the
// manager still replies, as the daemon would refuse.
function Reply({
  session,
  run,
  qkey,
  free,
  discuss,
  replying,
  note = false,
}: {
  session: number;
  run: string;
  qkey: string;
  free: boolean;
  discuss: boolean;
  replying: boolean;
  // note makes the field the first gate's send-back note rather than an answer.
  note?: boolean;
}) {
  const [text, setText] = useState("");
  const id = useId();
  const typed = text.trim();
  const bytes = utf8Length(typed);
  const label = note
    ? "Your note for the session"
    : discuss
      ? free
        ? "Ask the manager, or answer"
        : "Ask the manager"
      : "Your answer";
  return (
    <div className="mt-3 flex flex-col gap-2">
      <label htmlFor={id} className={LEGEND}>
        {label}
      </label>
      <Textarea id={id} value={text} onChange={(e) => setText(e.target.value)} />
      <div className="flex flex-wrap gap-2">
        {discuss ? (
          <CommandButton
            id="flow.discuss"
            args={{ session, run, key: qkey, text: typed } satisfies FlowDiscussArgs}
            label="Ask"
            variant="secondary"
            disabled={typed === "" || bytes > FLOW_DISCUSS_BYTES || replying}
            onRan={() => setText("")}
          />
        ) : null}
        {free ? (
          <CommandButton
            id="flow.answer"
            args={{ session, run, key: qkey, answer: typed } satisfies FlowAnswerArgs}
            label={note ? "Send back" : "Answer with this"}
            variant="secondary"
            disabled={typed === "" || bytes > FLOW_ANSWER_BYTES}
            onRan={() => setText("")}
          />
        ) : null}
      </div>
    </div>
  );
}

// FLOW_ANSWER_BYTES is the longest answer the daemon takes for a flow's question (48 KiB, what
// `loom flow run answer` reads), under the 64 KiB of a reply.
const FLOW_ANSWER_BYTES = 48 * 1024;

// FLOW_DISCUSS_BYTES is the longest message to the manager the daemon takes (4 KiB, what `loom
// flow run discuss` reads).
const FLOW_DISCUSS_BYTES = 4 * 1024;

// The pipeline's cards: the legend of each kind. Their body is the gate's own lines, with no
// manager's ask, so it is drawn preformatted; the first gate's field takes the send-back note.
const PIPELINE_LEGEND: Partial<Record<FlowQuestionKind, string>> = {
  "gate-draft": "gate · the skeleton",
  "gate-run": "gate · the draft",
  "pipeline-ended": "pipeline · ended",
  "pipeline-unreadable": "pipeline · record unreadable",
};
const GATE_DRAFT = "gate-draft";

// Options draws options as answer buttons, each with its note under it and the recommended one
// marked; label names the group.
function Options({
  label,
  options,
  session,
  run,
  qkey,
}: {
  label: string;
  options: FlowOption[];
  session: number;
  run: string;
  qkey: string;
}): ReactElement | null {
  if (options.length === 0) return null;
  return (
    <ul role="group" aria-label={label} className="mt-2 flex flex-col gap-2">
      {options.map((option) => (
        <li key={option.answer} className="flex flex-col items-start gap-1">
          <CommandButton
            id="flow.answer"
            args={{ session, run, key: qkey, answer: option.answer } satisfies FlowAnswerArgs}
            label={option.answer}
            variant="secondary"
          />
          {option.recommended ? <span className={LEGEND}>the manager's pick</span> : null}
          {option.note !== "" ? (
            <span className="break-words whitespace-pre-wrap text-muted-foreground">
              {option.note}
            </span>
          ) : null}
        </li>
      ))}
    </ul>
  );
}

// Thread is the card's discussion with the manager: each owner message, then each reply with its
// options, "replying…" while its turn runs, or why it failed. earlier counts the older entries the
// card leaves out (a view carries only the newest).
function Thread({
  turns,
  earlier,
  session,
  run,
  qkey,
}: {
  turns: FlowTurn[];
  earlier: number;
  session: number;
  run: string;
  qkey: string;
}): ReactElement | null {
  if (turns.length === 0) return null;
  return (
    <ol aria-label="discussion" className="mt-3 flex flex-col gap-2">
      {earlier > 0 ? <li className={LEGEND}>{`${earlier} earlier entries not shown`}</li> : null}
      {turns.map((turn, i) => (
        <li key={i} className={turn.owner ? "self-end text-right" : ""}>
          <p className={LEGEND}>{turn.owner ? "you" : "manager"}</p>
          {turn.replying ? <p className="text-muted-foreground">replying…</p> : null}
          {turn.failed !== "" ? (
            <p className="text-muted-foreground">no reply: {turn.failed}</p>
          ) : null}
          {turn.text !== "" ? <p className="break-words whitespace-pre-wrap">{turn.text}</p> : null}
          <Options
            label={`reply ${i + 1} options`}
            options={turn.options ?? []}
            session={session}
            run={run}
            qkey={qkey}
          />
        </li>
      ))}
    </ol>
  );
}

// Question is the card of a parked run or a lost engine: its kind and story, the manager's context,
// its ask (else the question), the reading and the recommendation, the paths, the manager's options
// as buttons, a button per word with what it does, the discussion so far and, when the answer is
// free or the card offers a discussion, a text field.
function Question({ flow, id }: { flow: Flow; id: string }): ReactElement | null {
  const question = flow.question;
  if (question === null) return null;
  const session = Number(id);
  const run = question.run;
  const lost = question.kind === ENGINE_LOST;
  const words = question.words ?? [];
  const paths = question.paths ?? [];
  const meanings = question.meanings ?? {};
  const options = lost ? [] : (question.options ?? []);
  // An option the manager picked carries its own mark, so the recommendation is not said twice.
  const picked = options.some((option) => option.recommended);
  const pipelineLegend = PIPELINE_LEGEND[question.kind];
  const legend = lost
    ? "parked · engine lost"
    : (pipelineLegend ??
      `parked · ${question.kind}${question.story !== "" ? ` · story ${question.story}` : ""}`);
  return (
    <div className={`${BOX} border-attention/40`}>
      <p className={LEGEND}>{legend}</p>
      {pipelineLegend !== undefined ? (
        <pre
          aria-label="card body"
          className="mt-1 font-mono text-xs break-words whitespace-pre-wrap"
        >
          {question.text}
        </pre>
      ) : (
        <>
          <Labelled label="what happened" text={question.context} />
          <p className="mt-1 break-words whitespace-pre-wrap">
            {question.ask !== "" ? question.ask : question.text}
          </p>
          {question.ask !== "" ? <Labelled label="question" text={question.text} /> : null}
          <Labelled label="the spec says" text={question.reading} />
          {picked ? null : <Labelled label="recommended" text={question.recommend} />}
        </>
      )}
      {paths.length > 0 ? (
        <ul aria-label="paths" className="mt-2 text-muted-foreground">
          {paths.map((path) => (
            <li key={path} className="break-words">
              {path}
            </li>
          ))}
        </ul>
      ) : null}
      <Options label="options" options={options} session={session} run={run} qkey={question.key} />
      {words.length > 0 ? (
        <div role="group" aria-label="answers" className="mt-3 flex flex-col gap-2">
          {words.map((word) => (
            <div key={word} className="flex flex-col items-start gap-1">
              {lost ? (
                <CommandButton
                  id="flow.resume"
                  args={{ session, run } satisfies FlowResumeArgs}
                  label={word}
                  variant="secondary"
                />
              ) : (
                <CommandButton
                  id="flow.answer"
                  args={{ session, run, key: question.key, answer: word } satisfies FlowAnswerArgs}
                  label={word}
                  variant="secondary"
                />
              )}
              {meanings[word] !== undefined ? (
                <span className="break-words text-muted-foreground">{meanings[word]}</span>
              ) : null}
            </div>
          ))}
        </div>
      ) : null}
      {lost ? null : (
        <Thread
          turns={question.thread ?? []}
          earlier={question.earlier ?? 0}
          session={session}
          run={run}
          qkey={question.key}
        />
      )}
      {!lost && (question.free || question.discuss) ? (
        <Reply
          key={question.key}
          session={session}
          run={run}
          qkey={question.key}
          free={question.free}
          discuss={question.discuss}
          replying={question.replying}
          note={question.kind === GATE_DRAFT}
        />
      ) : null}
    </div>
  );
}

// Cells are a row's steps, one per kind its id draws.
function Cells({ story }: { story: FlowStory }): ReactElement {
  const kinds = story.id === "P" ? KINDS.P : story.id === "F" ? KINDS.F : KINDS.story;
  return (
    <>
      {kinds.map((kind) => {
        const state: string = story.cells?.[kind] ?? "todo";
        const known = CELL_TONE[state];
        let text = LABEL[kind] ?? kind;
        if (known === undefined) text = state;
        else if (state === "asks") text += "?";
        else if (state === "skipped") text = "—";
        return (
          <span
            key={kind}
            aria-label={`${kind}: ${state}`}
            className={`min-w-[34px] rounded-sm px-1 text-center text-[10px] leading-[18px] ${known ?? NEUTRAL_CELL}`}
          >
            {text}
          </span>
        );
      })}
    </>
  );
}

// sideText is a row's right-hand text: what it holds by id, what a started story has cost, or
// what a story to come is planned as.
function sideText(story: FlowStory, flow: Flow): string {
  if (story.id === "P") return "premises";
  if (story.id === "F") return "final";
  if ((story.steps ?? []).length > 0) {
    const spend = flow.costs.by_story?.[story.id];
    const parts = [
      story.commits !== 0 ? `${story.commits}c` : "",
      typeof spend === "number" ? usd(spend) : "",
    ];
    return parts.filter((part) => part !== "").join(" · ");
  }
  return [story.tier, story.review].filter((part) => part !== "").join(" · ");
}

// StoryRow is one row of the stories box: its id, its cells and its right-hand text.
function StoryRow({
  story,
  flow,
  id,
  plan,
}: {
  story: FlowStory;
  flow: Flow;
  id: string;
  plan: string;
}): ReactElement {
  const started = (story.steps ?? []).length > 0;
  const mark = story.id === "P" || story.id === "F";
  return (
    <a
      href={hrefFor("flowStory", { id, story: story.id }, { plan })}
      className="flex min-h-[44px] items-center gap-2 border-b border-border last:border-b-0"
    >
      <span className={`w-6 flex-none font-bold ${mark ? "text-faint" : ""}`}>{story.id}</span>
      <Cells story={story} />
      <span
        className={`ml-auto min-w-0 truncate text-right text-xs ${started ? "text-muted-foreground" : "text-faint"}`}
      >
        {sideText(story, flow)}
      </span>
    </a>
  );
}

// Stories is the stories box: the premise row, the stories and the final row.
function Stories({ flow, id, plan }: { flow: Flow; id: string; plan: string }): ReactElement {
  const rows = [
    ...(flow.premise !== null ? [flow.premise] : []),
    ...(flow.stories ?? []),
    ...(flow.final !== null ? [flow.final] : []),
  ];
  return (
    <div className={BOX}>
      <p className={LEGEND}>stories</p>
      {rows.map((story) => (
        <StoryRow key={story.id} story={story} flow={flow} id={id} plan={plan} />
      ))}
    </div>
  );
}

// Picker chooses among a session's flows; the board's plan is the one selected.
function Picker({ session, plan }: { session: Session; plan: string }): ReactElement | null {
  const id = useId();
  const flows = session.flows ?? [];
  if (flows.length < 2) return null;
  return (
    <div className="flex flex-col gap-1">
      <label htmlFor={id} className="text-xs text-muted-foreground">
        flow
      </label>
      <select
        id={id}
        value={plan}
        onChange={(e) => {
          window.location.assign(
            hrefFor("flow", { id: String(session.id) }, { plan: e.target.value }),
          );
        }}
        className="h-[44px] w-full rounded-lg border border-input bg-background px-3 text-[16px] text-foreground"
      >
        {flows.map((f) => (
          <option key={f.plan} value={f.plan}>
            {f.title !== "" ? f.title : f.plan}
          </option>
        ))}
      </select>
    </div>
  );
}

// Header is the run's lines above the stage strip: the title, the read's error and the
// unreadable line.
function Header({ flow, error }: { flow: Flow; error: string }): ReactElement {
  const { summary } = flow;
  return (
    <>
      <p className="font-semibold break-words">
        {summary.title !== "" ? summary.title : summary.plan}
        {summary.part !== "" && <span className="text-muted-foreground"> {summary.part}</span>}
      </p>
      {error !== "" && (
        <p role="alert" className="text-xs text-error">
          {error}
        </p>
      )}
      {summary.unreadable !== "" && (
        <p className="text-xs text-error">unreadable: {summary.unreadable}</p>
      )}
    </>
  );
}

// LIVE_PIPELINE is the states of a pipeline that has not ended: the phase line names them.
const LIVE_PIPELINE = new Set<FlowPipelineState>(["submitted", "drafting", "drafted", "running"]);

// Lines are the lost and phase lines, which sit below the stage strip.
function Lines({ flow, now }: { flow: Flow; now: number }): ReactElement {
  const { summary } = flow;
  const end = Date.parse(flow.end);
  const since = elapsed(Date.parse(flow.start), Number.isNaN(end) ? now : end);
  const draft = summary.kind === "draft";
  const phase =
    draft && summary.status === "running" ? summary.phase : `${summary.status} · ${summary.phase}`;
  const live = summary.pipeline !== null && LIVE_PIPELINE.has(summary.pipeline.state);
  const line = [
    live ? `pipeline ${summary.pipeline?.state}` : "",
    summary.phase !== "" ? phase : "",
    since,
  ]
    .filter((part) => part !== "")
    .join(" · ");
  return (
    <>
      {summary.status === "lost" && (
        <p className="text-xs text-error">
          {draft
            ? `The draft's engine has ended without it: loom flow draft resume ${summary.run}`
            : `The run's engine has ended without it: loom flow run resume ${summary.run}`}
        </p>
      )}
      {(live || summary.phase !== "") && flow.question === null && (
        <p className="text-xs text-muted-foreground">{line}</p>
      )}
    </>
  );
}

// roleSums adds up the roles that cost something by their class.
function roleSums(byRole: Record<string, number> | null): Partial<Record<RoleClass, number>> {
  const sums: Partial<Record<RoleClass, number>> = {};
  for (const [role, spend] of Object.entries(byRole ?? {})) {
    if (spend <= 0) continue;
    const kind = ROLE_CLASS[role] ?? "other";
    sums[kind] = (sums[kind] ?? 0) + spend;
  }
  return sums;
}

// CostBox is the run's spend, the flow's, the projection, the spend by role and the comparison
// with the runs before.
function CostBox({ costs, hasRun }: { costs: FlowCosts; hasRun: boolean }): ReactElement {
  if (costs.error !== "") {
    return (
      <div className={BOX}>
        <p className={LEGEND}>cost</p>
        <p className="text-xs text-error">{costs.error}</p>
      </div>
    );
  }
  const sums = roleSums(costs.by_role);
  const total = ROLE_ORDER.reduce((sum, kind) => sum + (sums[kind] ?? 0), 0);
  const kinds = ROLE_ORDER.filter((kind) => sums[kind] !== undefined);
  const past = costs.past ?? [];
  const thisRun = costs.this;
  const unpricedModels = costs.unpriced_models ?? [];
  const compared = past.length + (typeof thisRun === "number" ? 1 : 0) >= 2;
  return (
    <div className={`${BOX} flex flex-col gap-2`}>
      <p className={LEGEND}>cost · list prices</p>
      <p className="text-sm">
        {hasRun ? (
          <>
            run <b>{usd(costs.spent)}</b>
          </>
        ) : (
          <span className="text-muted-foreground">no run yet</span>
        )}
        {costs.flow_parts > 0 && (
          <span className="text-muted-foreground">
            {` · flow ${usd(costs.flow)}${costs.flow_parts < 3 ? ` (${costs.flow_parts} of 3 parts)` : ""}`}
          </span>
        )}
        {typeof costs.projection === "number" ? (
          <span className="text-muted-foreground">{` · ~${usd(costs.projection)} projected`}</span>
        ) : (
          hasRun && costs.why !== "" && <span className="text-faint">{` · ${costs.why}`}</span>
        )}
      </p>
      {total > 0 && (
        <>
          <div aria-hidden="true" className="flex h-2 overflow-hidden rounded-sm bg-secondary">
            {kinds.map((kind) => (
              <span
                key={kind}
                data-slot="role-segment"
                data-role={kind}
                className={ROLE_BAR[kind]}
                style={{ width: `${((sums[kind] ?? 0) / total) * 100}%` }}
              />
            ))}
          </div>
          <div className="flex flex-wrap gap-x-3 text-xs">
            {kinds.map((kind) => (
              <span key={kind} className={ROLE_TEXT[kind]}>
                {`■ ${kind} ${usd(sums[kind])}`}
              </span>
            ))}
          </div>
        </>
      )}
      {(costs.unpriced ?? []).length > 0 && (
        <p className="text-xs text-faint">
          {`not priced yet: ${(costs.unpriced ?? []).length} running`}
        </p>
      )}
      {unpricedModels.length > 0 && (
        <p className="text-xs text-faint">
          {`no price for ${unpricedModels.join(", ")}: ${unpricedModels.length === 1 ? "its" : "their"} cost is missing`}
        </p>
      )}
      {compared && (
        <>
          <Bars values={past} current={typeof thisRun === "number" ? thisRun : null} />
          <p className="text-xs text-faint">
            {`per story: last ${past.length} runs`}
            {typeof costs.median === "number" && `, median ${usd(costs.median)}`}
            {typeof thisRun === "number" && (
              <>
                {" · this run "}
                <span className="text-turn">{usd(thisRun)}</span>
              </>
            )}
          </p>
        </>
      )}
    </div>
  );
}

// OtherRuns is the board's other runs: each one's id and, raw, its status.
function OtherRuns({ flow }: { flow: Flow }): ReactElement | null {
  const others = flow.others ?? [];
  if (others.length === 0) return null;
  return (
    <div className={BOX}>
      <p className={LEGEND}>other runs</p>
      {others.map((run) => (
        <div
          key={run.id}
          className="flex min-h-[44px] items-center gap-2 border-b border-border text-xs last:border-b-0"
        >
          <span className="min-w-0 truncate">{run.id}</span>
          <span className="ml-auto text-muted-foreground">
            {run.unreadable !== "" ? "unreadable" : run.status}
          </span>
        </div>
      ))}
    </div>
  );
}

export default function FlowBody(props: PanelProps): ReactElement {
  const session = useSession(props.sessionId);
  const now = useClock(30_000);
  const plan = session === undefined ? "" : planOf(session, props.search.plan ?? "");
  const key = session === undefined ? "" : flowKey(session);
  const { flow, error } = useFlow({ session: props.sessionId ?? 0, plan, key });

  if (session === undefined) return <NoSession sessionId={props.sessionId} />;
  const id = String(session.id);
  if (plan === "") {
    return (
      <p role="status" className="px-4 py-8 text-center text-muted-foreground">
        No flow in this session's worktree.
      </p>
    );
  }
  if (flow === undefined && error === "") {
    return (
      <p role="status" className="px-4 py-8 text-center text-muted-foreground">
        Loading…
      </p>
    );
  }
  if (flow === undefined) {
    return (
      <p role="alert" className="px-4 py-8 text-center text-error">
        {error}
      </p>
    );
  }
  return (
    <section className="flex flex-col gap-4 px-4 pb-6">
      <Picker session={session} plan={plan} />
      <Header flow={flow} error={error} />
      <Strip flow={flow} id={id} plan={plan} />
      <Lines flow={flow} now={now} />
      <Question flow={flow} id={id} />
      <Stories flow={flow} id={id} plan={plan} />
      <CostBox costs={flow.costs} hasRun={flow.summary.run !== ""} />
      <OtherRuns flow={flow} />
    </section>
  );
}
