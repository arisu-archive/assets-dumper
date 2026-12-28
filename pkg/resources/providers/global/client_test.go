package global_test

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/go-resty/resty/v2"
	"github.com/onsi/gomega/ghttp"

	"github.com/arisu-archive/memorypack-go/v2"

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
		server      *ghttp.Server
		restyClient *resty.Client
		client      *global.Client
		ctx         context.Context
	)

	BeforeEach(func() {
		server = ghttp.NewServer()
		// Don't set the base URL - instead intercept all requests
		restyClient = resty.New()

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

	Describe("HTTP status, short body, and glob handling", func() {
		setupVersionCheck := func() {
			versionCheckJSON, err := json.Marshal(global.VersionCheckResponse{
				APIVersion:         "1.1",
				LatestBuildVersion: "1.2.3",
				Patch: global.Patch{
					PatchVersion: 123,
					ResourcePath: server.URL() + "/v123/resources.json",
					BdiffPath: []map[string]string{
						{"123": server.URL() + "/v123/bdiff.json"},
					},
				},
			})
			Expect(err).NotTo(HaveOccurred())
			server.AppendHandlers(
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("POST", "/patch/v1.1/version-check"),
					ghttp.RespondWith(http.StatusOK, string(versionCheckJSON)),
				),
			)
		}

		It("should return ErrResourceNotFound on HTTP 403 and 404 in DownloadResource", func() {
			setupVersionCheck()
			server.AppendHandlers(
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/v123/missing.zip"),
					ghttp.RespondWith(http.StatusForbidden, "Forbidden"),
				),
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/v123/gone.zip"),
					ghttp.RespondWith(http.StatusNotFound, "Not Found"),
				),
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/v123/broken.zip"),
					ghttp.RespondWith(http.StatusInternalServerError, "Oops"),
				),
			)

			c := client.WithVersion("1.2.3")
			reader, size, err := c.DownloadResource(ctx, "missing.zip")
			Expect(err).To(MatchError(shared.ErrResourceNotFound))
			Expect(reader).To(BeNil())
			Expect(size).To(Equal(int64(0)))

			reader, size, err = c.DownloadResource(ctx, "gone.zip")
			Expect(err).To(MatchError(shared.ErrResourceNotFound))
			Expect(reader).To(BeNil())
			Expect(size).To(Equal(int64(0)))

			reader, size, err = c.DownloadResource(ctx, "broken.zip")
			Expect(err).To(HaveOccurred())
			Expect(err).NotTo(MatchError(shared.ErrResourceNotFound))
			Expect(reader).To(BeNil())
			Expect(size).To(Equal(int64(0)))
		})

		It("should handle short bodies without panicking and reject non-200 in DownloadResourceToFile", func() {
			// Tighten response body slice capacity to len(b) so any unbounded b[:100]
			// slice would panic immediately.
			restyClient.OnAfterResponse(func(_ *resty.Client, r *resty.Response) error {
				b := r.Body()
				r.SetBody(b[:len(b):len(b)])
				return nil
			})

			setupVersionCheck()
			server.AppendHandlers(
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/v123/short.bin"),
					ghttp.RespondWith(http.StatusOK, "hi"),
				),
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/v123/empty.bin"),
					ghttp.RespondWith(http.StatusOK, ""),
				),
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/v123/forbidden.bin"),
					ghttp.RespondWith(http.StatusForbidden, "no"),
				),
			)

			client.WithVersion("1.2.3")
			body, err := client.DownloadResourceToFile(ctx, "short.bin")
			Expect(err).NotTo(HaveOccurred())
			Expect(body).To(Equal([]byte("hi")))

			body, err = client.DownloadResourceToFile(ctx, "empty.bin")
			Expect(err).NotTo(HaveOccurred())
			Expect(body).To(BeEmpty())

			body, err = client.DownloadResourceToFile(ctx, "forbidden.bin")
			Expect(err).To(MatchError(shared.ErrResourceNotFound))
			Expect(body).To(BeNil())
		})

		It("should reject non-200 version-check responses such as 202 and 206", func() {
			validBody, err := json.Marshal(global.VersionCheckResponse{
				APIVersion:         "1.1",
				LatestBuildVersion: "1.2.3",
				Patch: global.Patch{
					PatchVersion: 123,
					ResourcePath: server.URL() + "/v123/resources.json",
				},
			})
			Expect(err).NotTo(HaveOccurred())

			for _, status := range []int{http.StatusAccepted, http.StatusPartialContent} {
				server.AppendHandlers(
					ghttp.CombineHandlers(
						ghttp.VerifyRequest("POST", "/patch/v1.1/version-check"),
						ghttp.RespondWith(status, string(validBody)),
					),
				)

				_, listErr := client.WithVersion("1.2.3").ListResources(ctx, "**")
				Expect(listErr).To(HaveOccurred())
				Expect(listErr.Error()).To(ContainSubstring("unexpected status"))
			}
			// Must never proceed to fetch resources.json.
			Expect(server.ReceivedRequests()).To(HaveLen(2))
		})

		It("should return ErrPatchVersionNotFound instead of panicking when bdiff_path is empty", func() {
			versionCheckJSON, err := json.Marshal(global.VersionCheckResponse{
				APIVersion:         "1.1",
				LatestBuildVersion: "1.2.3",
				Patch: global.Patch{
					PatchVersion: 123,
					ResourcePath: server.URL() + "/v123/resources.json",
					BdiffPath:    nil,
				},
			})
			Expect(err).NotTo(HaveOccurred())

			server.AppendHandlers(
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("POST", "/patch/v1.1/version-check"),
					ghttp.RespondWith(http.StatusOK, string(versionCheckJSON)),
				),
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("POST", "/patch/v1.1/version-check"),
					ghttp.RespondWith(http.StatusOK, string(versionCheckJSON)),
				),
			)

			c := client.WithVersion("1.2.3")
			_, err = c.ListPatches(ctx, "**")
			Expect(err).To(MatchError(shared.ErrPatchVersionNotFound))

			reader, size, err := c.DownloadPatch(ctx, "images/icon1.png")
			Expect(err).To(MatchError(shared.ErrPatchVersionNotFound))
			Expect(reader).To(BeNil())
			Expect(size).To(Equal(int64(0)))
		})

		It("should fetch the patch manifest URL in ListPatches while keeping base URI for DownloadPatch", func() {
			versionCheckJSON, err := json.Marshal(global.VersionCheckResponse{
				APIVersion:         "1.1",
				LatestBuildVersion: "1.2.3",
				Patch: global.Patch{
					PatchVersion: 123,
					ResourcePath: server.URL() + "/v123/resources.json",
					BdiffPath: []map[string]string{
						{"122": server.URL() + "/122/bdiff-data.json"},
					},
				},
			})
			Expect(err).NotTo(HaveOccurred())

			patchManifestJSON, err := json.Marshal(global.ResourceData{
				Resources: []global.Resource{
					{ResourcePath: "images/icon1.png", ResourceSize: 10, ResourceHash: "abc"},
					{ResourcePath: "audio/bgm.mp3", ResourceSize: 20, ResourceHash: "def"},
				},
			})
			Expect(err).NotTo(HaveOccurred())

			server.AppendHandlers(
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("POST", "/patch/v1.1/version-check"),
					ghttp.RespondWith(http.StatusOK, string(versionCheckJSON)),
				),
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/122/bdiff-data.json"),
					ghttp.RespondWith(http.StatusOK, string(patchManifestJSON)),
				),
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("POST", "/patch/v1.1/version-check"),
					ghttp.RespondWith(http.StatusOK, string(versionCheckJSON)),
				),
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/122/images/icon1.png"),
					ghttp.RespondWith(http.StatusOK, "patch-data"),
				),
			)

			c := client.WithVersion("1.2.3").WithPatchVersion("122")
			patches, err := c.ListPatches(ctx, "images/**")
			Expect(err).NotTo(HaveOccurred())
			Expect(patches).To(Equal([]resourceapi.Resource{
				{Path: "images/icon1.png", Size: 10, Hash: "abc"},
			}))

			reader, size, err := c.DownloadPatch(ctx, "images/icon1.png")
			Expect(err).NotTo(HaveOccurred())
			defer reader.Close()
			Expect(size).To(Equal(int64(10)))
			data, err := io.ReadAll(reader)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(data)).To(Equal("patch-data"))
		})

		It("should keep using selected bdiff key across ListPatches and DownloadPatch when unpinned", func() {
			versionCheckJSON, err := json.Marshal(global.VersionCheckResponse{
				APIVersion:         "1.1",
				LatestBuildVersion: "1.2.3",
				Patch: global.Patch{
					PatchVersion: 7,
					ResourcePath: server.URL() + "/v7/resources.json",
					BdiffPath: []map[string]string{
						{"6": server.URL() + "/v6/bdiff-data.json"},
					},
				},
			})
			Expect(err).NotTo(HaveOccurred())

			patchManifestJSON, err := json.Marshal(global.ResourceData{
				Resources: []global.Resource{
					{ResourcePath: "images/icon1.png", ResourceSize: 10, ResourceHash: "abc"},
				},
			})
			Expect(err).NotTo(HaveOccurred())

			server.AppendHandlers(
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("POST", "/patch/v1.1/version-check"),
					ghttp.RespondWith(http.StatusOK, string(versionCheckJSON)),
				),
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/v6/bdiff-data.json"),
					ghttp.RespondWith(http.StatusOK, string(patchManifestJSON)),
				),
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("POST", "/patch/v1.1/version-check"),
					ghttp.RespondWith(http.StatusOK, string(versionCheckJSON)),
				),
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/v6/images/icon1.png"),
					ghttp.RespondWith(http.StatusOK, "patch-data"),
				),
			)

			c := client.WithVersion("1.2.3")
			patches, err := c.ListPatches(ctx, "images/**")
			Expect(err).NotTo(HaveOccurred())
			Expect(patches).To(Equal([]resourceapi.Resource{
				{Path: "images/icon1.png", Size: 10, Hash: "abc"},
			}))

			reader, size, err := c.DownloadPatch(ctx, "images/icon1.png")
			Expect(err).NotTo(HaveOccurred())
			defer reader.Close()
			Expect(size).To(Equal(int64(10)))
			data, err := io.ReadAll(reader)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(data)).To(Equal("patch-data"))
		})

		It("should skip leading empty bdiff_path maps and select a later usable entry when unpinned", func() {
			versionCheckJSON, err := json.Marshal(global.VersionCheckResponse{
				APIVersion:         "1.1",
				LatestBuildVersion: "1.2.3",
				Patch: global.Patch{
					PatchVersion: 7,
					ResourcePath: server.URL() + "/v7/resources.json",
					BdiffPath: []map[string]string{
						{},
						{"7": server.URL() + "/v7/bdiff-data.json"},
					},
				},
			})
			Expect(err).NotTo(HaveOccurred())

			patchManifestJSON, err := json.Marshal(global.ResourceData{
				Resources: []global.Resource{
					{ResourcePath: "images/icon1.png", ResourceSize: 10, ResourceHash: "abc"},
				},
			})
			Expect(err).NotTo(HaveOccurred())

			server.AppendHandlers(
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("POST", "/patch/v1.1/version-check"),
					ghttp.RespondWith(http.StatusOK, string(versionCheckJSON)),
				),
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/v7/bdiff-data.json"),
					ghttp.RespondWith(http.StatusOK, string(patchManifestJSON)),
				),
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("POST", "/patch/v1.1/version-check"),
					ghttp.RespondWith(http.StatusOK, string(versionCheckJSON)),
				),
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/v7/images/icon1.png"),
					ghttp.RespondWith(http.StatusOK, "patch-v7"),
				),
			)

			c := client.WithVersion("1.2.3")
			patches, err := c.ListPatches(ctx, "images/**")
			Expect(err).NotTo(HaveOccurred())
			Expect(patches).To(Equal([]resourceapi.Resource{
				{Path: "images/icon1.png", Size: 10, Hash: "abc"},
			}))

			reader, size, err := c.DownloadPatch(ctx, "images/icon1.png")
			Expect(err).NotTo(HaveOccurred())
			defer reader.Close()
			Expect(size).To(Equal(int64(8)))
			data, err := io.ReadAll(reader)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(data)).To(Equal("patch-v7"))
		})

		It("should return an error for invalid glob in ListResources and ListPatches", func() {
			_, err := client.ListResources(ctx, "[invalid")
			Expect(err).To(MatchError(doublestar.ErrBadPattern))

			_, err = client.ListPatches(ctx, "[invalid")
			Expect(err).To(MatchError(doublestar.ErrBadPattern))

			Expect(server.ReceivedRequests()).To(BeEmpty())
		})
	})

	Describe("4-field TableBundle MemoryPack wire order and Archives", func() {
		// Encode using an independent wire struct matching C# TableBundle.cs positional order:
		// (0) Path string, (1) Crc int64, (2) IsPrologue bool, (3) Includes []string.
		It("should deserialize 4-field TableBundle wire bytes and produce region-neutral Archives", func() {
			type wireBundle struct {
				Field0Path       string
				Field1Crc        int64
				Field2IsPrologue bool
				Field3Includes   []string
			}
			type wireCatalog struct {
				TableBundles map[string]wireBundle
				Catalog      map[string]wireBundle
			}

			raw, err := memorypack.Serialize(&wireCatalog{
				TableBundles: map[string]wireBundle{
					"hod.zip": {
						Field0Path:       "hod.zip",
						Field1Crc:        0x007beaac,
						Field2IsPrologue: true,
						Field3Includes:   []string{"rawdata/ground/grid/hod.bytes"},
					},
				},
				Catalog: map[string]wireBundle{},
			})
			Expect(err).NotTo(HaveOccurred())

			parsed, err := global.ParseTableCatalog(raw)
			Expect(err).NotTo(HaveOccurred())
			Expect(parsed.TableBundles).To(HaveKey("hod.zip"))
			bundle := parsed.TableBundles["hod.zip"]
			Expect(bundle.Path).To(Equal("hod.zip"))
			Expect(bundle.Crc).To(Equal(int64(0x007beaac)))
			Expect(bundle.IsPrologue).To(BeTrue())
			Expect(bundle.Includes).To(Equal([]string{"rawdata/ground/grid/hod.bytes"}))

			archives, err := parsed.Archives()
			Expect(err).NotTo(HaveOccurred())
			Expect(archives).To(Equal([]resourceapi.Archive{
				{
					Name:     "hod.zip",
					CRC32:    0x007beaac,
					Includes: []string{"rawdata/ground/grid/hod.bytes"},
				},
			}))
		})

		It("should reject empty, truncated, or out-of-range CRC TableCatalog inputs", func() {
			_, err := global.ParseTableCatalog(nil)
			Expect(err).To(HaveOccurred())

			_, err = global.ParseTableCatalog([]byte{0x02, 0x01})
			Expect(err).To(HaveOccurred())

			tc := &global.TableCatalog{
				TableBundles: map[string]global.TableBundle{
					"bad.zip": {Path: "bad.zip", Crc: -5},
				},
			}
			_, err = tc.Archives()
			Expect(err).To(HaveOccurred())
		})

		It("should coalesce identical duplicate aliases and reject conflicting duplicates across maps", func() {
			identical := &global.TableCatalog{
				TableBundles: map[string]global.TableBundle{
					"hod": {
						Path:     "hod.zip",
						Crc:      0x007beaac,
						Includes: []string{"rawdata/ground/grid/hod.bytes"},
					},
				},
				Catalog: map[string]global.TableBundle{
					"hod_alias": {
						Path:     "hod.zip",
						Crc:      0x007beaac,
						Includes: []string{"rawdata/ground/grid/hod.bytes"},
					},
				},
			}
			archives, err := identical.Archives()
			Expect(err).NotTo(HaveOccurred())
			Expect(archives).To(Equal([]resourceapi.Archive{
				{
					Name:     "hod.zip",
					CRC32:    0x007beaac,
					Includes: []string{"rawdata/ground/grid/hod.bytes"},
				},
			}))

			conflictCRC := &global.TableCatalog{
				TableBundles: map[string]global.TableBundle{
					"hod": {
						Path:     "hod.zip",
						Crc:      0x007beaac,
						Includes: []string{"rawdata/ground/grid/hod.bytes"},
					},
				},
				Catalog: map[string]global.TableBundle{
					"hod_conflict": {
						Path:     "hod.zip",
						Crc:      0xdeadbeef,
						Includes: []string{"rawdata/ground/grid/hod.bytes"},
					},
				},
			}
			_, err = conflictCRC.Archives()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("conflicting duplicate"))

			conflictIncludes := &global.TableCatalog{
				TableBundles: map[string]global.TableBundle{
					"a": {
						Path:     "hod.zip",
						Crc:      0x007beaac,
						Includes: []string{"rawdata/ground/grid/hod.bytes"},
					},
					"b": {
						Path:     "hod.zip",
						Crc:      0x007beaac,
						Includes: []string{"rawdata/ground/stage/bytes/hod.bytes"},
					},
				},
			}
			_, err = conflictIncludes.Archives()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("conflicting duplicate"))
		})
	})

	Describe("GetCatalog BundleDownloadInfo manifest selection", func() {
		setupManifest := func(resources []global.Resource) {
			versionCheckJSON, err := json.Marshal(global.VersionCheckResponse{
				APIVersion:         "1.1",
				LatestBuildVersion: "1.96.484093",
				Patch: global.Patch{
					PatchVersion: 1823,
					ResourcePath: server.URL() + "/v1823/resource_data.json",
				},
			})
			Expect(err).NotTo(HaveOccurred())

			manifestJSON, err := json.Marshal(global.ResourceData{Resources: resources})
			Expect(err).NotTo(HaveOccurred())

			server.AppendHandlers(
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("POST", "/patch/v1.1/version-check"),
					ghttp.RespondWith(http.StatusOK, string(versionCheckJSON)),
				),
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/v1823/resource_data.json"),
					ghttp.RespondWith(http.StatusOK, string(manifestJSON)),
				),
			)
		}

		It("should download and verify catalog_Android.bytes and return RawCatalog", func() {
			payload := []byte("binary-addressables-catalog-bytes")
			sum := md5.Sum(payload)
			expectedMD5 := hex.EncodeToString(sum[:])

			setupManifest([]global.Resource{
				{
					ResourcePath: "Catalog/Android/catalog_Android.bytes",
					ResourceSize: int64(len(payload)),
					ResourceHash: expectedMD5,
				},
			})
			server.AppendHandlers(
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/v1823/Catalog/Android/catalog_Android.bytes"),
					ghttp.RespondWith(http.StatusOK, payload),
				),
			)

			result, err := client.WithVersion("1.96.484093").GetCatalog(ctx, resourceapi.CatalogTypeBundleDownloadInfo)
			Expect(err).NotTo(HaveOccurred())
			rawCat, ok := result.(resourceapi.RawCatalog)
			Expect(ok).To(BeTrue())
			Expect(rawCat).To(Equal(resourceapi.RawCatalog{
				Ext:  ".bytes",
				Data: payload,
			}))
		})

		It("should reject catalog_Android.bytes when size mismatches manifest", func() {
			payload := []byte("truncated")
			sum := md5.Sum(payload)

			setupManifest([]global.Resource{
				{
					ResourcePath: "Catalog/Android/catalog_Android.bytes",
					ResourceSize: int64(len(payload) + 10),
					ResourceHash: hex.EncodeToString(sum[:]),
				},
			})
			server.AppendHandlers(
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/v1823/Catalog/Android/catalog_Android.bytes"),
					ghttp.RespondWith(http.StatusOK, payload),
				),
			)

			_, err := client.WithVersion("1.96.484093").GetCatalog(ctx, resourceapi.CatalogTypeBundleDownloadInfo)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("size mismatch"))
		})

		It("should reject catalog_Android.bytes when MD5 mismatches manifest", func() {
			payload := []byte("corrupted-bytes")

			setupManifest([]global.Resource{
				{
					ResourcePath: "Catalog/Android/catalog_Android.bytes",
					ResourceSize: int64(len(payload)),
					ResourceHash: "00000000000000000000000000000000",
				},
			})
			server.AppendHandlers(
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/v1823/Catalog/Android/catalog_Android.bytes"),
					ghttp.RespondWith(http.StatusOK, payload),
				),
			)

			_, err := client.WithVersion("1.96.484093").GetCatalog(ctx, resourceapi.CatalogTypeBundleDownloadInfo)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("md5 mismatch"))
		})

		It("should download and unmarshal catalog_Android.json when declared in manifest", func() {
			jsonPayload := `{"m_LocatorId":"AddressablesMainContentCatalog"}`
			setupManifest([]global.Resource{
				{
					ResourcePath: "Catalog/Android/catalog_Android.json",
					ResourceSize: int64(len(jsonPayload)),
				},
			})
			server.AppendHandlers(
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/v1823/Catalog/Android/catalog_Android.json"),
					ghttp.RespondWith(http.StatusOK, jsonPayload),
				),
			)

			result, err := client.WithVersion("1.96.484093").GetCatalog(ctx, resourceapi.CatalogTypeBundleDownloadInfo)
			Expect(err).NotTo(HaveOccurred())
			ptr, ok := result.(*any)
			Expect(ok).To(BeTrue())
			Expect(*ptr).To(HaveKeyWithValue("m_LocatorId", "AddressablesMainContentCatalog"))
		})

		It("should return ErrResourceNotFound when manifest declares neither json nor bytes catalog", func() {
			setupManifest([]global.Resource{
				{ResourcePath: "Preload/TableBundles/Excel.zip", ResourceSize: 10},
			})

			_, err := client.WithVersion("1.96.484093").GetCatalog(ctx, resourceapi.CatalogTypeBundleDownloadInfo)
			Expect(err).To(MatchError(shared.ErrResourceNotFound))
		})
	})
})
