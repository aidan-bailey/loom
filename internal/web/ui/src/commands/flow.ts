// The flow commands: answer a parked run's question and resume a run whose engine is lost, from
// the card on the flow board. Each acts on the session whose board draws the card (`args.session`),
// never on the route's, since the inspector can draw a board beside a middle that shows another
// session. A 409 is the daemon's refusal and shows as the toast `showOutcome` draws.
import { api } from "@/api/request";
import { defineCommand } from "@/app/commands";
import { showOutcome } from "@/app/toasts";

// FlowAnswerArgs is what `flow.answer` takes: the session of the board, the run, the question's
// key and the answer (one of the card's words, or the typed text).
export interface FlowAnswerArgs {
  session: number;
  run: string;
  key: string;
  answer: string;
}

// FlowResumeArgs is what `flow.resume` takes: the session of the board and the run.
export interface FlowResumeArgs {
  session: number;
  run: string;
}

defineCommand<FlowAnswerArgs>({
  id: "flow.answer",
  title: "Answer",
  // Keyed by run and question, so two cards never hold each other and a second tap on one waits.
  key: (args) => `${args.run}:${args.key}`,
  when: (ctx) => ctx.session !== undefined,
  run: async (_ctx, args) => {
    const outcome = await api.flowAnswer(args.session, {
      run: args.run,
      key: args.key,
      answer: args.answer,
    });
    showOutcome(outcome, "Answer");
    // A refused, failed or timed-out answer reached no run: the caller keeps what was typed.
    return outcome.kind === "ok" || outcome.kind === "pending";
  },
});

defineCommand<FlowResumeArgs>({
  id: "flow.resume",
  title: "Resume",
  key: (args) => args.run,
  when: (ctx) => ctx.session !== undefined,
  run: async (_ctx, args) => {
    showOutcome(await api.flowResume(args.session, { run: args.run }), "Resume");
  },
});
