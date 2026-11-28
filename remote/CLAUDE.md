# remote

The code a loom worker (on another machine) and the daemon share for remote job workers: the wire frames and join bodies in `wire/wire.go`, and the pure helpers in this package's own files. A worker's build may differ from the daemon's, so what is here is a contract between two builds, and every input it checks comes from a peer that is authenticated but not trusted.

## Rules when modifying this package

- **Keep `remote/wire` dependency-free: standard library imports only, never a loom package.** The worker binary and the daemon both build it, and a loom import hands the worker the daemon's code or closes an import cycle with `core`; the cycle fails the build, while a worker that links code it must not run fails nothing. **Enforced** by `TestWire_ImportsOnlyTheStandardLibrary`, whose matcher `TestForeignImports_Detection` pins.
- **Only grow the wire's JSON: add a field with `omitempty`, and never rename, retag or drop a field or change what one means.** A worker keeps its build for hours while the daemon is upgraded, so two builds meet; an older `Decode` ignores a field it does not know, so the new field is optional for it, but an older worker reads a changed meaning wrong with nothing to say so. **Enforced** for names, tags and order by `TestFrame_JSONShape` and `TestJoinBodies_JSONShape`; **Convention** for a changed meaning — a worker that misreads a field and reports a wrong result.
- **Check every payload in `Frame.Validate`: the payload its `Type` names is set and no other is, a chunk stays within `MaxChunk`, and no offset or attempt is negative; a new payload gets its check and a sample frame in the tests.** A frame from a worker reaches the model as pointers and counts, and an unchecked one is a nil dereference or a negative offset into a file append. **Enforced** for the existing payloads by `TestFrame_Validate`, `TestFrame_ValidateTheTypeNamesThePayload` and `TestFrame_ValidateRefusesTwoPayloads`; **Convention** for a new payload without a sample — a frame nothing checks.
- **Keep `Encode` and `Decode` bounded and symmetrical: both refuse a frame over `MaxFrame` (`Decode` before it parses), `Decode` refuses any data after the frame, and every frame either returns is valid.** The daemon reads these frames from a worker over the internet: an unbounded read is the daemon's memory, an unvalidated frame is a malformed value in the model, and a frame `Encode` lets out that `Decode` refuses ends the connection with nothing to say why. **Enforced** by `TestDecode_TheLimitIsMaxFrame`, `TestEncode_TheLimitIsMaxFrame`, `TestDecode_RefusesWhatIsNotAValidFrame` and `TestEncode_AMaxChunkFits`.

## Pointers

- [`README.md`](README.md) — the frames and their bounds.
- [`../docs/ARCHITECTURE.md`](../docs/ARCHITECTURE.md) — where this package sits.
