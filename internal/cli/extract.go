package cli

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/arisu-archive/assets-dumper/pkg/extractor"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
	"github.com/arisu-archive/assets-dumper/pkg/resources"
)

type extractOptions struct {
	server      string
	inputPath   string
	outputPath  string
	key         string
	keyStdin    bool
	catalogPath string
}

func (a *app) newExtractCommand() *cobra.Command {
	var opts extractOptions

	cmd := &cobra.Command{
		Aliases: []string{"x"},
		Use:     "extract",
		Short:   "Extract encrypted assets from a file or directory",
		Example: "assets-dumper x -i ./input -o ./output -s global\n" +
			"assets-dumper x -i ./TableBundles -o ./output -s japan --catalog ./TableBundles/TableCatalog.bytes",
		Args: cobra.NoArgs,
		RunE: a.runTimed("extract", func(cobraCmd *cobra.Command, _ []string) error {
			return a.runExtract(cobraCmd, opts)
		}),
	}

	cmd.Flags().StringVarP(&opts.server, "server", "s", "", "server schema set (global|gl|japan|jp)")
	cmd.Flags().StringVarP(&opts.inputPath, "input", "i", "", "path to encrypted input file or directory")
	cmd.Flags().StringVarP(&opts.outputPath, "output", "o", "", "directory to write extracted assets")
	cmd.Flags().StringVarP(
		&opts.key,
		"key",
		"k",
		"",
		"base64-encoded SQLCipher database key (prefer --key-stdin to avoid exposing keys in argv)",
	)
	cmd.Flags().BoolVar(
		&opts.keyStdin,
		"key-stdin",
		false,
		"read base64-encoded SQLCipher database key from stdin",
	)
	cmd.Flags().StringVar(
		&opts.catalogPath,
		"catalog",
		"",
		"path to TableCatalog.bytes for streaming rawdata extraction (mutually exclusive with --key and --key-stdin)",
	)
	markRequiredFlags(cmd, "input", "output", "server")

	return cmd
}

func (a *app) runExtract(cmd *cobra.Command, opts extractOptions) error {
	ctx := cmd.Context()
	server, extOpts, err := resolveExtractOptions(cmd, opts)
	if err != nil {
		return err
	}

	client := a.newExtractor(server, extOpts...)
	if extractErr := client.Extract(ctx, opts.inputPath, opts.outputPath); extractErr != nil {
		return fmt.Errorf("extract assets: %w", extractErr)
	}
	return nil
}

func resolveExtractOptions(
	cmd *cobra.Command,
	opts extractOptions,
) (resourceapi.Server, []extractor.Option, error) {
	catalogChanged := cmd.Flags().Changed("catalog")
	keyChanged := cmd.Flags().Changed("key")

	if (catalogChanged || opts.catalogPath != "") && (keyChanged || opts.key != "" || opts.keyStdin) {
		return resourceapi.ServerUnknown, nil, ErrConflictingCatalogFlags
	}
	if catalogChanged && strings.TrimSpace(opts.catalogPath) == "" {
		return resourceapi.ServerUnknown, nil, ErrInvalidCatalogPath
	}
	if strings.TrimSpace(opts.inputPath) == "" {
		return resourceapi.ServerUnknown, nil, ErrInvalidInputPath
	}
	if strings.TrimSpace(opts.outputPath) == "" {
		return resourceapi.ServerUnknown, nil, ErrInvalidOutputPath
	}

	server := resourceapi.GetServer(opts.server)
	if !server.IsValid() {
		return resourceapi.ServerUnknown, nil, fmt.Errorf("%w: %s", ErrInvalidServer, opts.server)
	}

	if opts.catalogPath != "" {
		catalogData, readErr := os.ReadFile(opts.catalogPath)
		if readErr != nil {
			return resourceapi.ServerUnknown, nil, fmt.Errorf("read table catalog: %w", readErr)
		}
		archives, parseErr := resources.ParseTableCatalog(server, catalogData)
		if parseErr != nil {
			return resourceapi.ServerUnknown, nil, fmt.Errorf("parse table catalog: %w", parseErr)
		}
		return server, []extractor.Option{extractor.WithCatalog(archives)}, nil
	}

	key, keyErr := parseSQLCipherKey(cmd, opts.key, opts.keyStdin)
	if keyErr != nil {
		return resourceapi.ServerUnknown, nil, keyErr
	}
	if len(key) > 0 {
		return server, []extractor.Option{extractor.WithKey(key)}, nil
	}
	return server, nil, nil
}
