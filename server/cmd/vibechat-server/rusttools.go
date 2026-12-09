package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/buildytech/vibechat-desktop/internal/rustpin"
	"github.com/buildytech/vibechat-desktop/server/internal/cargodev"
	"github.com/buildytech/vibechat-desktop/server/internal/isolate"
	"github.com/buildytech/vibechat-desktop/server/internal/rustinstall"
)

// ensureRust installs the pinned Rust toolchain (ADR 0005): as root into /opt/vibechat/rust, with gcc and libc6-dev
// when cc is missing; as another user into that user's Rust cache (what the server does on a project's first use).
func ensureRust(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("ensure-rust", flag.ContinueOnError)
	fs.SetOutput(stderr)
	def := rustpin.Dir
	if os.Geteuid() != 0 {
		def = isolate.RustUserRoot(isolate.RustCache())
	}
	root := fs.String("root", def, "rustup home to install the toolchain into")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	rel, ok := rustinstall.Pinned()
	if !ok {
		fmt.Fprintln(stderr, "ensure-rust: no pinned Rust for this platform (Linux amd64 or arm64)")
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	if err := rustinstall.InstallCC(ctx, stdout); err != nil {
		if os.Geteuid() == 0 {
			fmt.Fprintln(stderr, "ensure-rust:", err)
			return 1
		}
		fmt.Fprintln(stderr, "ensure-rust: warning:", err) // the toolchain still installs; builds need cc
	}
	// make and rg for the agent's offline shell (ADR 0011): a warning, never a reason to keep the old toolchain.
	if err := rustinstall.InstallAgentTools(ctx, stdout); err != nil {
		fmt.Fprintln(stderr, "ensure-rust: warning:", err)
	}
	msg, err := rustinstall.Ensure(ctx, *root, rel, nil, func(s string) { fmt.Fprintln(stdout, s) })
	if err != nil {
		fmt.Fprintln(stderr, "ensure-rust:", err)
		return 1
	}
	fmt.Fprintln(stdout, msg)
	return 0
}

// cargoDev is the cargo runner's dev command: it runs in the project folder inside the tools jail.
func cargoDev(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("cargo-dev", flag.ContinueOnError)
	fs.SetOutput(stderr)
	port := fs.Int("port", 0, "preview port on 127.0.0.1")
	if err := fs.Parse(args); err != nil || *port <= 0 || *port > 65535 {
		fmt.Fprintln(stderr, "usage: vibechat-server cargo-dev --port N")
		return 2
	}
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(stderr, "cargo-dev:", err)
		return 1
	}
	lock := os.Getenv("CARGO_HOME")
	if lock == "" {
		lock = isolate.CargoHome(isolate.RustCache())
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := cargodev.Run(ctx, cargodev.Options{Dir: dir, Port: *port, Lock: lock, Out: stdout, Features: os.Getenv(cargodev.EnvFeatures),
		NoDefaultFeatures: os.Getenv(cargodev.EnvNoDefaultFeatures) == "1"}); err != nil {
		fmt.Fprintln(stderr, "cargo-dev:", err)
		return 1
	}
	return 0
}
