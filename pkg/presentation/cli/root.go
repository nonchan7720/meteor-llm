// Package cli is the meteor-llm command line. It is the composition root: it builds the
// infrastructure (config, guardrails, callbacks) and hands it to the use cases and handlers.
package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
	"github.com/nonchan7720/meteor-llm/pkg/shared/version"
)

// options are the flags every server command shares.
type options struct {
	configPath string
	host       string
	port       int
	logLevel   string
}

// NewRootCommand returns the meteor-llm command.
func NewRootCommand() *cobra.Command {
	root := &cobra.Command{
		Use:           "meteor-llm",
		Short:         "An LLM proxy with guardrails and callbacks, compatible with LiteLLM's config",
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       version.Version,
	}
	root.SetVersionTemplate(versionLine())
	root.AddCommand(newProxyCommand(), newGuardrailCommand(), newVersionCommand())
	return root
}

func (o *options) addFlags(cmd *cobra.Command) {
	cmd.Flags().StringVarP(&o.configPath, "config", "c", "", "config file (default $"+config.EnvConfigPath+")")
	cmd.Flags().StringVar(&o.host, "host", "0.0.0.0", "address to listen on")
	cmd.Flags().IntVar(&o.port, "port", 4000, "port to listen on")
	cmd.Flags().StringVar(&o.logLevel, "log-level", "info", "log level: debug, info, warn or error")
}

func (o *options) logger(cmd *cobra.Command) (*slog.Logger, error) {
	var level slog.Level
	if err := level.UnmarshalText([]byte(o.logLevel)); err != nil {
		return nil, fmt.Errorf("--log-level: %w", err)
	}
	return slog.New(slog.NewJSONHandler(cmd.ErrOrStderr(), &slog.HandlerOptions{Level: level})), nil
}

func (o *options) loadConfig(logger *slog.Logger) (*config.Config, error) {
	path := config.Path(o.configPath)
	if path == "" {
		return nil, errors.New("no config file: pass --config or set " + config.EnvConfigPath)
	}
	cfg, err := config.Load(path)
	if err != nil {
		return nil, err
	}
	if keys := cfg.UnsupportedKeys(); len(keys) > 0 {
		logger.Warn("config settings this proxy does not support are ignored", "keys", keys)
	}
	if len(cfg.MasterKeys()) == 0 {
		logger.Warn("no master key is set: every request is accepted. Set general_settings.master_key or " + config.EnvMasterKey)
	}
	return cfg, nil
}

// serve serves h on the configured address until ctx is done, then shuts down gracefully and runs
// cleanup.
func (o *options) serve(ctx context.Context, logger *slog.Logger, h http.Handler, cleanup func(context.Context) error) error {
	ln, err := net.Listen("tcp", net.JoinHostPort(o.host, strconv.Itoa(o.port)))
	if err != nil {
		return err
	}
	return serveListener(ctx, logger, ln, h, cleanup)
}

func serveListener(ctx context.Context, logger *slog.Logger, ln net.Listener, h http.Handler, cleanup func(context.Context) error) error {
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 30 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	logger.Info("listening", "addr", ln.Addr().String())

	var serveErr error
	select {
	case serveErr = <-errc:
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	err := errors.Join(srv.Shutdown(shutdownCtx), cleanup(shutdownCtx))
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		return errors.Join(serveErr, err)
	}
	return err
}

// Execute runs the command line and returns the exit code.
func Execute(ctx context.Context) int {
	if err := NewRootCommand().ExecuteContext(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "meteor-llm:", err)
		return 1
	}
	return 0
}
