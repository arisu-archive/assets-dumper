package catalog

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/arisu-archive/assets-dumper/cmd"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
	"github.com/arisu-archive/assets-dumper/pkg/resources"
)

// ClientFactory constructs a resource client for the requested server.
type ClientFactory func(server resourceapi.Server) (resourceapi.Client, error)

// Option configures a catalog command instance.
type Option func(*command)

// WithClientFactory overrides the default resource client constructor.
func WithClientFactory(factory ClientFactory) Option {
	return func(c *command) {
		if factory != nil {
			c.newClient = factory
		}
	}
}

type command struct {
	cmd       *cobra.Command
	opts      options
	newClient ClientFactory
}

type Command interface {
	Command() *cobra.Command
}

func (c *command) Command() *cobra.Command {
	return c.cmd
}

func NewCommand(opts ...Option) Command {
	c := &command{
		newClient: resources.NewClient,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}

	command := &cobra.Command{
		Aliases: []string{"c"},
		Use:     "catalog --server <jp|gl> --output <path>",
		Short:   "Retrieve the catalog of the assets",
		Example: "assets-dumper c -s jp -o ./output",
		Args:    cobra.NoArgs,
		RunE:    cmd.RunE("catalog", c.execute),
	}

	command.Flags().StringVarP(&c.opts.server, "server", "s", "", "server to retrieve the catalog from")
	command.Flags().StringVarP(&c.opts.output, "output", "o", "", "path to save the catalog")
	command.Flags().StringVarP(&c.opts.version, "version", "", "", "version to retrieve the catalog from")
	command.Flags().StringVarP(&c.opts.version, "ver", "", "", "version to retrieve the catalog from (alias)")
	if err := command.MarkFlagRequired("server"); err != nil {
		panic(err)
	}
	if err := command.MarkFlagRequired("output"); err != nil {
		panic(err)
	}
	c.cmd = command
	return c
}

func (c *command) execute(cobraCmd *cobra.Command, _ []string) error {
	ctx := cobraCmd.Context()
	s := resourceapi.GetServer(c.opts.server)
	if !s.IsValid() {
		return fmt.Errorf("invalid server: %s", c.opts.server)
	}

	client, err := c.newClient(s)
	if err != nil {
		return fmt.Errorf("failed to create client: %w", err)
	}
	versionedClient := client.WithVersion(c.opts.version)

	bundles := []resourceapi.CatalogType{
		resourceapi.CatalogTypeTableBundle,
		resourceapi.CatalogTypeMediaResources,
		resourceapi.CatalogTypeBundleDownloadInfo,
	}

	// Loop through all the bundles types.
	for _, bundle := range bundles {
		catalog, getErr := versionedClient.GetCatalog(ctx, bundle)
		if getErr != nil {
			return fmt.Errorf("failed to get resource: %w", getErr)
		}

		if writeErr := writeCatalogOutput(c.opts.output, bundle, catalog); writeErr != nil {
			return writeErr
		}
	}

	return nil
}

func writeCatalogOutput(outputDir string, bundle resourceapi.CatalogType, catalog any) error {
	ext, payload, err := encodeCatalogPayload(bundle, catalog)
	if err != nil {
		return err
	}

	// Dump the catalog to the output path.
	if makeErr := os.MkdirAll(outputDir, 0o755); makeErr != nil {
		return fmt.Errorf("failed to create output directory: %w", makeErr)
	}

	fullPath := filepath.Join(outputDir, fmt.Sprintf("%s%s", bundle, ext))
	return writeFileAtomic(outputDir, fullPath, payload)
}

func encodeCatalogPayload(bundle resourceapi.CatalogType, catalog any) (string, []byte, error) {
	switch raw := catalog.(type) {
	case resourceapi.RawCatalog:
		if err := validateCatalogExt(raw.Ext); err != nil {
			return "", nil, fmt.Errorf("invalid raw catalog extension for %s: %w", bundle, err)
		}
		return raw.Ext, raw.Data, nil
	case *resourceapi.RawCatalog:
		if raw == nil {
			return "", nil, fmt.Errorf("nil raw catalog for %s", bundle)
		}
		if err := validateCatalogExt(raw.Ext); err != nil {
			return "", nil, fmt.Errorf("invalid raw catalog extension for %s: %w", bundle, err)
		}
		return raw.Ext, raw.Data, nil
	default:
		payload, encodeErr := json.Marshal(catalog)
		if encodeErr != nil {
			return "", nil, fmt.Errorf("failed to marshal catalog: %w", encodeErr)
		}
		return ".json", payload, nil
	}
}

func validateCatalogExt(ext string) error {
	if ext == "" || ext == "." || !strings.HasPrefix(ext, ".") {
		return fmt.Errorf("extension %q must start with a dot", ext)
	}
	if strings.ContainsAny(ext, `/\`+"\x00") || strings.Contains(ext, "..") {
		return fmt.Errorf("extension %q contains unsafe characters", ext)
	}
	return nil
}

func writeFileAtomic(dir, targetPath string, payload []byte) error {
	tmpFile, err := os.CreateTemp(dir, ".catalog-*.tmp")
	if err != nil {
		return fmt.Errorf("failed to create temporary catalog file: %w", err)
	}
	tmpPath := tmpFile.Name()
	closed := false
	committed := false
	defer func() {
		if !closed {
			_ = tmpFile.Close()
		}
		if !committed {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, writeErr := tmpFile.Write(payload); writeErr != nil {
		return fmt.Errorf("failed to write catalog: %w", writeErr)
	}
	closed = true
	if closeErr := tmpFile.Close(); closeErr != nil {
		return fmt.Errorf("failed to close catalog: %w", closeErr)
	}
	if renameErr := os.Rename(tmpPath, targetPath); renameErr != nil {
		return fmt.Errorf("failed to commit catalog: %w", renameErr)
	}
	committed = true
	return nil
}
