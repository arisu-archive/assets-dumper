package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

// DefaultHTTPClient returns hc if non-nil, otherwise a fresh default http.Client.
func DefaultHTTPClient(hc *http.Client) *http.Client {
	if hc != nil {
		return hc
	}
	return &http.Client{}
}

// GetBytes performs an HTTP GET request to targetURL and returns the full response body.
// Non-200 responses return a wrapped *resourceapi.HTTPStatusError.
func GetBytes(ctx context.Context, hc *http.Client, targetURL, targetLabel string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("create GET request for %s: %w", targetLabel, err)
	}

	resp, err := DefaultHTTPClient(hc).Do(req)
	if err != nil {
		return nil, fmt.Errorf("request %s: %w", targetLabel, err)
	}
	defer resp.Body.Close()

	if statusErr := checkStatus(resp.StatusCode, targetLabel); statusErr != nil {
		return nil, statusErr
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response for %s: %w", targetLabel, err)
	}
	return body, nil
}

// GetStream performs an HTTP GET request to targetURL and returns the streaming
// response body alongside its declared Content-Length (-1 if unknown).
// Non-200 responses close the body and return a wrapped *resourceapi.HTTPStatusError.
func GetStream(ctx context.Context, hc *http.Client, targetURL, targetLabel string) (io.ReadCloser, int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, http.NoBody)
	if err != nil {
		return nil, 0, fmt.Errorf("create GET request for %s: %w", targetLabel, err)
	}

	resp, err := DefaultHTTPClient(hc).Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("request %s: %w", targetLabel, err)
	}

	if statusErr := checkStatus(resp.StatusCode, targetLabel); statusErr != nil {
		_ = resp.Body.Close()
		return nil, 0, statusErr
	}
	return resp.Body, resp.ContentLength, nil
}

// PostJSONRequest holds parameters for PostJSON.
type PostJSONRequest struct {
	URL     string
	Headers map[string]string
	Payload any
}

// PostJSON marshals req.Payload as JSON and sends an HTTP POST request with req.Headers.
// Non-200 responses return a wrapped *resourceapi.HTTPStatusError.
func PostJSON(ctx context.Context, hc *http.Client, req PostJSONRequest) ([]byte, error) {
	encoded, err := json.Marshal(req.Payload)
	if err != nil {
		return nil, fmt.Errorf("marshal POST payload for %s: %w", req.URL, err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, req.URL, bytes.NewReader(encoded))
	if err != nil {
		return nil, fmt.Errorf("create POST request for %s: %w", req.URL, err)
	}
	for k, v := range req.Headers {
		httpReq.Header.Set(k, v)
	}

	resp, err := DefaultHTTPClient(hc).Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("POST %s: %w", req.URL, err)
	}
	defer resp.Body.Close()

	if statusErr := checkStatus(resp.StatusCode, req.URL); statusErr != nil {
		return nil, statusErr
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read POST response from %s: %w", req.URL, err)
	}
	return body, nil
}

func checkStatus(statusCode int, target string) error {
	if statusCode == http.StatusOK {
		return nil
	}
	return &resourceapi.HTTPStatusError{
		StatusCode: statusCode,
		Target:     target,
	}
}

// MarshalJSONCatalog marshals value as JSON into a resourceapi.Catalog.
func MarshalJSONCatalog(catalogType resourceapi.CatalogType, value any) (resourceapi.Catalog, error) {
	if !catalogType.IsValid() {
		return resourceapi.Catalog{}, fmt.Errorf("unknown catalog type: %s", catalogType)
	}
	if value == nil {
		return resourceapi.Catalog{}, errors.New("cannot marshal nil catalog value")
	}
	data, err := json.Marshal(value)
	if err != nil {
		return resourceapi.Catalog{}, fmt.Errorf("marshal %s catalog: %w", catalogType, err)
	}
	return resourceapi.Catalog{
		Type: catalogType,
		Ext:  ".json",
		Data: data,
	}, nil
}
