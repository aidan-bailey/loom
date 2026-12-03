import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { api } from "@/api/request";
import { commandEnabled, runCommand } from "@/app/commands";

import "./flow";
import {
  command,
  context,
  deferred,
  makeSession,
  noticesOk,
  resetFleet,
  seed,
  spyOnAdd,
} from "./testkit";

let add: ReturnType<typeof spyOnAdd>;

beforeEach(() => {
  add = spyOnAdd();
});

afterEach(() => {
  vi.restoreAllMocks();
  resetFleet();
});

const answerArgs = { session: 6, run: "r1", key: "k1", answer: "stop" };

describe("flow.answer", () => {
  it("sends the run, the key and the answer to the session of its args", async () => {
    const flowAnswer = vi.spyOn(api, "flowAnswer").mockResolvedValue(noticesOk());
    await runCommand(command("flow.answer"), context(makeSession({ id: 1 })), answerArgs);
    expect(flowAnswer).toHaveBeenCalledOnce();
    expect(flowAnswer).toHaveBeenCalledWith(6, { run: "r1", key: "k1", answer: "stop" });
  });

  it("toasts a refusal and no more", async () => {
    vi.spyOn(api, "flowAnswer").mockResolvedValue({
      kind: "refused",
      status: 409,
      message: "answer a flow of x: the question is no longer open",
    });
    await runCommand(command("flow.answer"), context(makeSession()), answerArgs);
    expect(add).toHaveBeenCalledOnce();
    expect(add).toHaveBeenCalledWith(
      expect.objectContaining({
        description: "answer a flow of x: the question is no longer open",
      }),
    );
  });

  it("holds a second tap on the same card, not on another", async () => {
    const gate = deferred<ReturnType<typeof noticesOk>>();
    const flowAnswer = vi.spyOn(api, "flowAnswer").mockReturnValue(gate.promise);
    const ctx = context(makeSession());
    const first = runCommand(command("flow.answer"), ctx, answerArgs);
    const again = runCommand(command("flow.answer"), ctx, answerArgs);
    const other = runCommand(command("flow.answer"), ctx, { ...answerArgs, key: "k2" });
    const otherRun = runCommand(command("flow.answer"), ctx, { ...answerArgs, run: "r2" });
    gate.resolve(noticesOk());
    await Promise.all([first, again, other, otherRun]);
    expect(flowAnswer).toHaveBeenCalledTimes(3);
  });

  it("is off with no session and while the snapshot is stale", () => {
    const session = makeSession();
    seed([session]);
    expect(commandEnabled(command("flow.answer"), context(session))).toBe(true);
    expect(commandEnabled(command("flow.answer"), context(undefined))).toBe(false);
    expect(
      commandEnabled(command("flow.answer"), context(session, { stale: true, link: "offline" })),
    ).toBe(false);
  });
});

describe("flow.resume", () => {
  it("sends its run to the session of its args", async () => {
    const flowResume = vi.spyOn(api, "flowResume").mockResolvedValue(noticesOk());
    await runCommand(command("flow.resume"), context(makeSession({ id: 1 })), {
      session: 6,
      run: "r1",
    });
    expect(flowResume).toHaveBeenCalledOnce();
    expect(flowResume).toHaveBeenCalledWith(6, { run: "r1" });
  });

  it("holds a second tap on the same run", async () => {
    const gate = deferred<ReturnType<typeof noticesOk>>();
    const flowResume = vi.spyOn(api, "flowResume").mockReturnValue(gate.promise);
    const ctx = context(makeSession());
    const first = runCommand(command("flow.resume"), ctx, { session: 6, run: "r1" });
    const again = runCommand(command("flow.resume"), ctx, { session: 6, run: "r1" });
    gate.resolve(noticesOk());
    await Promise.all([first, again]);
    expect(flowResume).toHaveBeenCalledOnce();
  });
});

describe("the flow commands in the palette", () => {
  it("neither flow command is listed by the palette", () => {
    expect(command("flow.answer").palette).toBeUndefined();
    expect(command("flow.resume").palette).toBeUndefined();
  });
});

describe("flow.discuss", () => {
  const discussArgs = { session: 6, run: "r1", key: "k1", text: "why?" };

  it("sends the run, the key and the text to the session of its args", async () => {
    const flowDiscuss = vi.spyOn(api, "flowDiscuss").mockResolvedValue(noticesOk());
    await runCommand(command("flow.discuss"), context(makeSession({ id: 1 })), discussArgs);
    expect(flowDiscuss).toHaveBeenCalledOnce();
    expect(flowDiscuss).toHaveBeenCalledWith(6, { run: "r1", key: "k1", text: "why?" });
  });

  it("toasts a refusal", async () => {
    vi.spyOn(api, "flowDiscuss").mockResolvedValue({
      kind: "refused",
      status: 409,
      message: "discuss a flow of x: the manager is still replying",
    });
    await runCommand(command("flow.discuss"), context(makeSession()), discussArgs);
    expect(add).toHaveBeenCalledWith(
      expect.objectContaining({
        description: "discuss a flow of x: the manager is still replying",
      }),
    );
  });

  it("is off with no session", () => {
    const session = makeSession();
    seed([session]);
    expect(commandEnabled(command("flow.discuss"), context(session))).toBe(true);
    expect(commandEnabled(command("flow.discuss"), context(undefined))).toBe(false);
  });
});
