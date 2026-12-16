// Command meteor-llm is an LLM proxy with guardrails and callbacks, compatible with LiteLLM's config.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/nonchan7720/meteor-llm/pkg/presentation/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := cli.Execute(ctx)
	stop()
	os.Exit(code)
}
