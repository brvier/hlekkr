// Command hlekkrd is the synchronization daemon (SPEC.md §11).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"hlekkr/core/api"
	"hlekkr/core/brand"
	"hlekkr/core/config"
	"hlekkr/core/identity"
	"hlekkr/core/node"
)

func main() {
	paths := config.DefaultPaths()
	flag.StringVar(&paths.ConfigFile, "config", paths.ConfigFile, "configuration file")
	flag.StringVar(&paths.StateDir, "state", paths.StateDir, "state directory (identity, indexes)")
	flag.StringVar(&paths.Socket, "socket", paths.Socket, "local API socket")
	level := flag.String("log-level", "info", "debug, info, warn or error")
	version := flag.Bool("version", false, "print the version and exit")
	notify := flag.String("notify-command", "notify-send", "command sending desktop notifications (empty: none)")
	notifyEvery := flag.Duration("notify-interval", 5*time.Second, "how often problems are checked for notifications")
	protoRange := flag.String("protocol-range", "", "advertised protocol versions MIN-MAX (compatibility tests only)")
	hubCheck := flag.Duration("hub-check-interval", node.DefaultHubCheckInterval, "how often a hub checks its public address")
	journal := flag.String("journal-socket", journalSocket, "journald socket, used when running under systemd (empty: log to stderr)")
	logFile := flag.String("log-file", "", "file to log to, \"~/\" being the home directory (empty: standard error)")
	flag.Parse()
	if *version {
		fmt.Println(brand.DaemonName, brand.Version)
		return
	}
	if *notifyEvery <= 0 || *hubCheck <= 0 {
		fmt.Fprintln(os.Stderr, "notify-interval, hub-check-interval: expected a duration above zero")
		os.Exit(2)
	}
	var lvl slog.Level
	if err := lvl.UnmarshalText([]byte(*level)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	out := os.Stderr
	if *logFile != "" {
		f, err := openLog(*logFile)
		if err != nil {
			fmt.Fprintln(os.Stderr, "log-file:", err)
			os.Exit(2)
		}
		defer f.Close()
		out = f
	}
	var handler slog.Handler = slog.NewTextHandler(out, &slog.HandlerOptions{Level: lvl})
	if jh := newJournalHandler(lvl, *journal); jh != nil {
		handler = jh
	}
	log := slog.New(handler)
	opts := node.Options{Paths: paths, Log: log, HubCheckInterval: *hubCheck}
	if *protoRange != "" {
		if _, err := fmt.Sscanf(*protoRange, "%d-%d", &opts.ProtocolMin, &opts.ProtocolMax); err != nil {
			fmt.Fprintln(os.Stderr, "protocol-range: expected MIN-MAX")
			os.Exit(2)
		}
	}
	if err := run(opts, newNotifier(*notify, log), *notifyEvery); err != nil {
		complain(log, "fatal", err)
		os.Exit(1)
	}
}

// complain logs an error that somebody has to do something about. In the
// journal its reason is a field, that neither journalctl nor systemctl status
// shows unless asked: it is written on the standard error as well.
func complain(log *slog.Logger, msg string, err error) {
	log.Error(msg, "err", err)
	if _, ok := log.Handler().(*journalHandler); ok {
		fmt.Fprintf(os.Stderr, "%s: %s: %v\n", brand.DaemonName, msg, err)
	}
}

func run(opts node.Options, nt *notifier, notifyEvery time.Duration) error {
	log := opts.Log
	if err := realPaths(&opts.Paths); err != nil {
		return err
	}
	if err := writeFirstConfig(opts.Paths); err != nil {
		log.Warn("the default configuration applies, but could not be written", "err", err)
	}
	n, err := node.New(opts)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := n.Start(ctx); err != nil {
		return err
	}
	log.Info("started", "version", brand.Version, "device", n.ID().String(), "name", n.Name(), "socket", opts.Paths.Socket)
	apiErr := make(chan error, 1)
	go func() { apiErr <- serveAPI(ctx, n, opts.Paths.Socket, log, apiRetry) }()
	if nt != nil {
		go nt.run(ctx, n, notifyEvery)
	}
	select {
	case <-ctx.Done():
		log.Info("stopping")
	case err = <-apiErr:
	}
	stop()
	n.Stop()
	return err
}

// realPaths follows, once, the links that lead to the state directory: it may
// have been moved to another disk, and what counts is who can open the
// directory they lead to. A link that leads nowhere is an error and not a
// first start: the disk is not mounted, and a new identity, or an empty
// configuration, would make this device forget its group.
func realPaths(paths *config.Paths) error {
	for _, p := range []string{paths.ConfigFile, paths.StateDir} {
		if link := danglingLink(p); link != "" {
			return fmt.Errorf("%s is a link to something that is not there (disk not mounted?)", link)
		}
	}
	dir, err := realDir(paths.StateDir)
	paths.StateDir = dir
	return err
}

// danglingLink returns the link that leads nowhere on the way to path, or "".
func danglingLink(path string) string {
	for {
		if _, err := os.Stat(path); err == nil {
			return ""
		}
		if st, err := os.Lstat(path); err == nil && st.Mode()&os.ModeSymlink != 0 {
			return path
		}
		parent := filepath.Dir(path)
		if parent == path {
			return ""
		}
		path = parent
	}
}

// realDir creates a directory that is missing and returns its path without
// links, which is the one to check and to open.
func realDir(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(dir)
}

// writeFirstConfig writes the default configuration at the first start, so
// that there is a file to edit. A device that has an identity is not a new
// one: if its configuration is missing, nothing is written in its place, and
// the node reports it.
func writeFirstConfig(paths config.Paths) error {
	for _, p := range []string{paths.ConfigFile, filepath.Join(paths.StateDir, identity.IdentityFile)} {
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	c := &config.Config{}
	c.Defaults()
	return c.Save(paths.ConfigFile)
}

// apiRetry is how long the daemon waits before it opens its API again.
const apiRetry = time.Minute

// serveAPI keeps the local API open until ctx ends. The folders do not need
// it: when it cannot open, that is said and tried again. It gives up only if
// another daemon has the socket from the start: both would work on the same
// folders.
func serveAPI(ctx context.Context, n *node.Node, socket string, log *slog.Logger, retry time.Duration) error {
	for said := ""; ; {
		dir, err := realDir(filepath.Dir(socket))
		if err == nil {
			err = api.Serve(ctx, n, filepath.Join(dir, filepath.Base(socket)))
		}
		if ctx.Err() != nil {
			return nil
		}
		if said == "" && errors.Is(err, api.ErrInUse) {
			return err
		}
		if err != nil && err.Error() != said {
			said = err.Error()
			complain(log, "no local API, "+brand.CLIName+" and the panel cannot reach this daemon, which still synchronizes", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(retry):
		}
	}
}
