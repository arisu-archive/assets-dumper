package cli

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/spf13/cobra"

	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

type listOptions struct {
	server       string
	filter       string
	version      string
	patchVersion string
	asJSON       bool
}

func (a *app) newListCommand() *cobra.Command {
	var opts listOptions

	cmd := &cobra.Command{
		Aliases: []string{"ls"},
		Use:     "list",
		Short:   "List available assets from a server without downloading",
		Example: "assets-dumper ls -s jp -f 'TableBundles/*.zip'\n" +
			"assets-dumper list -s global --json",
		Args: cobra.NoArgs,
		RunE: a.runTimed("list", func(cobraCmd *cobra.Command, _ []string) error {
			return a.runList(cobraCmd, opts)
		}),
	}

	cmd.Flags().StringVarP(&opts.server, "server", "s", "", "server to list assets from (global|gl|japan|jp)")
	cmd.Flags().StringVarP(&opts.filter, "filter", "f", "**", "doublestar glob filter for asset paths")
	cmd.Flags().StringVar(&opts.version, "version", "", "optional game build version")
	cmd.Flags().StringVar(&opts.patchVersion, "patch", "", "optional patch version")
	cmd.Flags().BoolVar(&opts.asJSON, "json", false, "output asset metadata as a JSON array")
	markRequiredFlags(cmd, "server")

	return cmd
}

func (a *app) runList(cmd *cobra.Command, opts listOptions) error {
	ctx := cmd.Context()
	server := resourceapi.GetServer(opts.server)
	if !server.IsValid() {
		return fmt.Errorf("%w: %s", ErrInvalidServer, opts.server)
	}

	client, err := a.newClient(server)
	if err != nil {
		return fmt.Errorf("create client: %w", err)
	}

	rel, err := client.Resolve(ctx, resourceapi.Target{
		Version:      opts.version,
		PatchVersion: opts.patchVersion,
	})
	if err != nil {
		return fmt.Errorf("resolve release: %w", err)
	}

	files, err := rel.ListResources(ctx, opts.filter)
	if err != nil {
		return fmt.Errorf("list resources: %w", err)
	}

	sorted := make([]resourceapi.Resource, len(files))
	copy(sorted, files)
	slices.SortFunc(sorted, func(left, right resourceapi.Resource) int {
		return cmp.Compare(left.Path, right.Path)
	})

	if opts.asJSON {
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")
		if encErr := enc.Encode(sorted); encErr != nil {
			return fmt.Errorf("encode resource list JSON: %w", encErr)
		}
		return nil
	}

	out := cmd.OutOrStdout()
	for _, res := range sorted {
		if _, writeErr := fmt.Fprintln(out, res.Path); writeErr != nil {
			return fmt.Errorf("write resource path: %w", writeErr)
		}
	}
	return nil
}
