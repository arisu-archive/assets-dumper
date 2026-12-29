package resources

import (
	"fmt"
	"net/http"

	"github.com/arisu-archive/assets-dumper/internal/provider"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

// Option configures a resourceapi.Client created by NewClient.
type Option func(*config)

type config struct {
	httpClient *http.Client
}

// WithHTTPClient configures the HTTP client used by the created resourceapi.Client.
// If client is nil, the option is ignored and a default HTTP client is used.
func WithHTTPClient(client *http.Client) Option {
	return func(c *config) {
		if client != nil {
			c.httpClient = client
		}
	}
}

// NewClient constructs a stateless, concurrency-safe resourceapi.Client for server.
func NewClient(server resourceapi.Server, opts ...Option) (resourceapi.Client, error) {
	var cfg config
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	switch server {
	case resourceapi.ServerGlobal:
		return provider.NewGlobalClient(cfg.httpClient, provider.DefaultGlobalEndpoints()), nil
	case resourceapi.ServerJapan:
		return provider.NewJapanClient(cfg.httpClient, provider.DefaultJapanEndpoints()), nil
	default:
		return nil, fmt.Errorf("%w: unknown server %q", resourceapi.ErrInvalidServer, server)
	}
}
