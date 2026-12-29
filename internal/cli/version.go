package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

type versionOptions struct {
	server       string
	withoutPatch bool
}

func (a *app) newVersionCommand() *cobra.Command {
	var opts versionOptions

	cmd := &cobra.Command{
		Aliases: []string{"v", "ver"},
		Use:     "version",
		Short:   "Check the latest game and patch version",
		Example: "assets-dumper version --server global\n" +
			"assets-dumper v -s jp --without-patch",
		Args: cobra.NoArgs,
		RunE: a.runTimed("version", func(cobraCmd *cobra.Command, _ []string) error {
			return a.runVersion(cobraCmd, opts)
		}),
	}

	cmd.Flags().StringVarP(&opts.server, "server", "s", "", "server to check the version from (global|gl|japan|jp)")
	cmd.Flags().BoolVar(
		&opts.withoutPatch,
		"without-patch",
		false,
		"omit patch version without querying patch metadata",
	)
	markRequiredFlags(cmd, "server")

	return cmd
}

func (a *app) runVersion(cmd *cobra.Command, opts versionOptions) error {
	ctx := cmd.Context()
	server := resourceapi.GetServer(opts.server)
	if !server.IsValid() {
		return fmt.Errorf("%w: %s", ErrInvalidServer, opts.server)
	}

	client, err := a.newClient(server)
	if err != nil {
		return fmt.Errorf("create client: %w", err)
	}

	var buildVersion, patchVersion string
	if opts.withoutPatch {
		buildVersion, err = client.LatestVersion(ctx)
		if err != nil {
			return fmt.Errorf("get latest version: %w", err)
		}
		a.logger.InfoContext(ctx, "latest version", "version", buildVersion)
	} else {
		rel, resolveErr := client.Resolve(ctx, resourceapi.Target{})
		if resolveErr != nil {
			return fmt.Errorf("resolve latest release: %w", resolveErr)
		}
		buildVersion = rel.Version()
		patchVersion = rel.PatchVersion()
		a.logger.InfoContext(ctx, "latest release", "version", buildVersion, "patch", patchVersion)
	}

	if _, writeErr := fmt.Fprintf(cmd.OutOrStdout(), "%s-%s\n", buildVersion, patchVersion); writeErr != nil {
		return fmt.Errorf("write version output: %w", writeErr)
	}
	return nil
}
