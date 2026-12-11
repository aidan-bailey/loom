// The loom mod: carries the messages loom's daemon has for this Claude into
// its prompt queue. Claude runs each once the session is idle (messages that
// waited through the same turn run together, as one turn), so a message
// never answers an open dialog, and only a next_step message (below) joins a
// running turn. Everything else stays
// in loom: the daemon composes the text and decides what to send, and this
// module only carries it and reports when each message is queued, when its
// turn starts and how the turn ended. It also reports the main turn's state
// (busy or idle) so the daemon can hold a message until the turn is over, and
// delivers a message the daemon marks next_step into the running turn: with
// the next main-loop tool result, else when the turn ends. A message the
// daemon marks as a slash command runs through Claude's command queue instead
// ($.command.run), and the hello lists this Claude's commands for the daemon
// to judge one by, and the module posts the list again whenever it changes.
// One it marks as an interrupt aborts the running main turn ($.turn.abort).
// It also holds Claude's questions and permission prompts while Claude's own
// dialog stays up, so the daemon can answer them from the phone; the first
// answer wins.
//
// loom writes this folder into each launch's hooks folder and passes it with
// --plugin-dir. LOOM_MOD_SOCKET names the daemon's mod socket and LOOM_LAUNCH
// this launch; without both the module does nothing.

import type { CommandRunResult, EngineInterface, PromptSubmitResult, Register, SessionSendResult } from 'claude-code'

const MOD_VERSION = 1
const BASE = 'http://loom/v1'
const MAX_BACKOFF_MS = 5000
const KEEP_SUBMITTED = 200
// JOB_CALL finds `loom job submit`, `loom job run` or `loom feedback add`
// in a Bash command: the module reports each call whose command matches it,
// from a subagent or the main loop, with the session's model, so the daemon
// can send a job's result back to the subagent that submitted it and stamp a
// feedback note with its subagent and model (claudemod.JobCallPattern
// carries the same source; specs
// docs/superpowers/specs/2026-11-05-subagent-job-results-design.md and
// docs/superpowers/specs/2026-11-05-session-feedback-design.md).
const JOB_CALL = /\bloom\s+(job\s+(submit|run)|feedback\s+add)\b/
// CALL_REPORT_MS bounds the wait for a call's report before its command runs.
const CALL_REPORT_MS = 2000
// LIST_WAIT_MS bounds the pump's wait for the command list (listing and
// posting) before each inbox poll: a list that hangs must not stop the pump,
// or the daemon counts the mod absent. The wait adds to the hold and the
// longest backoff against the model's poll timeout (modserver's DefaultHold).
const LIST_WAIT_MS = 5000
// MAX_COMMANDS keeps the hello under the daemon's body cap: the daemon keeps
// no more (core's maxModCommands).
const MAX_COMMANDS = 2000
// MAX_DESCRIPTION cuts a listed command's description, in characters, as the
// daemon does (core's maxCommandDescription).
const MAX_DESCRIPTION = 300

type CommandEntry = { name: string; source: string; description: string; plugin: string }
type Message = {
  id: string
  text: string
  asUser: boolean
  command?: string
  args?: string
  agent?: string
  mode?: string
  context?: string
  interrupt?: boolean
}
type ModEvent = {
  kind: 'queued' | 'started' | 'complete' | 'failed' | 'turn'
  id: string
  busy?: boolean
  turn?: number
  turnId?: string
  text?: string
  reason?: string
  error?: string
}

// POLLER names this module instance to the daemon, in its hello and every
// poll: minted once as the module loads, so a reloaded module has a new one.
// The daemon lets only the latest hello's poller poll (409 for any other), so
// an old pump that outlived a reload stops rather than wake the new one's
// held poll with each of its own.
const POLLER = Math.random().toString(36).slice(2) + Math.random().toString(36).slice(2)
// LOADED is when this module instance loaded, sent in its hello: after a
// daemon restart every instance still pumping says hello again on its own
// backoff, and the daemon keeps the one loaded last whichever hello lands
// last, answering a stale instance's hello 409 too.
const LOADED = Date.now()

let socket = ''
let launch = ''
// pumping is set once the pump starts, and stays set: a pump a 409 stopped is
// never started again in this module instance.
let pumping = false
// outdated is set by a 409, which says a newer instance of this module holds
// the launch: the pump stops at its next round, and no command list is posted
// again.
let outdated = false
// listed is the JSON of the command list last posted (the hello's, or
// /commands'), whatever the daemon answered, so a list it refused is not
// posted again until it changes. undefined when the hello could not list.
let listed: string | undefined
// listPosts chains the hello and every list post, so they go one at a time,
// in order, and an older list never lands after a newer one.
let listPosts: Promise<void> = Promise.resolve()
// submitted are the IDs this process has handed to Claude, newest last, so a
// message the daemon offers again (its queued report was lost) is reported
// again, not submitted twice.
const submitted: string[] = []
// entered are messages whose submit resolved while no main-loop turn ran; the
// next main-loop turn carries them.
const entered: Message[] = []
// mainTurn is the running main-loop turn, if any: set once its turn.start
// has its turn ID back from next, cleared as its turn.complete or the next
// main-loop turn.start begins.
let mainTurn: string | undefined
// turnSeq counts the main loop's busy/idle transitions in this module
// instance, and goes with every report of the state: the daemon keeps the
// report with the highest one, so a late one never undoes a newer.
let turnSeq = 0
// steps are next_step messages kept (and reported queued) while a main turn
// runs: the turn's next tool result carries each, else flushSteps submits
// them as the turn ends.
const steps: Message[] = []
// turns maps a started turn to the messages it carries: Claude runs every
// prompt queued while it was busy in one turn.
const turns = new Map<string, string[]>()
// reports holds each submitted message's latest report until its complete or
// failed: the next report for it waits on it, so the daemon hears queued,
// started and complete in that order (it ignores what it hears about a
// message it has not seen queued).
const reports = new Map<string, Promise<void>>()

async function call($: EngineInterface, method: string, path: string, body?: unknown) {
  return $.http.fetch(BASE + path, {
    method,
    socketPath: socket,
    headers: body === undefined ? {} : { 'content-type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body),
  })
}

async function report($: EngineInterface, events: ModEvent[]) {
  try {
    await call($, 'POST', '/events', { launch, events })
  } catch (err) {
    $.ui.log(`loom: report failed: ${String(err)}`, { to: 'debug' })
  }
}

// inOrder runs f once every earlier hello and list post is through (listPosts).
function inOrder<T>(f: () => Promise<T>): Promise<T> {
  const done = listPosts.then(f)
  listPosts = done.then(
    () => {},
    () => {},
  )
  return done
}

// hello says the module is here and returns the daemon's answer: 204, or 409
// when a module instance loaded later holds the launch. It lists Claude's
// commands; none when the list fails, so the daemon runs only the built-ins
// it allows, and the next list that works is posted.
function hello($: EngineInterface): Promise<number> {
  return inOrder(async () => {
    const version = await $.session.version()
    const session = await $.session.id()
    const commands = await listCommands($)
    listed = commands === undefined ? undefined : JSON.stringify(commands)
    const r = await call($, 'POST', '/hello', {
      launch,
      mod: MOD_VERSION,
      claude: version.version,
      session,
      poller: POLLER,
      loaded: LOADED,
      agents: true,
      interrupt: true,
      turns: true,
      busy: mainTurn !== undefined,
      turn: turnSeq,
      commands: commands ?? [],
    })
    return r.status
  })
}

// listCommands is the slash commands this Claude lists, in its order, for the
// daemon to judge a command message by and list them; undefined when the
// list fails.
async function listCommands($: EngineInterface): Promise<CommandEntry[] | undefined> {
  try {
    return (await $.command.list()).slice(0, MAX_COMMANDS).map(c => ({
      name: c.name,
      source: c.source,
      description: (c.description ?? '').slice(0, MAX_DESCRIPTION),
      plugin: c.plugin ?? '',
    }))
  } catch (err) {
    $.ui.log(`loom: list commands: ${String(err)}`, { to: 'debug' })
    return undefined
  }
}

// refreshCommands lists Claude's commands and posts them (/commands) when
// they differ from the last list posted: a command Claude gained or lost
// mid-session. A failed list posts nothing, so the daemon keeps the last good
// one. A 409 marks this instance outdated; a 404 (an older daemon, or a launch
// it doesn't know yet) or any other failure is logged and left. It never
// rejects, since the turn hook doesn't await it.
function refreshCommands($: EngineInterface): Promise<void> {
  return inOrder(async () => {
    if (outdated || socket === '' || launch === '') return
    const commands = await listCommands($)
    if (commands === undefined) return
    const json = JSON.stringify(commands)
    if (json === listed) return
    listed = json
    try {
      const r = await call($, 'POST', '/commands', { launch, poller: POLLER, commands })
      if (r.status === 409) superseded($)
      else if (r.status !== 204) $.ui.log(`loom: post commands: ${r.status}`, { to: 'debug' })
    } catch (err) {
      $.ui.log(`loom: post commands: ${String(err)}`, { to: 'debug' })
    }
  })
}

// superseded logs that a newer instance of this module holds the launch and
// marks this one outdated; the pump then stops for good. Reports stay: what
// this one submitted still reports its turn.
function superseded($: EngineInterface) {
  outdated = true
  $.ui.log('loom: superseded by a newer loom mod', { to: 'debug' })
}

// reportInOrder reports events once each message's earlier reports are
// through. The caller's bookkeeping stays synchronous; only the post waits.
function reportInOrder($: EngineInterface, events: ModEvent[]): Promise<void> {
  const earlier = events.map(ev => reports.get(ev.id))
  const posted = Promise.all(earlier).then(() => report($, events))
  for (const ev of events) {
    if (ev.kind === 'complete' || ev.kind === 'failed') reports.delete(ev.id)
    else reports.set(ev.id, posted)
  }
  return posted
}

// claim records that a turn carries ms and reports each as started.
async function claim($: EngineInterface, turnId: string, ms: Message[]) {
  turns.set(turnId, [...(turns.get(turnId) ?? []), ...ms.map(m => m.id)])
  await reportInOrder($, ms.map(m => ({ kind: 'started' as const, id: m.id, turnId })))
}

// A submit resolves as the turn carrying its prompt starts (on Claude 2.1.299,
// while that turn's turn.start hook is still in next), so a resolved message
// belongs to the running main-loop turn, or to the next one when none has
// started yet. The claim is made as the submit resolves, never after the
// queued report's round trip, which can outlast the turn.
async function submit($: EngineInterface, m: Message) {
  if (submitted.includes(m.id)) {
    await report($, [{ kind: 'queued', id: m.id }])
    return
  }
  const err = handOver($, m)
  if (err !== undefined) {
    // Nothing entered Claude's queue, so no queued: the daemon falls back.
    await report($, [{ kind: 'failed', id: m.id, error: err }])
    return
  }
  await markSubmitted($, m)
}

// markSubmitted records m as handed to Claude and reports it queued.
function markSubmitted($: EngineInterface, m: Message): Promise<void> {
  submitted.push(m.id)
  if (submitted.length > KEEP_SUBMITTED) submitted.shift()
  return reportInOrder($, [{ kind: 'queued', id: m.id }])
}

// handOver gives m to Claude's prompt queue and arranges its claim as the
// submit resolves (or its failed report). It returns the error text when
// nothing entered the queue.
function handOver($: EngineInterface, m: Message): string | undefined {
  let done: Promise<PromptSubmitResult>
  try {
    done = $.prompt.submit(m.asUser ? { text: m.text, asUser: true } : { text: m.text })
  } catch (err) {
    return String(err)
  }
  done.then(
    r => {
      if (r.drop !== undefined) void reportInOrder($, [{ kind: 'failed', id: m.id, error: `dropped: ${r.drop}` }])
      else if (mainTurn !== undefined) void claim($, mainTurn, [m])
      else entered.push(m)
    },
    err => {
      void reportInOrder($, [{ kind: 'failed', id: m.id, error: String(err) }])
    },
  )
  return undefined
}

// keep holds a next_step message that arrives while a main turn runs, reported
// queued now: the turn's next tool result carries it, else flushSteps submits
// it as the turn ends. A message offered again is only reported queued again.
async function keep($: EngineInterface, m: Message) {
  if (submitted.includes(m.id)) {
    await report($, [{ kind: 'queued', id: m.id }])
    return
  }
  steps.push(m)
  await markSubmitted($, m)
}

// flushSteps submits the next_step messages still kept as the main turn ends,
// each to claim the turn that carries it; its queued report is already sent.
function flushSteps($: EngineInterface) {
  for (const m of steps.splice(0)) {
    const err = handOver($, m)
    if (err !== undefined) void reportInOrder($, [{ kind: 'failed', id: m.id, error: err }])
  }
}

// withSteps hands the kept next_step messages to the main-loop tool result r
// as context, and claims them for the running turn. A deny is left alone: the
// call never ran.
function withSteps($: EngineInterface, e: { agentId?: string }, r: any): any {
  if (e.agentId !== undefined || mainTurn === undefined || steps.length === 0 || r?.deny !== undefined) return r
  const kept = steps.splice(0)
  void claim($, mainTurn, kept)
  return { ...r, context: [...(r?.context ?? []), ...kept.map(m => m.context ?? m.text)] }
}

// run hands a command message to Claude's command queue ($.command.run),
// which runs it once the session is idle: queued as it is handed over, then
// complete with the command's output, or failed. A command starts no turn of
// its own to claim (a skill's run resolves as its turn starts), so it reports
// no started.
async function run($: EngineInterface, m: Message) {
  if (submitted.includes(m.id)) {
    await report($, [{ kind: 'queued', id: m.id }])
    return
  }
  let done: Promise<CommandRunResult>
  try {
    done = $.command.run({ command: m.command ?? '', args: m.args ?? '' })
  } catch (err) {
    // Nothing entered Claude's queue, so no queued: the daemon refuses it.
    await report($, [{ kind: 'failed', id: m.id, error: String(err) }])
    return
  }
  submitted.push(m.id)
  if (submitted.length > KEEP_SUBMITTED) submitted.shift()
  const queued = reportInOrder($, [{ kind: 'queued', id: m.id }])
  done.then(
    r => void reportInOrder($, [{ kind: 'complete', id: m.id, text: r.text ?? '' }]),
    err => void reportInOrder($, [{ kind: 'failed', id: m.id, error: String(err) }]),
  )
  await queued
}

// sendToAgent hands a message for a subagent to it ($.session.send), which
// resumes one that has finished: queued once delivered, failed with the
// reason when it can't be, and the daemon then gives it to the session. It
// starts no main-loop turn, so it reports no started or complete.
async function sendToAgent($: EngineInterface, m: Message) {
  if (submitted.includes(m.id)) {
    await report($, [{ kind: 'queued', id: m.id }])
    return
  }
  let r: SessionSendResult
  try {
    r = await $.session.send({ to: { agentId: m.agent ?? '' }, text: m.text })
  } catch (err) {
    await report($, [{ kind: 'failed', id: m.id, error: String(err) }])
    return
  }
  if (!r.isDelivered) {
    await report($, [{ kind: 'failed', id: m.id, error: r.reason }])
    return
  }
  submitted.push(m.id)
  if (submitted.length > KEEP_SUBMITTED) submitted.shift()
  await reportInOrder($, [{ kind: 'queued', id: m.id }])
}

// interrupted keeps each interrupt's outcome by ID, oldest first, so one the
// daemon offers again (its report was lost) is reported again, never run
// twice: a second abort would cut the turn of the message that runs next. It
// is this module instance's memory: after a reload a re-offered interrupt has
// no stored outcome and is judged afresh (the limit `submitted` has too).
const interrupted = new Map<string, ModEvent>()
// cutTurn is the main-loop turn this module last aborted: until its
// turn.complete clears mainTurn, an interrupt reads it as no turn running.
let cutTurn: string | undefined

// interrupt aborts the running main-loop turn ($.turn.abort) as the daemon
// asks: complete 'aborted' with the turn, complete 'idle' when none runs, or
// failed with Claude's words. It judges nothing: the daemon words each.
async function interrupt($: EngineInterface, m: Message) {
  let outcome = interrupted.get(m.id)
  if (outcome === undefined) {
    const t = mainTurn
    if (t === undefined || t === cutTurn) outcome = { kind: 'complete', id: m.id, reason: 'idle' }
    else {
      try {
        await $.turn.abort({ turnId: t })
        // A second interrupt in this batch (a double-clicked Stop) must answer
        // idle, not abort t again or cut the next turn. mainTurn stays set:
        // turn.complete flushes the kept next_step messages and reports idle
        // only for the turn it holds.
        cutTurn = t
        outcome = { kind: 'complete', id: m.id, turnId: t, reason: 'aborted' }
      } catch (err) {
        outcome = { kind: 'failed', id: m.id, turnId: t, error: String(err) }
      }
    }
    interrupted.set(m.id, outcome)
    if (interrupted.size > KEEP_SUBMITTED) interrupted.delete(interrupted.keys().next().value as string)
  }
  await report($, [{ kind: 'queued', id: m.id }, outcome])
}

// reportCall posts a Bash call's start or end (/calls), giving up after
// CALL_REPORT_MS: a slow or absent daemon must not hold the command. A
// failure goes to the debug log, and the job then reports to the session.
async function reportCall($: EngineInterface, c: { id: string; agent?: string; command: string; model?: string }, ended: boolean) {
  try {
    const r = await Promise.race([
      call($, 'POST', '/calls', { launch, poller: POLLER, call: c, ended }),
      $.clock.sleep(CALL_REPORT_MS).then(() => undefined),
    ])
    if (r === undefined) $.ui.log('loom: a call report timed out', { to: 'debug' })
  } catch (err) {
    $.ui.log(`loom: call report: ${String(err)}`, { to: 'debug' })
  }
}

// sessionModel is the session's model as Claude's session info gives it
// ($.session.model(): the main loop's, as /model shows it), "" when it
// can't be read within CALL_REPORT_MS.
async function sessionModel($: EngineInterface): Promise<string> {
  try {
    const m = await Promise.race([$.session.model(), $.clock.sleep(CALL_REPORT_MS).then(() => '')])
    return typeof m === 'string' ? m : ''
  } catch (err) {
    $.ui.log(`loom: session model: ${String(err)}`, { to: 'debug' })
    return ''
  }
}

function backoff(ms: number): number {
  return Math.min(ms === 0 ? 1000 : ms * 2, MAX_BACKOFF_MS)
}

async function pump($: EngineInterface) {
  let greeted = false
  let delay = 0
  for (;;) {
    if (delay > 0) await $.clock.sleep(delay)
    if (outdated) return
    try {
      if (!greeted) {
        const status = await hello($)
        if (status === 409) {
          superseded($)
          return
        }
        greeted = status === 204
        if (!greeted) {
          delay = backoff(delay)
          continue
        }
      }
      await Promise.race([refreshCommands($), $.clock.sleep(LIST_WAIT_MS)])
      if (outdated) return
      const r = await call($, 'GET', `/inbox?launch=${encodeURIComponent(launch)}&poller=${POLLER}&busy=${mainTurn !== undefined ? 1 : 0}&turn=${turnSeq}`)
      if (r.status === 409) {
        superseded($)
        return
      }
      if (r.status === 200) {
        const { messages } = JSON.parse(r.text) as { messages: Message[] }
        for (const m of messages) {
          if (m.interrupt) await interrupt($, m)
          else if (m.command) await run($, m)
          else if (m.agent) await sendToAgent($, m)
          else if (m.mode === 'next_step' && mainTurn !== undefined) await keep($, m)
          else await submit($, m)
        }
        delay = 0
      } else if (r.status === 204) {
        delay = 0
      } else {
        greeted = false
        delay = backoff(delay)
      }
    } catch (err) {
      $.ui.log(`loom: ${String(err)}`, { to: 'debug' })
      greeted = false
      delay = backoff(delay)
    }
  }
}

// ensurePump starts the pump once, when the launch names the daemon's socket
// and its launch ID. session.start starts it, and every turn hook makes sure
// of it: a reloaded module runs register again, with no session.start after.
// It never rejects, since the turn hooks don't await it.
async function ensurePump($: EngineInterface) {
  if (pumping) return
  try {
    socket = (await $.env.get('LOOM_MOD_SOCKET')) ?? ''
    launch = (await $.env.get('LOOM_LAUNCH')) ?? ''
  } catch (err) {
    $.ui.log(`loom: read the environment: ${String(err)}`, { to: 'debug' })
    return
  }
  if (socket !== '' && launch !== '' && !pumping) {
    pumping = true
    void pump($)
  }
}

// Asks: the dialogs loom's daemon can answer from the phone (the spec,
// docs/superpowers/specs/2026-11-03-pwa-answer-asks-design.md). The module
// holds each ask while Claude's own dialog stays up, posts it, and polls for
// the daemon's answer; whichever answers first wins. It returns what the
// daemon hands it and decides nothing itself.
type Ask = {
  ask: string
  kind: 'question' | 'permission'
  agentId?: string
  agentType?: string
  toolUseId?: string
  tool: string
  input: unknown
  suggestions?: unknown[]
}
type AskAnswer = { result?: unknown; deny?: string; decision?: unknown }

// PERMISSION_SLEEP_MS bounds the backoff a permission hook may sleep: its
// $.clock waits count against the hook's 10 s budget once its next has
// settled. A question's next holds the clock, so its hook may wait longer.
const PERMISSION_SLEEP_MS = 6000

// A call in flight, by tool and canonical input: a permission request names
// no tool_use_id, so its ask pairs with the oldest unpaired call of the same
// tool and input, and closes when that call settles (the person answered in
// Claude: next.signal never aborts for that).
type Call = { id: string; paired: boolean; settled: Promise<void>; settle: () => void }
const inFlight = new Map<string, Call[]>()

function canonical(v: unknown): string {
  if (Array.isArray(v)) return '[' + v.map(canonical).join(',') + ']'
  if (v !== null && typeof v === 'object') {
    const o = v as Record<string, unknown>
    return '{' + Object.keys(o).sort().map(k => JSON.stringify(k) + ':' + canonical(o[k])).join(',') + '}'
  }
  return JSON.stringify(v) ?? 'null'
}

function callKey(tool: string, input: unknown): string {
  return tool + '\u0000' + canonical(input)
}

function newAskID(): string {
  return Math.random().toString(36).slice(2) + Math.random().toString(36).slice(2)
}

// ready makes sure of the pump and says whether this launch talks to loom.
async function ready($: EngineInterface): Promise<boolean> {
  await ensurePump($)
  return socket !== '' && launch !== ''
}

// waitAnswer posts the ask and polls for its answer: the answer, or
// undefined once the daemon refuses or closes the ask, a newer module
// instance holds the launch, stop() says the hook settled, or its backoff
// would pass sleepMs in all.
async function waitAnswer($: EngineInterface, a: Ask, stop: () => boolean, sleepMs: number): Promise<AskAnswer | undefined> {
  let posted = false
  let delay = 0
  let slept = 0
  for (;;) {
    if (stop()) return undefined
    if (delay > 0) {
      if (slept + delay > sleepMs) return undefined
      slept += delay
      await $.clock.sleep(delay)
      if (stop()) return undefined
    }
    try {
      if (!posted) {
        const r = await call($, 'POST', '/asks', { launch, poller: POLLER, ...a })
        if (r.status === 400 || r.status === 409 || r.status === 410) return undefined
        if (r.status !== 204) {
          delay = backoff(delay)
          continue
        }
        posted = true
        delay = 0
      }
      const r = await call($, 'GET', `/answer?launch=${encodeURIComponent(launch)}&poller=${POLLER}&ask=${encodeURIComponent(a.ask)}`)
      if (r.status === 200) return JSON.parse(r.text) as AskAnswer
      if (r.status === 204) continue
      if (r.status === 404) {
        posted = false
        continue
      }
      if (r.status === 409 || r.status === 410) return undefined
      delay = backoff(delay)
    } catch (err) {
      $.ui.log(`loom: ask ${a.ask}: ${String(err)}`, { to: 'debug' })
      delay = backoff(delay)
    }
  }
}

// closeAsk tells the daemon Claude's own dialog answered the ask. Not
// awaited by the hooks: the answer is already Claude's.
async function closeAsk($: EngineInterface, ask: string, how: string) {
  try {
    await call($, 'POST', '/asks/close', { launch, poller: POLLER, ask, how })
  } catch (err) {
    $.ui.log(`loom: close ask ${ask}: ${String(err)}`, { to: 'debug' })
  }
}

export const register: Register = on => {
  on('session.start', async ($, e, next) => {
    const started = await next(e)
    await ensurePump($)
    return started
  })

  // The turn hooks clear mainTurn before anything awaits: a done.then queued
  // before the hook ran would otherwise run in that gap and see the old turn.
  on('turn.start', async ($, e, next) => {
    if (e.agentId !== undefined) {
      void ensurePump($)
      return next(e)
    }
    // A new main-loop turn means the last one is over, even when its
    // turn.complete is still in next or never came. Cleared before next: this
    // turn's messages resolve while this hook is still in next, and must not
    // claim the old turn.
    mainTurn = undefined
    void ensurePump($)
    const r = await next(e)
    mainTurn = r.turnId
    turnSeq++
    void report($, [{ kind: 'turn', id: '', busy: true, turn: turnSeq }])
    // The posts are not awaited: a hook's budget runs while it waits on posts
    // made with another hook's $, and the bookkeeping is already done.
    if (entered.length > 0) void claim($, r.turnId, entered.splice(0))
    return r
  })

  on('turn.complete', async ($, e, next) => {
    if (e.agentId !== undefined) {
      void ensurePump($)
      return next(e)
    }
    // Cleared before next, for the same reason: the next turn's messages can
    // resolve while this hook is still in next.
    const ended = e.turnId === mainTurn
    const seqBefore = turnSeq
    if (ended) mainTurn = undefined
    void ensurePump($)
    try {
      const r = await next(e)
      const ids = turns.get(e.turnId)
      if (ids !== undefined) {
        turns.delete(e.turnId)
        void reportInOrder(
          $,
          ids.map(id => ({ kind: 'complete' as const, id, turnId: e.turnId, text: r.text, reason: e.reason })),
        )
      }
      // The turn may have added a command (a skill written, /reload-skills):
      // list it now rather than at the pump's next round, without holding the
      // turn.
      void refreshCommands($)
      return r
    } finally {
      if (ended) {
        // The kept next_step messages go first, then the idle report: the
        // daemon releases a held when_finished message on it, which must not
        // be read ahead of a next_step message sent before it, and a next
        // that rejects must not strand the kept ones for a later turn. A
        // turn.start that came during next has reported busy under a newer
        // sequence, and an idle report after it would undo it.
        flushSteps($)
        if (turnSeq === seqBefore) {
          turnSeq++
          void report($, [{ kind: 'turn', id: '', busy: false, turn: turnSeq }])
        }
      }
    }
  })

  // Every tool call, so a permission ask finds its call. It passes the call
  // on, and a main-loop call's result carries the kept next_step messages.
  on('tool.call', async ($, e, next) => {
    const { tool, tool_use_id, agentId, consent, ...input } = e as any
    const key = callKey(tool, input)
    let settle = () => {}
    const c: Call = { id: tool_use_id, paired: false, settled: new Promise<void>(r => (settle = r)), settle: () => settle() }
    inFlight.set(key, [...(inFlight.get(key) ?? []), c])
    try {
      return withSteps($, e, await next(e))
    } finally {
      const rest = (inFlight.get(key) ?? []).filter(x => x !== c)
      if (rest.length > 0) inFlight.set(key, rest)
      else inFlight.delete(key)
      c.settle()
    }
  })

  // A Bash call that runs `loom job submit`, `loom job run` or `loom
  // feedback add` is reported while it runs, with the session's model, so
  // the daemon can match each submit or note to the call that made it. The
  // report is awaited, briefly, before the command runs. The command is
  // never changed: a rewrite would fail the person's allow rules.
  on('tool.call', { tool: 'Bash' }, async ($, e, next) => {
    const command = typeof e.command === 'string' ? e.command : ''
    if (!JOB_CALL.test(command) || !(await ready($))) return next(e)
    const c = { id: e.tool_use_id ?? '', agent: e.agentId, command, model: await sessionModel($) }
    await reportCall($, c, false)
    try {
      return await next(e)
    } finally {
      void reportCall($, c, true)
    }
  })

  // A question: Claude's dialog runs beneath (next) while the daemon may
  // answer; returning with next pending closes the dialog.
  on('tool.call', { tool: 'AskUserQuestion' }, async ($, e, next) => {
    if (!(await ready($))) return next(e)
    const { tool, tool_use_id, agentId, consent, ...input } = e as any
    const a: Ask = { ask: newAskID(), kind: 'question', agentId, toolUseId: tool_use_id, tool, input }
    let done = false
    const fromClaude = next(e).then(
      r => ({ r }),
      err => ({ err }),
    )
    const fromLoom = waitAnswer($, a, () => done, Infinity).then(ans => (ans === undefined ? fromClaude : { ans }))
    const first: any = await Promise.race([fromClaude, fromLoom])
    done = true
    if (first.ans !== undefined) {
      const ans = first.ans as AskAnswer
      return (ans.deny !== undefined ? { deny: ans.deny } : { result: ans.result }) as any
    }
    void closeAsk($, a.ask, 'elsewhere')
    if ('err' in first) throw first.err
    return first.r
  })

  // A permission: loom's status hook runs beneath (next), then Claude's
  // dialog runs while this hook holds. Every question raises one too, which
  // the question hook holds.
  on('classic.PermissionRequest', async ($, e, next) => {
    const r = await next(e)
    const req = e as any
    if ((r as any).decision !== undefined || req.tool_name === 'AskUserQuestion' || !(await ready($))) return r
    const c = (inFlight.get(callKey(req.tool_name, req.tool_input)) ?? []).find(x => !x.paired)
    if (c === undefined) return r // nothing would close it: leave it to Claude's dialog
    c.paired = true
    const a: Ask = {
      ask: newAskID(),
      kind: 'permission',
      agentId: req.agent_id,
      agentType: req.agent_type,
      toolUseId: c.id,
      tool: req.tool_name,
      input: req.tool_input,
      suggestions: req.permission_suggestions,
    }
    let done = false
    const ans = await Promise.race([waitAnswer($, a, () => done, PERMISSION_SLEEP_MS), c.settled.then(() => undefined)])
    done = true
    if (ans !== undefined && ans.decision !== undefined) return { ...r, decision: ans.decision } as any
    void closeAsk($, a.ask, 'settled')
    return r
  })
}
