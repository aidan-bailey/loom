//go:build !linux

package cli

import "github.com/aidan-bailey/loom/sched"

// bashCaller finds no Bash command here: only Linux's /proc gives one.
func bashCaller() *sched.Caller { return nil }
