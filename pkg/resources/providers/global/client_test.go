package global_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/go-resty/resty/v2"
	"github.com/onsi/gomega/ghttp"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
	"github.com/arisu-archive/assets-dumper/pkg/resources/providers/global"
	"github.com/arisu-archive/assets-dumper/pkg/resources/providers/shared"
)

// Define a custom RoundTripper for url redirects.
type RoundTripFunc func(*http.Request) (*http.Response, error)

func (f RoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

var _ = Describe("Global Client", func() {
	var (
		server *ghttp.Server
		client *global.Client
		ctx    context.Context
	)

	BeforeEach(func() {
		server = ghttp.NewServer()
		// Don't set the base URL - instead intercept all requests
		restyClient := resty.New()

		// Use the transport proxy pattern to redirect requests to our test server
		originalTransport := http.DefaultTransport
		restyClient.SetTransport(RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			// Rewrite URLs to go to our test server
			origURL := req.URL.String()

			// Handle global.GetVersionURL
			if strings.Contains(origURL, "version.txt") {
				req.URL.Scheme = "http"
				req.URL.Host = strings.TrimPrefix(server.URL(), "http://")
				req.URL.Path = "/com.nexon.bluearchive/version.txt"
			}

			// Handle global.VersionCheckURL
			if strings.Contains(origURL, "version-check") {
				req.URL.Scheme = "http"
				req.URL.Host = strings.TrimPrefix(server.URL(), "http://")
				req.URL.Path = "/patch/v1.1/version-check"
			}

			// Handle resource requests
			if strings.Contains(origURL, "images/") {
				req.URL.Scheme = "http"
				req.URL.Host = strings.TrimPrefix(server.URL(), "http://")
				// Keep the original path
			}

			return originalTransport.RoundTrip(req)
		}),
		)

		client = global.NewClient(restyClient)
		ctx = context.Background()
	})

	AfterEach(func() {
		server.Close()
	})

	Describe("GetVersion", func() {
		It("should retrieve version successfully", func() {
			server.AppendHandlers(
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/com.nexon.bluearchive/version.txt"),
					ghttp.RespondWith(http.StatusOK, "1.2.3"),
				),
			)

			version, err := client.GetLatestVersion(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(version).To(Equal("1.2.3"))
		})

		It("should handle error conditions", func() {
			server.AppendHandlers(
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/com.nexon.bluearchive/version.txt"),
					ghttp.RespondWith(http.StatusInternalServerError, "Server Error"),
				),
			)

			_, err := client.GetLatestVersion(ctx)
			Expect(err).To(HaveOccurred())
		})
	})

	Describe("GetResources", func() {
		It("should filter resources correctly", func() {
			// Mock version check response
			versionCheckResponse := global.VersionCheckResponse{
				APIVersion:         "1.1",
				LatestBuildVersion: "1.2.3",
				Patch: global.Patch{
					PatchVersion: 123,
					ResourcePath: server.URL() + "/resources.json",
					BdiffPath: []map[string]string{
						{
							"122": server.URL() + "/122/bdiff-data.json",
						},
					},
				},
			}
			versionCheckJSON, _ := json.Marshal(versionCheckResponse)

			// Mock resource data
			resourceData := global.ResourceData{
				Resources: []global.Resource{
					{ResourcePath: "images/icon1.png", ResourceSize: 100},
					{ResourcePath: "images/icon2.png", ResourceSize: 200},
					{ResourcePath: "audio/sound1.mp3", ResourceSize: 300},
				},
			}
			resourceJSON, _ := json.Marshal(resourceData)

			// Set up server responses
			server.AppendHandlers(
				// Version check
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/com.nexon.bluearchive/version.txt"),
					ghttp.RespondWith(http.StatusOK, "1.2.3"),
				),
				// Version check API call
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("POST", "/patch/v1.1/version-check"),
					ghttp.RespondWith(http.StatusOK, string(versionCheckJSON)),
				),
				// Resources list
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/resources.json"),
					ghttp.RespondWith(http.StatusOK, string(resourceJSON)),
				),
			)

			// Get resources with a filter that matches only images
			resources, err := client.ListResources(ctx, "images/**")
			Expect(err).NotTo(HaveOccurred())
			Expect(resources).To(HaveLen(2))
			Expect(resources).To(ContainElements(
				resourceapi.Resource{Path: "images/icon1.png", Size: 100},
				resourceapi.Resource{Path: "images/icon2.png", Size: 200},
			))
		})
	})

	Describe("GetResource", func() {
		It("should download resource correctly", func() {
			// Mock version check response
			versionCheckResponse := global.VersionCheckResponse{
				APIVersion:         "1.1",
				LatestBuildVersion: "1.2.3",
				Patch: global.Patch{
					PatchVersion: 123,
					ResourcePath: server.URL() + "/resources.json",
					BdiffPath: []map[string]string{
						{
							"122": server.URL() + "/122/bdiff-data.json",
						},
					},
				},
			}
			versionCheckJSON, _ := json.Marshal(versionCheckResponse)

			// Resource content
			resourceContent := []byte("resource data")

			// Set up server responses
			server.AppendHandlers(
				// Version check
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/com.nexon.bluearchive/version.txt"),
					ghttp.RespondWith(http.StatusOK, "1.2.3"),
				),
				// Version check API call
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("POST", "/patch/v1.1/version-check"),
					ghttp.RespondWith(http.StatusOK, string(versionCheckJSON)),
				),
				// Resource download
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/images/icon1.png"),
					ghttp.RespondWith(http.StatusOK, resourceContent),
				),
			)

			reader, size, err := client.DownloadResource(ctx, "images/icon1.png")
			Expect(err).NotTo(HaveOccurred())
			Expect(size).To(Equal(int64(len(resourceContent))))
			data, err := io.ReadAll(reader)
			Expect(err).NotTo(HaveOccurred())
			Expect(data).To(Equal(resourceContent))
		})
	})

	Describe("DownloadPatch", func() {
		It("should download patch correctly", func() {
			// Mock version check response
			versionCheckResponse := global.VersionCheckResponse{
				APIVersion:         "1.1",
				LatestBuildVersion: "1.2.3",
				Patch: global.Patch{
					PatchVersion: 123,
					ResourcePath: server.URL() + "/resources.json",
					BdiffPath: []map[string]string{
						{
							"122": server.URL() + "/122/bdiff-data.json",
						},
					},
				},
			}
			versionCheckJSON, _ := json.Marshal(versionCheckResponse)

			// Resource content
			resourceContent := []byte("resource data")

			// Set up server responses
			server.AppendHandlers(
				// Version check
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/com.nexon.bluearchive/version.txt"),
					ghttp.RespondWith(http.StatusOK, "1.2.3"),
				),
				// Version check API call
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("POST", "/patch/v1.1/version-check"),
					ghttp.RespondWith(http.StatusOK, string(versionCheckJSON)),
				),
				// Resource download
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/122/images/icon1.png"),
					ghttp.RespondWith(http.StatusOK, resourceContent),
				),
			)

			reader, size, err := client.DownloadPatch(ctx, "images/icon1.png")
			Expect(err).NotTo(HaveOccurred())
			Expect(size).To(Equal(int64(len(resourceContent))))
			data, err := io.ReadAll(reader)
			Expect(err).NotTo(HaveOccurred())
			Expect(data).To(Equal(resourceContent))
		})
	})

	Describe("Pinned Patch Version", func() {
		It("should succeed when pinned patch version matches server patch version", func() {
			versionCheckResponse := global.VersionCheckResponse{
				APIVersion:         "1.1",
				LatestBuildVersion: "1.2.3",
				Patch: global.Patch{
					PatchVersion: 123,
					ResourcePath: server.URL() + "/v123/resources.json",
				},
			}
			versionCheckJSON, err := json.Marshal(versionCheckResponse)
			Expect(err).NotTo(HaveOccurred())

			resourceContent := []byte("pinned resource data")

			server.AppendHandlers(
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("POST", "/patch/v1.1/version-check"),
					ghttp.RespondWith(http.StatusOK, string(versionCheckJSON)),
				),
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/v123/images/icon1.png"),
					ghttp.RespondWith(http.StatusOK, resourceContent),
				),
			)

			pinnedClient := client.WithVersion("1.2.3").WithPatchVersion("123")
			reader, size, err := pinnedClient.DownloadResource(ctx, "images/icon1.png")
			Expect(err).NotTo(HaveOccurred())
			defer reader.Close()
			Expect(size).To(Equal(int64(len(resourceContent))))
			data, err := io.ReadAll(reader)
			Expect(err).NotTo(HaveOccurred())
			Expect(data).To(Equal(resourceContent))
		})

		It("should return an error and keep resourceURI empty when pinned patch version mismatches", func() {
			driftedResp := global.VersionCheckResponse{
				APIVersion:         "1.1",
				LatestBuildVersion: "1.2.3",
				Patch: global.Patch{
					PatchVersion: 124,
					ResourcePath: server.URL() + "/v124/resources.json",
				},
			}
			driftedJSON, err := json.Marshal(driftedResp)
			Expect(err).NotTo(HaveOccurred())

			matchingResp := global.VersionCheckResponse{
				APIVersion:         "1.1",
				LatestBuildVersion: "1.2.3",
				Patch: global.Patch{
					PatchVersion: 123,
					ResourcePath: server.URL() + "/v123/resources.json",
				},
			}
			matchingJSON, err := json.Marshal(matchingResp)
			Expect(err).NotTo(HaveOccurred())

			resourceContent := []byte("recovered resource data")

			server.AppendHandlers(
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("POST", "/patch/v1.1/version-check"),
					ghttp.RespondWith(http.StatusOK, string(driftedJSON)),
				),
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("POST", "/patch/v1.1/version-check"),
					ghttp.RespondWith(http.StatusOK, string(matchingJSON)),
				),
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/v123/images/icon1.png"),
					ghttp.RespondWith(http.StatusOK, resourceContent),
				),
			)

			pinnedClient := client.WithVersion("1.2.3").WithPatchVersion("123")
			reader, size, err := pinnedClient.DownloadResource(ctx, "images/icon1.png")
			Expect(err).To(MatchError(shared.ErrPatchVersionNotFound))
			Expect(err.Error()).To(ContainSubstring("requested 123, got 124"))
			Expect(reader).To(BeNil())
			Expect(size).To(Equal(int64(0)))
			Expect(server.ReceivedRequests()).To(HaveLen(1))

			// A subsequent call must re-run version-check, proving resourceURI was left empty.
			reader, size, err = pinnedClient.DownloadResource(ctx, "images/icon1.png")
			Expect(err).NotTo(HaveOccurred())
			defer reader.Close()
			Expect(size).To(Equal(int64(len(resourceContent))))
			data, err := io.ReadAll(reader)
			Expect(err).NotTo(HaveOccurred())
			Expect(data).To(Equal(resourceContent))
			Expect(server.ReceivedRequests()).To(HaveLen(3))
		})

		It("should succeed when patch version is unpinned", func() {
			versionCheckResponse := global.VersionCheckResponse{
				APIVersion:         "1.1",
				LatestBuildVersion: "1.2.3",
				Patch: global.Patch{
					PatchVersion: 124,
					ResourcePath: server.URL() + "/v124/resources.json",
				},
			}
			versionCheckJSON, err := json.Marshal(versionCheckResponse)
			Expect(err).NotTo(HaveOccurred())

			resourceContent := []byte("unpinned resource data")

			server.AppendHandlers(
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("POST", "/patch/v1.1/version-check"),
					ghttp.RespondWith(http.StatusOK, string(versionCheckJSON)),
				),
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/v124/images/icon1.png"),
					ghttp.RespondWith(http.StatusOK, resourceContent),
				),
			)

			unpinnedClient := client.WithVersion("1.2.3")
			reader, size, err := unpinnedClient.DownloadResource(ctx, "images/icon1.png")
			Expect(err).NotTo(HaveOccurred())
			defer reader.Close()
			Expect(size).To(Equal(int64(len(resourceContent))))
			data, err := io.ReadAll(reader)
			Expect(err).NotTo(HaveOccurred())
			Expect(data).To(Equal(resourceContent))
		})
	})
})
