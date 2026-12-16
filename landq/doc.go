// Package landq is the logic of loom's land queue, with no state of its own:
// the checks file loom-land.json and its globs, the queue file land-queue.json
// and the merge's message. It imports nothing from core, session or os/exec;
// its only file I/O is LoadQueue and SaveQueue.
package landq
