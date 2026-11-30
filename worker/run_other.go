//go:build !linux

package worker

import "context"

// Run is the Linux worker's life; off Linux there is none to run, so it says
// so.
func Run(_ context.Context, _ Options) error { return ErrUnsupported }
