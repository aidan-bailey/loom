package sched

import (
	"strconv"
	"strings"
)

// EnvJob names the variable that tells a job its own ID.
const EnvJob = "LOOM_JOB"

// EnvJobCPUs names the variable that tells a job the cores it runs with: its
// claim's, with any the start lent it. It is for the tools no hint variable
// reaches (Playwright, vitest, tsc), whose worker count a repository's own
// config or script can read from it.
const EnvJobCPUs = "LOOM_JOB_CPUS"

// Hints returns a new environment: env with the parallelism variables it
// lacks added, each set to cpus unless env already sets it (to anything, an
// empty value included), and LOOM_JOB_CPUS set to cpus and LOOM_JOB to id,
// each replacing one a job submitted from inside another job inherited: they
// say what this job is, where a hint is a default. The hints are
// CARGO_BUILD_JOBS=N, RUST_TEST_THREADS=N, NEXTEST_TEST_THREADS=N,
// MAKEFLAGS=-jN, NIX_BUILD_CORES=N, CMAKE_BUILD_PARALLEL_LEVEL=N, GOFLAGS=-p=N
// and SCCACHE_CLIENT_SIDE=1, which has sccache run each compile in its client,
// inside the job's tree where it is measured, rather than in its shared daemon
// (sccache measurement spec §5.1). cargo-nextest runs each test in a process
// of its own and never reads RUST_TEST_THREADS: without its own variable it
// runs one test per logical CPU, whatever the claim. env is left as it is.
func Hints(env []string, cpus int, id JobID) []string {
	n := strconv.Itoa(cpus)
	hints := []struct{ name, value string }{
		{"CARGO_BUILD_JOBS", n},
		{"RUST_TEST_THREADS", n},
		{"NEXTEST_TEST_THREADS", n},
		{"MAKEFLAGS", "-j" + n},
		{"NIX_BUILD_CORES", n},
		{"CMAKE_BUILD_PARALLEL_LEVEL", n},
		{"GOFLAGS", "-p=" + n},
		{"SCCACHE_CLIENT_SIDE", "1"},
	}
	out := make([]string, 0, len(env)+len(hints)+2)
	set := make(map[string]bool, len(env))
	for _, e := range env {
		name, _, _ := strings.Cut(e, "=")
		if name == EnvJob || name == EnvJobCPUs {
			continue
		}
		set[name] = true
		out = append(out, e)
	}
	for _, h := range hints {
		if !set[h.name] {
			out = append(out, h.name+"="+h.value)
		}
	}
	return append(out, EnvJobCPUs+"="+n, EnvJob+"="+strconv.FormatInt(int64(id), 10))
}

// AgentHints is an agent job's environment (flow in loom part 3a, plan
// amendment 5): env with SCCACHE_CLIENT_SIDE added when it lacks it and
// LOOM_JOB set to id, and no parallelism variables nor LOOM_JOB_CPUS (an
// inherited one is dropped), which a job with no claim would get as 1.
func AgentHints(env []string, id JobID) []string {
	out := make([]string, 0, len(env)+2)
	sccache := false
	for _, e := range env {
		name, _, _ := strings.Cut(e, "=")
		switch name {
		case EnvJob, EnvJobCPUs:
			continue
		case "SCCACHE_CLIENT_SIDE":
			sccache = true
		}
		out = append(out, e)
	}
	if !sccache {
		out = append(out, "SCCACHE_CLIENT_SIDE=1")
	}
	return append(out, EnvJob+"="+strconv.FormatInt(int64(id), 10))
}
