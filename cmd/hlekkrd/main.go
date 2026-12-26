// Command hlekkrd is the synchronization daemon (SPEC.md §11).
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"hlekkr/core/api"
	"hlekkr/core/brand"
	"hlekkr/core/config"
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
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(opts node.Options, nt *notifier, notifyEvery time.Duration) error {
	paths, log := opts.Paths, opts.Log
	if err := os.MkdirAll(paths.StateDir, 0o700); err != nil {
		return err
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
	log.Info("started", "version", brand.Version, "device", n.ID().String(), "name", n.Name(), "socket", paths.Socket)
	apiErr := make(chan error, 1)
	go func() { apiErr <- api.Serve(ctx, n, paths.Socket) }()
	if nt != nil {
		go nt.run(ctx, n, notifyEvery)
	}
	select {
	case <-ctx.Done():
		log.Info("stopping")
	case err = <-apiErr:
		log.Error("local API stopped", "err", err)
	}
	stop()
	n.Stop()
	return err
}
