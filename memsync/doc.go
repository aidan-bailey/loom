// Package memsync keeps a repository's Claude memory directory in step with
// Weaver's memory store (docs/superpowers/specs/2026-12-04-loom-memory-sync-design.md).
// This part holds what the syncer stands on: Weaver's remote-URL
// normalisation, its memory path rules, a client for the four routes loom
// uses, and the sync-state files under <globalDir>/memory. It imports no
// model, UI or session code.
package memsync
