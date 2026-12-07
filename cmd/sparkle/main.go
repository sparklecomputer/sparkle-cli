// Command sparkle plays conversations to Sparkle and shows their moments.
package main

import (
	"context"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"

	"github.com/sparklecomputer/sparkle-cli/internal/command"
	"golang.org/x/term"
)

// version is set by the release build.
var version string

func main() {
	ctx, cancel := context.WithCancel(context.Background())
	// Whoever read the output has gone, as after `| head`. Left to itself, Go would exit on the next
	// write and leave the conversation live.
	pipeClosed := make(chan os.Signal, 1)
	signal.Notify(pipeClosed, syscall.SIGPIPE)
	go func() {
		<-pipeClosed
		cancel()
	}()
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	// The first interrupt lets the command end its conversation; a second one kills it.
	context.AfterFunc(ctx, stop)
	os.Exit(command.Run(ctx, command.Env{
		In:          os.Stdin,
		Out:         os.Stdout,
		Err:         os.Stderr,
		InTerminal:  term.IsTerminal(int(os.Stdin.Fd())),
		OutTerminal: term.IsTerminal(int(os.Stdout.Fd())),
		Getenv:      os.Getenv,
		OpenBrowser: openBrowser,
		Version:     version,
	}, os.Args[1:]))
}

func openBrowser(ctx context.Context, url string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.CommandContext(ctx, "open", url).Run()
	case "windows":
		return exec.CommandContext(ctx, "rundll32", "url.dll,FileProtocolHandler", url).Run()
	default:
		// This can run for as long as the browser does, and an interrupt mustn't take the browser with it.
		return exec.CommandContext(context.WithoutCancel(ctx), "xdg-open", url).Start()
	}
}
