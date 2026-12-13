package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"

	"github.com/Digillect/meister/internal/cli"
)

var version = "dev"

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Println(version)
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	if err := cli.Run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "meister %s: %v\n", os.Args[1], err)
		os.Exit(1)
	}
}
