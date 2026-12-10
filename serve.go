package main

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/core/rpc"
	"github.com/aidan-bailey/loom/internal/daemon"
	"github.com/aidan-bailey/loom/internal/pprofserve"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/session/tmux"

	"github.com/spf13/cobra"
)

// serveStopTimeout bounds `loom serve stop`'s wait: the daemon first waits
// for in-flight lifecycle jobs (up to 30s), then saves.
const serveStopTimeout = 60 * time.Second

var serveCmd = &cobra.Command{
	Use:   "serve",
	Short: "Run the loom daemon for this global config dir (loom starts it when needed)",
	Long: `Run the loom daemon: the process that owns every session of this global
config dir (LOOM_GLOBAL_DIR, else ~/.loom), whether or not a loom TUI is
open. loom starts it on demand and it keeps running after the last TUI
quits, until 'loom serve stop' or a signal. It logs to logs/serve.log in the
global config dir.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		globalDir, err := config.GetGlobalConfigDir()
		if err != nil {
			return err
		}
		logDir := filepath.Dir(daemon.LogPath(globalDir))
		if logErr := log.Initialize(logDir, true); logErr != nil {
			fmt.Fprintf(os.Stderr, "loom: %v\n", logErr)
		}
		defer log.Close()
		// Pinned before the boot touches tmux, and named in the hello and
		// the lock record, so the daemon, every client and the next daemon
		// use one server whatever their environments say.
		server, err := daemon.TmuxServer(globalDir)
		if err != nil {
			log.For("serve").Error("serve.refused", "err", err)
			return fmt.Errorf("find the tmux server: %w", err)
		}
		// The daemon sweeps tmux sessions, so the nesting guard is its,
		// decided against the server it pins (the last daemon's, while it
		// runs, whatever LOOM_TMUX_SOCKET says here). It logs the refusal
		// too: a daemon a client started has no stderr, and the client
		// quotes the log (daemon.Connect).
		if err := nestingCheck(server); err != nil {
			log.For("serve").Error("serve.refused", "err", err)
			return err
		}
		tmux.UseServer(server)
		// A runtime crash (a concurrent map write, a goroutine's unrecovered
		// panic) goes to stderr, which a daemon started on demand has none
		// of: keep it in a file beside serve.log.
		if f, err := os.OpenFile(daemon.CrashLogPath(globalDir), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			_ = debug.SetCrashOutput(f, debug.CrashOptions{})
			_ = f.Close()
		}
		// Profiles on loopback when LOOM_PPROF asks, the address in this log
		// (pprof.listening); nil, and nothing to close, when it doesn't.
		defer pprofserve.FromEnv("daemon").Close()

		// The first signal stops the daemon gracefully: it waits for
		// in-flight lifecycle jobs (up to 30s) and saves. A user's Ctrl-C
		// meanwhile exits at once (forcesExit); another SIGTERM, from a
		// second `loom serve stop` or a newer loom replacing this daemon
		// while it stops, is only logged.
		stop := make(chan struct{})
		sigs := make(chan os.Signal, 2)
		signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
		defer signal.Stop(sigs)
		go func() {
			first := true
			for s := range sigs {
				switch {
				case first:
					first = false
					log.For("serve").Info("serve.signal", "signal", s.String())
					close(stop)
				case forcesExit(s):
					log.For("serve").Warn("serve.forced_exit", "signal", s.String())
					log.Close()
					os.Exit(1)
				default:
					log.For("serve").Info("serve.signal_while_stopping", "signal", s.String())
				}
			}
		}()

		err = daemon.Serve(daemon.Options{
			GlobalDir: globalDir,
			Build:     rpc.Build(),
			Tmux:      server,
			Stop:      stop,
			NewModel: func() (*core.Model, []core.Notice, error) {
				var notices []core.Notice
				registry, err := config.LoadWorkspaceRegistry()
				registryErr := err
				if err != nil {
					// Served without it: the global workspace alone, until the
					// daemon restarts. The first client is told.
					log.For("serve").Error("serve.registry_load_failed", "err", err)
					notices = append(notices, core.Notice{Err: fmt.Errorf(
						"the workspace registry would not load, so only global sessions are served (fix it, then run loom serve stop): %w", err)})
					registry = nil
				}
				program := config.LoadConfigFrom(globalDir).GetProgram()
				return core.New(core.Options{Registry: registry, RegistryErr: registryErr, Program: program, Build: version + " " + rpc.Build()}), notices, nil
			},
		})
		if errors.Is(err, daemon.ErrRunning) {
			fmt.Fprintln(os.Stderr, err)
			return nil
		}
		return err
	},
}

var serveStopCmd = &cobra.Command{
	Use:   "stop",
	Short: "Stop the loom daemon (sessions keep running; the next loom starts a new one)",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		globalDir, err := config.GetGlobalConfigDir()
		if err != nil {
			return err
		}
		err = daemon.Stop(globalDir, serveStopTimeout)
		if errors.Is(err, daemon.ErrNotRunning) {
			fmt.Println("no loom daemon is running")
			return nil
		}
		if err != nil {
			return err
		}
		fmt.Println("loom daemon stopped")
		return nil
	},
}

func init() {
	serveCmd.AddCommand(serveStopCmd)
	rootCmd.AddCommand(serveCmd)
}

// forcesExit reports whether a signal that arrives while the daemon stops
// ends it at once, without the save: only an interrupt does (a user's
// Ctrl-C). A stop's SIGTERM can come twice, from two looms replacing the
// daemon together, and must not cost it the save it is making.
func forcesExit(s os.Signal) bool { return s == os.Interrupt }
