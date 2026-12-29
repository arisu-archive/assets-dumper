package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/arisu-archive/assets-dumper/pkg/packer"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

type packOptions struct {
	server     string
	basePath   string
	inputPath  string
	outputPath string
	key        string
	keyStdin   bool
	asJSON     bool
}

func (a *app) newPackCommand() *cobra.Command {
	var opts packOptions

	cmd := &cobra.Command{
		Aliases: []string{"p"},
		Use:     "pack",
		Short:   "Pack edited JSON tables into a base encrypted ZIP or ExcelDB database",
		Example: "assets-dumper pack -s global -b ./base/Excel.zip -i ./edited -o ./out/Excel.zip\n" +
			"printf '%s\\n' \"$KEY_B64\" | assets-dumper p -s jp -b ./base/ExcelDB.db -i ./edited " +
			"-o ./out/ExcelDB.db --key-stdin --json",
		Args: cobra.NoArgs,
		RunE: a.runTimed("pack", func(cobraCmd *cobra.Command, _ []string) error {
			return a.runPack(cobraCmd, opts)
		}),
	}

	cmd.Flags().StringVarP(&opts.server, "server", "s", "", "server schema set (global|gl|japan|jp)")
	cmd.Flags().StringVarP(&opts.basePath, "base", "b", "", "path to original base .zip or ExcelDB.db file")
	cmd.Flags().StringVarP(&opts.inputPath, "input", "i", "", "path to edited JSON file or directory")
	cmd.Flags().StringVarP(
		&opts.outputPath,
		"output",
		"o",
		"",
		"output file path (for encrypted ZIPs, filename must match --base)",
	)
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
	cmd.Flags().BoolVar(&opts.asJSON, "json", false, "output pack summary and digests as JSON")
	markRequiredFlags(cmd, "server", "base", "input", "output")

	return cmd
}

func (a *app) runPack(cmd *cobra.Command, opts packOptions) error {
	ctx := cmd.Context()
	if strings.TrimSpace(opts.basePath) == "" {
		return ErrInvalidBasePath
	}
	if strings.TrimSpace(opts.inputPath) == "" {
		return ErrInvalidInputPath
	}
	if strings.TrimSpace(opts.outputPath) == "" {
		return ErrInvalidOutputPath
	}

	server := resourceapi.GetServer(opts.server)
	if !server.IsValid() {
		return fmt.Errorf("%w: %s", ErrInvalidServer, opts.server)
	}

	key, err := parseSQLCipherKey(cmd, opts.key, opts.keyStdin)
	if err != nil {
		return err
	}

	res, err := a.pack(ctx, packer.Request{
		Server:     server,
		BasePath:   opts.basePath,
		InputPath:  opts.inputPath,
		OutputPath: opts.outputPath,
		Key:        key,
	})
	if err != nil {
		return fmt.Errorf("pack assets: %w", err)
	}

	return writePackResult(cmd.OutOrStdout(), res, opts.asJSON)
}

func writePackResult(out io.Writer, res packer.Result, asJSON bool) error {
	if res.Modified == nil {
		res.Modified = []string{}
	}
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			return fmt.Errorf("encode pack result JSON: %w", err)
		}
		return nil
	}

	modifiedSummary := "none (0)"
	if len(res.Modified) > 0 {
		modifiedSummary = fmt.Sprintf("%s (%d)", strings.Join(res.Modified, ", "), len(res.Modified))
	}
	_, err := fmt.Fprintf(
		out,
		"Output:    %s\nModified:  %s\nUnchanged: %d\nSize:      %d\nCRC32:     %d (%s)\nMD5:       %s\n",
		res.OutputPath,
		modifiedSummary,
		res.Unchanged,
		res.Size,
		res.CRC32,
		res.CRC32Hex,
		res.MD5,
	)
	if err != nil {
		return fmt.Errorf("write pack summary: %w", err)
	}
	return nil
}
