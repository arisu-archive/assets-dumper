package extract

import (
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/arisu-archive/assets-dumper/cmd"
	"github.com/arisu-archive/assets-dumper/pkg/extractor"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
	"github.com/arisu-archive/assets-dumper/pkg/resources"
)

const maxKeyStdinBytes = 4096

type command struct {
	cmd  *cobra.Command
	opts options
}

type Command interface {
	Command() *cobra.Command
}

func (c *command) Command() *cobra.Command {
	return c.cmd
}

func NewCommand() Command {
	e := &command{}
	command := &cobra.Command{
		Aliases: []string{"x"},
		Use:     "extract --input <path> --output <path> --server <server>",
		Short:   "Extract the encrypted assets from the input path",
		Example: "assets-dumper x -i ./input -o ./output -s global\n" +
			"assets-dumper x -i ./TableBundles -o ./output -s japan --catalog ./TableBundles/TableCatalog.bytes",
		Args: cobra.NoArgs,
		RunE: cmd.RunE("extract", e.execute),
	}

	command.Flags().StringVarP(&e.opts.server, "server", "s", "", "server to extract assets from")
	command.Flags().StringVarP(&e.opts.inputPath, "input", "i", "", "path to the encrypted assets")
	command.Flags().StringVarP(&e.opts.outputPath, "output", "o", "", "path to save the decrypted assets")
	command.Flags().StringVarP(
		&e.opts.key, "key", "k", "",
		"sqlcipher database key (base64-encoded; prefer --key-stdin to avoid exposing keys in argv)",
	)
	command.Flags().BoolVar(
		&e.opts.keyStdin, "key-stdin", false,
		"read base64-encoded sqlcipher database key from stdin",
	)
	command.Flags().StringVar(
		&e.opts.catalogPath, "catalog", "",
		"path to TableCatalog.bytes for streaming rawdata extraction (mutually exclusive with --key and --key-stdin)",
	)
	if err := command.MarkFlagRequired("input"); err != nil {
		panic(err)
	}
	if err := command.MarkFlagRequired("output"); err != nil {
		panic(err)
	}
	if err := command.MarkFlagRequired("server"); err != nil {
		panic(err)
	}

	e.cmd = command

	return e
}

func (c *command) execute(cobraCmd *cobra.Command, _ []string) error {
	ctx := cobraCmd.Context()
	if flagErr := c.validateFlagConflicts(cobraCmd); flagErr != nil {
		return fmt.Errorf("invalid options: %w", flagErr)
	}
	if err := c.opts.Validate(); err != nil {
		return fmt.Errorf("invalid options: %w", err)
	}

	s := resourceapi.GetServer(c.opts.server)
	if !s.IsValid() {
		return fmt.Errorf("invalid server: %s", c.opts.server)
	}

	opts, err := c.extractorOptions(cobraCmd, s)
	if err != nil {
		return err
	}

	client := extractor.New(s, opts...)
	if extractErr := client.Extract(ctx, c.opts.inputPath, c.opts.outputPath); extractErr != nil {
		return fmt.Errorf("failed to extract assets: %w", extractErr)
	}

	return nil
}

func (c *command) validateFlagConflicts(cobraCmd *cobra.Command) error {
	catalogChanged := cobraCmd.Flags().Changed("catalog")
	keyChanged := cobraCmd.Flags().Changed("key")

	if (catalogChanged || c.opts.catalogPath != "") && (keyChanged || c.opts.key != "" || c.opts.keyStdin) {
		return ErrConflictingCatalogFlags
	}
	if catalogChanged && strings.TrimSpace(c.opts.catalogPath) == "" {
		return ErrInvalidCatalogPath
	}
	if keyChanged && c.opts.keyStdin {
		return ErrConflictingKeyFlags
	}
	return nil
}

func (c *command) extractorOptions(cobraCmd *cobra.Command, server resourceapi.Server) ([]extractor.Option, error) {
	if c.opts.catalogPath != "" {
		catalogData, readErr := os.ReadFile(c.opts.catalogPath)
		if readErr != nil {
			return nil, fmt.Errorf("failed to read table catalog: %w", readErr)
		}
		archives, parseErr := resources.ParseTableCatalog(server, catalogData)
		if parseErr != nil {
			return nil, fmt.Errorf("failed to parse table catalog: %w", parseErr)
		}
		return []extractor.Option{extractor.WithCatalog(archives)}, nil
	}
	if c.opts.keyStdin {
		key, err := readKeyFromStdin(cobraCmd.InOrStdin())
		if err != nil {
			return nil, fmt.Errorf("invalid key from stdin: %w", err)
		}
		return []extractor.Option{extractor.WithKey(key)}, nil
	}
	if c.opts.key != "" {
		key, err := base64.StdEncoding.DecodeString(c.opts.key)
		if err != nil || len(key) == 0 {
			return nil, ErrInvalidKey
		}
		return []extractor.Option{extractor.WithKey(key)}, nil
	}
	return nil, nil
}

func readKeyFromStdin(r io.Reader) ([]byte, error) {
	if r == nil {
		return nil, ErrInvalidKey
	}
	raw, err := io.ReadAll(io.LimitReader(r, maxKeyStdinBytes+1))
	if err != nil {
		return nil, fmt.Errorf("failed to read key from stdin: %w", err)
	}
	if len(raw) > maxKeyStdinBytes {
		return nil, ErrInvalidKey
	}
	line := strings.TrimRight(string(raw), "\r\n")
	if line == "" || strings.ContainsAny(line, "\r\n") {
		return nil, ErrInvalidKey
	}
	decoded, decErr := base64.StdEncoding.DecodeString(line)
	if decErr != nil || len(decoded) == 0 {
		return nil, ErrInvalidKey
	}
	return decoded, nil
}
