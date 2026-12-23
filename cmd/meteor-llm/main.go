// Command meteor-llm is an LLM proxy with guardrails and callbacks, compatible with LiteLLM's config.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/nonchan7720/meteor-llm/pkg/presentation/cli"
	"github.com/nonchan7720/meteor-llm/pkg/shared/safego"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	safego.Go(func() {
		// once the first signal starts the shutdown, a second one ends the process at once
		<-ctx.Done()
		stop()
	})
	code := cli.Execute(ctx)
	stop()
	os.Exit(code)
}
