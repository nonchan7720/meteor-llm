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
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/librarylog"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/logseal"
	"github.com/nonchan7720/meteor-llm/pkg/shared/safego"
	"github.com/nonchan7720/meteor-llm/pkg/shared/version"
)

// options are the flags every server command shares.
type options struct {
	configPath string
	host       string
	port       int
	logLevel   string
	// sealer encrypts the texts of the log; it has no key until the config is loaded
	sealer logseal.Sealer
	// config is the one loaded, whose secrets the command's error must not quote
	config *config.Config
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
	root.AddCommand(newProxyCommand(), newGuardrailCommand(), newCostWorkerCommand(), newDecryptLogCommand(), newVersionCommand())
	return root
}

// addFlags gives a server command its flags, and hides the secrets its error quotes.
func (o *options) addFlags(cmd *cobra.Command) {
	run := cmd.RunE
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		err := run(cmd, args)
		if o.config != nil {
			err = o.config.HideSecrets(err)
		}
		return err
	}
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
	logger := slog.New(logseal.NewHandler(slog.NewJSONHandler(cmd.ErrOrStderr(), &slog.HandlerOptions{Level: level}), &o.sealer))
	// what is logged without a logger at hand (a request's internal error) goes the same way, as what the
	// libraries print does
	slog.SetDefault(logger)
	librarylog.SendTo(logger)
	return logger, nil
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
	o.config = cfg
	secret, warning := cfg.SealingKey()
	o.sealer.SetSecret(secret)
	if warning != "" {
		logger.Warn(warning)
	}
	if secret == "" {
		logger.Warn("neither LITELLM_SALT_KEY nor a master key is set: the texts of the calls are left out of the log, as there is no key to encrypt them with")
	}
	warnOfUnsupported(logger, cfg.UnsupportedKeys())
	warning, err = cfg.CheckMasterKey()
	if err != nil {
		return nil, err
	}
	if warning != "" {
		logger.Warn(warning)
	}
	return cfg, nil
}

// serve serves h on the configured address until ctx is done, then shuts down gracefully and runs
// cleanup.
func (o *options) serve(ctx context.Context, logger *slog.Logger, h http.Handler, cleanup func(context.Context) error) error {
	ln, err := net.Listen("tcp", net.JoinHostPort(o.host, strconv.Itoa(o.port)))
	if err != nil {
		// what was made for the server (the key database, the callbacks) is released all the same
		return errors.Join(err, runCleanup(ctx, cleanup))
	}
	if err := serveListener(ctx, logger, ln, h, cleanup); err != nil {
		logger.Error("the server did not stop cleanly", "error", err)
		return &stopError{err: err}
	}
	return nil
}

// stopError is the failure of a server that had served calls: it is printed without its text, which may quote
// one. The log has that, encrypted.
type stopError struct{ err error }

func (*stopError) Error() string { return "the server did not stop cleanly: its log says why" }

func (e *stopError) Unwrap() error { return e.err }

// shutdownGrace is how long a shutdown waits for the requests in flight, and then how long the
// cleanup has (each its own: a slow request does not take the cleanup's time).
var shutdownGrace = 30 * time.Second

func runCleanup(ctx context.Context, cleanup func(context.Context) error) error {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownGrace)
	defer cancel()
	return cleanup(cleanupCtx)
}

func serveListener(ctx context.Context, logger *slog.Logger, ln net.Listener, h http.Handler, cleanup func(context.Context) error) error {
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 30 * time.Second}
	errc := make(chan error, 1)
	safego.Go(func() { errc <- srv.Serve(ln) })
	logger.Info("listening", "addr", ln.Addr().String())

	var serveErr error
	select {
	case serveErr = <-errc:
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownGrace)
	defer cancel()
	err := srv.Shutdown(shutdownCtx)
	if err != nil {
		// requests still running past the grace period (a stream that does not end) are cut
		logger.Warn("requests still running at shutdown are cut", "error", err)
		err = errors.Join(err, srv.Close())
	}
	err = errors.Join(err, runCleanup(ctx, cleanup))
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		return errors.Join(serveErr, err)
	}
	return err
}

// Execute runs the command line and returns the exit code.
func Execute(ctx context.Context) int {
	// what is logged before a command has set up its log, a panic say, is no more readable
	slog.SetDefault(slog.New(logseal.NewHandler(slog.NewJSONHandler(os.Stderr, nil), &logseal.Sealer{})))
	defer safego.Guard()
	if err := NewRootCommand().ExecuteContext(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "meteor-llm:", err)
		return 1
	}
	return 0
}

// warnOfUnsupported logs the names of the settings that are ignored, encrypted: a key may be written in the place of one.
func warnOfUnsupported(logger *slog.Logger, names []string) {
	if len(names) > 0 {
		logger.Warn("config settings this proxy does not support are ignored", "count", len(names), "names", names)
	}
}
