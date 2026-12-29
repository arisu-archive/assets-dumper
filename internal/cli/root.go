package cli

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/arisu-archive/assets-dumper/pkg/extractor"
	"github.com/arisu-archive/assets-dumper/pkg/packer"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
	"github.com/arisu-archive/assets-dumper/pkg/resources"
)

const maxKeyStdinBytes = 4096

// ClientFactory constructs a resourceapi.Client for a service region.
type ClientFactory func(server resourceapi.Server) (resourceapi.Client, error)

// ExtractorFactory constructs an extractor.Client for a service region and options.
type ExtractorFactory func(server resourceapi.Server, opts ...extractor.Option) extractor.Client

// PackFunc executes a base-preserving pack operation.
type PackFunc func(ctx context.Context, req packer.Request) (packer.Result, error)

// Config configures the CLI root command, I/O streams, and injectable dependencies.
type Config struct {
	Version      string
	In           io.Reader
	Out          io.Writer
	Err          io.Writer
	Args         []string
	NewClient    ClientFactory
	NewExtractor ExtractorFactory
	Pack         PackFunc
}

type app struct {
	newClient        ClientFactory
	newExtractor     ExtractorFactory
	pack             PackFunc
	verbose          bool
	logger           *slog.Logger
	setDefaultLogger bool
	prevLogger       *slog.Logger
	replacedLogger   bool
}

// Execute runs the CLI with OS interrupt and SIGTERM cancellation via signal.NotifyContext
// and returns the process exit code (0 on success, 1 on failure).
func Execute(cfg Config) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, stop)

	return runCLI(ctx, cfg, true)
}

// ExecuteContext runs the CLI with the provided context and returns the process exit code
// without mutating process-global logger state, making it safe for concurrent tests.
func ExecuteContext(ctx context.Context, cfg Config) int {
	return runCLI(ctx, cfg, false)
}

func runCLI(ctx context.Context, cfg Config, setDefaultLogger bool) int {
	rootCmd, instance := buildRootCommand(cfg, setDefaultLogger)
	defer instance.restoreDefaultLogger()

	if cfg.Args != nil {
		rootCmd.SetArgs(cfg.Args)
	}

	if err := rootCmd.ExecuteContext(ctx); err != nil {
		instance.logger.ErrorContext(ctx, "assets-dumper failed", slog.Any("error", err))
		return 1
	}
	return 0
}

// NewRootCommand constructs a fresh Cobra root command tree wired with cfg.
// Each invocation produces an independent command tree suitable for isolated tests.
func NewRootCommand(cfg Config) *cobra.Command {
	rootCmd, _ := buildRootCommand(cfg, false)
	return rootCmd
}

func buildRootCommand(cfg Config, setDefaultLogger bool) (*cobra.Command, *app) {
	inStream := cfg.In
	if inStream == nil {
		inStream = os.Stdin
	}
	outStream := cfg.Out
	if outStream == nil {
		outStream = os.Stdout
	}
	errStream := cfg.Err
	if errStream == nil {
		errStream = os.Stderr
	}

	newClient := cfg.NewClient
	if newClient == nil {
		newClient = func(server resourceapi.Server) (resourceapi.Client, error) {
			return resources.NewClient(server)
		}
	}
	newExtractor := cfg.NewExtractor
	if newExtractor == nil {
		newExtractor = extractor.New
	}
	packFn := cfg.Pack
	if packFn == nil {
		packFn = packer.Pack
	}

	instance := &app{
		newClient:        newClient,
		newExtractor:     newExtractor,
		pack:             packFn,
		logger:           newStderrLogger(errStream, false),
		setDefaultLogger: setDefaultLogger,
	}

	rootCmd := &cobra.Command{
		Use:   "assets-dumper",
		Short: "Download, inspect, extract, and pack Blue Archive assets",
		Long: "assets-dumper is a CLI tool for inspecting, downloading, extracting, " +
			"and repacking Blue Archive game assets across Global and Japan servers.",
		Example:           "assets-dumper download --server global --output ./assets",
		Version:           cfg.Version,
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: cobra.NoFileCompletions,
		CompletionOptions: cobra.CompletionOptions{
			DisableDefaultCmd: true,
		},
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			instance.configureLogging(cmd)
			return nil
		},
	}

	rootCmd.PersistentFlags().BoolVarP(
		&instance.verbose,
		"verbose",
		"v",
		false,
		"enable verbose debug logging to stderr",
	)
	rootCmd.AddCommand(
		instance.newVersionCommand(),
		instance.newCatalogCommand(),
		instance.newListCommand(),
		instance.newDownloadCommand(),
		instance.newExtractCommand(),
		instance.newPackCommand(),
	)
	rootCmd.SetIn(inStream)
	rootCmd.SetOut(outStream)
	rootCmd.SetErr(errStream)

	return rootCmd, instance
}

func (a *app) configureLogging(cmd *cobra.Command) {
	a.logger = newStderrLogger(cmd.ErrOrStderr(), a.verbose)
	if a.setDefaultLogger {
		a.prevLogger = slog.Default()
		a.replacedLogger = true
		slog.SetDefault(a.logger)
	}
	if a.verbose {
		a.logger.DebugContext(cmd.Context(), "verbose mode enabled")
	}
}

func (a *app) restoreDefaultLogger() {
	if a.replacedLogger && a.prevLogger != nil {
		slog.SetDefault(a.prevLogger)
		a.replacedLogger = false
	}
}

func (a *app) runTimed(
	verb string,
	fn func(cmd *cobra.Command, args []string) error,
) func(cmd *cobra.Command, args []string) error {
	return func(cmd *cobra.Command, args []string) (err error) {
		start := time.Now()
		ctx := context.Background()
		if cmd != nil && cmd.Context() != nil {
			ctx = cmd.Context()
		}
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("%s failed after %s: %v", verb, time.Since(start).Truncate(time.Second), r)
			}
		}()

		if err = fn(cmd, args); err != nil {
			return fmt.Errorf("%s failed after %s: %w", verb, time.Since(start).Truncate(time.Second), err)
		}
		a.logger.InfoContext(ctx, fmt.Sprintf("%s completed after %s", verb, time.Since(start).Truncate(time.Second)))
		return nil
	}
}

func newStderrLogger(w io.Writer, verbose bool) *slog.Logger {
	level := slog.LevelInfo
	if verbose {
		level = slog.LevelDebug
	}
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: level}))
}

func parseSQLCipherKey(cmd *cobra.Command, keyFlag string, keyStdin bool) ([]byte, error) {
	keyChanged := cmd.Flags().Changed("key")
	if (keyChanged || keyFlag != "") && keyStdin {
		return nil, ErrConflictingKeyFlags
	}
	if keyStdin {
		key, err := readKeyFromStdin(cmd.Context(), cmd.InOrStdin())
		if err != nil {
			return nil, fmt.Errorf("invalid key from stdin: %w", err)
		}
		return key, nil
	}
	if keyFlag != "" {
		return decodeBase64Key(keyFlag)
	}
	return nil, nil
}

type readDeadliner interface {
	SetReadDeadline(t time.Time) error
}

type stdinReadResult struct {
	data []byte
	err  error
}

func readKeyFromStdin(ctx context.Context, r io.Reader) ([]byte, error) {
	if r == nil {
		return nil, ErrInvalidKey
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("read key from stdin: %w", err)
	}

	if rd, ok := r.(readDeadliner); ok {
		stop := context.AfterFunc(ctx, func() {
			_ = rd.SetReadDeadline(time.Now())
		})
		defer stop()
	}

	done := make(chan stdinReadResult, 1)
	go func() {
		raw, err := io.ReadAll(io.LimitReader(r, maxKeyStdinBytes+1))
		done <- stdinReadResult{data: raw, err: err}
	}()

	var res stdinReadResult
	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("read key from stdin: %w", ctx.Err())
	case res = <-done:
	}

	if res.err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("read key from stdin: %w", ctxErr)
		}
		return nil, fmt.Errorf("read key from stdin: %w", res.err)
	}
	if len(res.data) > maxKeyStdinBytes {
		return nil, ErrInvalidKey
	}
	line := strings.TrimRight(string(res.data), "\r\n")
	if line == "" || strings.ContainsAny(line, "\r\n") {
		return nil, ErrInvalidKey
	}
	return decodeBase64Key(line)
}

func decodeBase64Key(encoded string) ([]byte, error) {
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(decoded) == 0 {
		return nil, ErrInvalidKey
	}
	return decoded, nil
}

func markRequiredFlags(cmd *cobra.Command, names ...string) {
	for _, name := range names {
		if err := cmd.MarkFlagRequired(name); err != nil {
			panic(err)
		}
	}
}
