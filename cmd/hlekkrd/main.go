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
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl}))
	if err := run(paths, log); err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(paths config.Paths, log *slog.Logger) error {
	if err := os.MkdirAll(paths.StateDir, 0o700); err != nil {
		return err
	}
	n, err := node.New(node.Options{Paths: paths, Log: log})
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
