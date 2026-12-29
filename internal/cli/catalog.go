package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/arisu-archive/assets-dumper/internal/atomicfile"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

type catalogOptions struct {
	server  string
	output  string
	version string
}

func (a *app) newCatalogCommand() *cobra.Command {
	var opts catalogOptions

	cmd := &cobra.Command{
		Aliases: []string{"c"},
		Use:     "catalog",
		Short:   "Retrieve the asset catalogs from a server",
		Example: "assets-dumper c -s jp -o ./output",
		Args:    cobra.NoArgs,
		RunE: a.runTimed("catalog", func(cobraCmd *cobra.Command, _ []string) error {
			return a.runCatalog(cobraCmd, opts)
		}),
	}

	cmd.Flags().StringVarP(&opts.server, "server", "s", "", "server to retrieve catalogs from (global|gl|japan|jp)")
	cmd.Flags().StringVarP(&opts.output, "output", "o", "", "directory to save catalog files")
	cmd.Flags().StringVar(&opts.version, "version", "", "optional game version override")
	cmd.Flags().StringVar(&opts.version, "ver", "", "optional game version override (alias)")
	markRequiredFlags(cmd, "server", "output")

	return cmd
}

func (a *app) runCatalog(cmd *cobra.Command, opts catalogOptions) error {
	ctx := cmd.Context()
	server := resourceapi.GetServer(opts.server)
	if !server.IsValid() {
		return fmt.Errorf("%w: %s", ErrInvalidServer, opts.server)
	}

	client, err := a.newClient(server)
	if err != nil {
		return fmt.Errorf("create client: %w", err)
	}

	rel, err := client.Resolve(ctx, resourceapi.Target{Version: opts.version})
	if err != nil {
		return fmt.Errorf("resolve release: %w", err)
	}

	root, err := atomicfile.OpenRoot(opts.output)
	if err != nil {
		return fmt.Errorf("open output directory: %w", err)
	}
	defer root.Close()

	bundles := []resourceapi.CatalogType{
		resourceapi.CatalogTypeTableBundle,
		resourceapi.CatalogTypeMediaResources,
		resourceapi.CatalogTypeBundleDownloadInfo,
	}

	for _, bundle := range bundles {
		cat, getErr := rel.GetCatalog(ctx, bundle)
		if getErr != nil {
			return fmt.Errorf("get catalog %s: %w", bundle, getErr)
		}
		if extErr := atomicfile.ValidateExtension(cat.Ext); extErr != nil {
			return fmt.Errorf("invalid catalog extension for %s: %w", bundle, extErr)
		}
		fileName := fmt.Sprintf("%s%s", bundle, cat.Ext)
		if writeErr := atomicfile.WriteBytes(root, fileName, cat.Data); writeErr != nil {
			return fmt.Errorf("write catalog %s: %w", fileName, writeErr)
		}
	}

	return nil
}
