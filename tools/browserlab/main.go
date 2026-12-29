// Command browserlab is a development-only workbench for the browser loop
// behind browser.do (README.md). It runs the real executor and a real
// Chromium in one process, with no daemon and no agent in front, and keeps
// everything the loop shows its model and gets back: a person follows and
// steps through a run in a page, and the same run is on disk as plain files.
//
// It is not built into `holaclaw` and ships nothing: `go run
// ./tools/browserlab`. It has no login: keep it on an address only you reach.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"holaclaw/internal/browser/chromium"
	"holaclaw/internal/browser/page"
)

// errUsage marks an error as a usage error: main exits 2 for these.
var errUsage = errors.New("usage")

const defaultAddr = "127.0.0.1:8092"

func main() { os.Exit(execute(os.Args[1:], os.Stdout, os.Stderr)) }

// execute builds the command, runs it and returns the process exit code.
func execute(args []string, stdout, stderr io.Writer) int {
	cmd := newRootCmd()
	cmd.SetArgs(args)
	cmd.SetOut(stdout)
	cmd.SetErr(stderr)
	if err := cmd.Execute(); err != nil {
		_, _ = fmt.Fprintln(stderr, "browserlab:", err)
		if errors.Is(err, errUsage) {
			return 2
		}
		return 1
	}
	return 0
}

type options struct {
	models   modelFlags
	addr     string
	dir      string
	label    string
	binary   string
	headless bool
	clean    bool
}

func newRootCmd() *cobra.Command {
	var o options
	cmd := &cobra.Command{
		Use:           "browserlab",
		Short:         "dev-only workbench for the browser loop",
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE:          func(cmd *cobra.Command, _ []string) error { return serve(cmd.Context(), o, cmd.OutOrStdout()) },
	}
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return fmt.Errorf("%w: %v", errUsage, err) })
	cmd.PersistentFlags().StringVar(&o.addr, "addr", defaultAddr, "address of the lab")
	f := cmd.Flags()
	f.StringVar(&o.models.configDir, "config", "", "take the models of an agent of this config directory")
	f.StringVar(&o.models.agent, "agent", "", "the agent of --config (default: the only one)")
	f.StringVar(&o.models.plan, "plan", "", "model that drives the browser (default: the agent's plan, else its chat model)")
	f.StringVar(&o.models.chat, "chat", "", "model that writes the browser.do call from a chat message, with --config (default: the agent's chat model)")
	f.StringVar(&o.models.decide, "decide", "", `decision model for the narrow questions; "none" turns the agent's off`)
	f.StringVar(&o.models.list, "models", "testdata/eval/models.toml", "model list --plan and --decide name, without --config")
	f.StringVar(&o.models.decideURL, "decide-url", "", "decisions endpoint for --decide, without --config")
	f.BoolVar(&o.models.paid, "paid", false, "allow models the list marks paid")
	f.StringVar(&o.dir, "dir", defaultDir(), "where cases and runs are kept")
	f.StringVar(&o.label, "label", "", "a word added to the version runs are compared by")
	f.StringVar(&o.binary, "binary", "", "a browser path; empty searches PATH")
	f.BoolVar(&o.headless, "headless", false, "--headless=new instead of an Xvfb display, which is what the sidecar uses")
	f.BoolVar(&o.clean, "clean", false, "delete every saved run, with its comments, before starting; cases stay")
	cmd.AddCommand(newRunCmd(&o.addr))
	return cmd
}

// defaultDir is outside the repository: runs hold whole pages, and a worktree
// is deleted with everything in it.
func defaultDir() string {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "browserlab"
		}
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, "holaclaw-browserlab")
}

func serve(ctx context.Context, o options, out io.Writer) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))

	ms, err := loadModels(o.models)
	if err != nil {
		return err
	}
	bin, err := chromium.Find(o.binary)
	if err != nil {
		return fmt.Errorf("no browser: %w", err)
	}
	// Taken before anything is opened: a second lab on the same folder would
	// mark the first one's run as interrupted.
	ln, err := net.Listen("tcp", o.addr)
	if err != nil {
		return err
	}
	defer func() { _ = ln.Close() }()
	st, err := openStore(o.dir, log)
	if err != nil {
		return err
	}
	if o.clean {
		n, err := st.clean()
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "browserlab: deleted %d saved runs\n", n)
	}
	version, err := codeVersion(ctx, st, o.label)
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "holaclaw-browserlab-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	eng, err := page.New(page.Options{
		Binary: bin, StateDir: tmp, Headless: o.headless, Logger: log,
		// A run stopped for a person must find its browser still there.
		IdleTimeout: distant,
	})
	if err != nil {
		return err
	}
	defer func() {
		end, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
		defer cancel()
		_ = eng.Shutdown(end)
	}()

	l := newLab(st, ms, eng, version, log)
	l.profiles = filepath.Join(tmp, "profiles")
	screen := newLive(eng, func() string {
		if cur := l.current(); cur != nil {
			return cur.agent
		}
		return ""
	})
	l.picture = screen.show
	go screen.run(ctx)
	worked := make(chan struct{})
	go func() { defer close(worked); l.work(ctx) }()

	srv := &http.Server{Handler: newMux(l, screen), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	_, _ = fmt.Fprintf(out, "browserlab: http://%s\n  plan:    %s\n  decide:  %s\n  version: %s\n  files:   %s\n",
		ln.Addr(), modelLabel(ms.planModel), firstOf(ms.decideName(), "none"), version, o.dir)
	for _, w := range ms.warnings {
		_, _ = fmt.Fprintln(out, "  note:   ", w)
	}
	err = srv.Serve(ln)
	stop()
	<-worked // the run in flight is saved before the browser goes
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// newRunCmd starts runs in the lab that is open, so that whoever is on the
// page sees them.
func newRunCmd(addr *string) *cobra.Command {
	var in startIn
	cmd := &cobra.Command{
		Use:   "run [CASE...]",
		Short: "start runs in the lab that is open",
		RunE: func(cmd *cobra.Command, args []string) error {
			in.Cases = args
			b, err := json.Marshal(in)
			if err != nil {
				return err
			}
			req, err := http.NewRequestWithContext(cmd.Context(), http.MethodPost, "http://"+*addr+"/api/runs", bytes.NewReader(b))
			if err != nil {
				return err
			}
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return fmt.Errorf("is the lab open? %w", err)
			}
			defer func() { _ = resp.Body.Close() }()
			var got struct {
				Error string `json:"error"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
				return err
			}
			if got.Error != "" {
				return errors.New(got.Error)
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), "queued; follow it at http://"+*addr)
			return err
		},
	}
	cmd.Flags().BoolVar(&in.All, "all", false, "every case")
	cmd.Flags().IntVar(&in.Times, "times", 1, "runs of each case")
	cmd.Flags().BoolVar(&in.Step, "step", false, "stop twice in every turn")
	cmd.Flags().StringVar(&in.Request, "request", "", "a request that is no case yet")
	cmd.Flags().StringVar(&in.URL, "url", "", "where --request starts")
	return cmd
}
