// Package memsync keeps a repository's Claude memory directory in step with
// Weaver's memory store (docs/superpowers/specs/2026-12-04-loom-memory-sync-design.md).
// It holds Weaver's remote-URL normalisation, its memory path rules, a
// client for the four routes loom uses, the sync-state files under
// <globalDir>/memory, and the Syncer: the daemon's one worker that maps a
// session's repository to a Weaver repository, loads the managed directory
// at launch, imports old memories once, and pushes changes from the hook's
// reports and its own poll. It imports no model, UI or session code.
package memsync
