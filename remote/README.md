# remote

The code a loom worker and the daemon share for remote job workers, which let a `loom worker` on another machine take the queue's build jobs. The design is `docs/superpowers/specs/2026-11-28-remote-job-workers-design.md`.

## Files

- `wire/wire.go` — the frames of the worker's WebSocket, the bodies of the join request, and `Frame.Validate`. Standard library only.

## The frames

One WebSocket text message is one `Frame`: a `Type` and the payload that type names.

| Constant | Sent by | Payload | Says |
|---|---|---|---|
| `TypeHello` | worker | `Hello` | its first frame: build, architecture, CPUs, memory, free disk, the commit it holds for each repo (`Heads`) and the job it still holds (`Held`) |
| `TypeState` | worker | `State` | bootstrapping, idle or draining (`StateBootstrapping`, `StateIdle`, `StateDraining`), with a reason |
| `TypeAccepted`, `TypeStarted` | worker | `JobRef` | an offer taken; its process started |
| `TypeRefused` | worker | `Refused` | an offer declined, with the reason |
| `TypeChunk` | worker | `Chunk` | output at a byte offset |
| `TypeExit` | worker | `Exit` | how the job ended |
| `TypeLeaving` | worker | `Reason` | the worker is leaving |
| `TypeWelcome` | daemon | `Welcome` | the worker's ID and its limits |
| `TypeOffer` | daemon | `Offer` | a job to run |
| `TypeAck` | daemon | `Ack` | the output held up to an offset; with `Exit`, the exit as well |
| `TypeCancel` | daemon | `JobRef` | stop the job |
| `TypeDrain` | daemon | `Reason` | finish the job and leave |

The join request and its answer are `JoinRequest` and `JoinResponse`.

## Bounds

A frame is at most `MaxFrame` bytes of JSON and a chunk carries at most `MaxChunk` bytes of output. `Frame.Validate` also requires that the payload the type names is set and no other is, and that no attempt or offset is negative. Every error starts `frame: `.

## Encoding

`Encode` validates a frame and returns its JSON, refusing one over `MaxFrame`. `Decode` is its inverse: it refuses a payload over `MaxFrame` before parsing it, data after the frame (white space is fine) and an invalid frame, and it ignores a field it does not know, so an older worker still reads a newer daemon's frames.
