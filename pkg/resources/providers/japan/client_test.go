package japan_test

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/go-resty/resty/v2"
	"github.com/onsi/gomega/ghttp"

	"github.com/arisu-archive/memorypack-go/v2"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
	"github.com/arisu-archive/assets-dumper/pkg/resources/providers/japan"
	"github.com/arisu-archive/assets-dumper/pkg/resources/providers/shared"
)

// Define a custom RoundTripper for url redirects.
type RoundTripFunc func(*http.Request) (*http.Response, error)

func (f RoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

var _ = Describe("Japan Client", func() {
	var (
		server *ghttp.Server
		client *japan.Client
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

			// Handle japan version URLs
			if strings.Contains(origURL, "version.txt") {
				req.URL.Scheme = "http"
				req.URL.Host = strings.TrimPrefix(server.URL(), "http://")
				req.URL.Path = "/com.YostarJP.BlueArchive/version.txt"
			}

			// Handle version check URL
			if strings.Contains(origURL, "master-version-check") {
				req.URL.Scheme = "http"
				req.URL.Host = strings.TrimPrefix(server.URL(), "http://")
				req.URL.Path = "/master-version-check"
			}

			// Handle resource requests
			if strings.Contains(origURL, "images/") || strings.Contains(origURL, "MediaResources/") {
				req.URL.Scheme = "http"
				req.URL.Host = strings.TrimPrefix(server.URL(), "http://")
			}

			// Handle assets URL
			if strings.Contains(origURL, "GameMainConfig.json") {
				req.URL.Scheme = "http"
				req.URL.Host = strings.TrimPrefix(server.URL(), "http://")
			}

			resp, respErr := originalTransport.RoundTrip(req)
			return resp, respErr
		}))

		client = japan.NewClient(restyClient)
		ctx = context.Background()
	})

	AfterEach(func() {
		server.Close()
	})

	Describe("GetVersion", func() {
		It("should retrieve version successfully", func() {
			server.AppendHandlers(
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/com.YostarJP.BlueArchive/version.txt"),
					ghttp.RespondWith(http.StatusOK, " 1.2.3\n"),
				),
			)

			version, err := client.GetLatestVersion(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(version).To(Equal("1.2.3"))
		})

		It("should handle error conditions", func() {
			server.AppendHandlers(
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/com.YostarJP.BlueArchive/version.txt"),
					ghttp.RespondWith(http.StatusInternalServerError, "Server Error"),
				),
			)

			_, err := client.GetLatestVersion(ctx)
			Expect(err).To(HaveOccurred())
		})

		It("should reject invalid version body", func() {
			server.AppendHandlers(
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/com.YostarJP.BlueArchive/version.txt"),
					ghttp.RespondWith(http.StatusOK, "<html>not found</html>"),
				),
			)

			_, err := client.GetLatestVersion(ctx)
			Expect(err).To(HaveOccurred())
		})
	})

	Describe("GetResource", func() {
		It("should download resource correctly", func() {
			// Mock version check response
			serverInfoData := japan.ServerInfoData{
				ServerInfoDataURL: server.URL() + "/serverinfo.json",
			}
			serverInfoJSON, _ := json.Marshal(serverInfoData)

			versionCheckResponse := japan.VersionCheckResponse{
				ConnectionGroups: []japan.ConnectionGroup{
					{
						OverrideConnectionGroups: []japan.OverrideConnectionGroup{
							{Name: "Test1"},
							{Name: "Test2", AddressablesCatalogURLRoot: server.URL() + "/resources"},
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
					ghttp.VerifyRequest("GET", "/com.YostarJP.BlueArchive/version.txt"),
					ghttp.RespondWith(http.StatusOK, "1.2.3"),
				),
				// Assets URL
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/com.YostarJP.BlueArchive/1.2.3/GameMainConfig.json"),
					ghttp.RespondWith(http.StatusOK, string(serverInfoJSON)),
				),
				// Version check API call
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/serverinfo.json"),
					ghttp.RespondWith(http.StatusOK, string(versionCheckJSON)),
				),
				// Resource download
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/resources/images/icon1.png"),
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

	Describe("GetResources", func() {
		It("should filter resources correctly", func() {
			// Mock version check response
			serverInfoData := japan.ServerInfoData{
				ServerInfoDataURL: server.URL() + "/serverinfo.json",
			}
			serverInfoJSON, _ := json.Marshal(serverInfoData)

			versionCheckResponse := japan.VersionCheckResponse{
				ConnectionGroups: []japan.ConnectionGroup{
					{
						OverrideConnectionGroups: []japan.OverrideConnectionGroup{
							{Name: "Test1"},
							{Name: "Test2", AddressablesCatalogURLRoot: server.URL() + "/resources"},
						},
					},
				},
			}
			versionCheckJSON, _ := json.Marshal(versionCheckResponse)

			// Create mock catalog data
			tableCatalog := japan.TableCatalog{
				TableBundles: map[string]japan.TableBundle{
					"table1": {Path: "table1.bytes"},
					"table2": {Path: "table2.bytes"},
				},
			}
			tableCatalogBytes, _ := memorypack.Serialize(&tableCatalog)

			mediaCatalog := japan.MediaCatalog{
				MediaBundles: map[string]japan.MediaBundle{
					"media1": {Path: "media/image1.png"},
					"media2": {Path: "media/audio/sound1.mp3"},
				},
			}
			mediaCatalogBytes, _ := memorypack.Serialize(&mediaCatalog)

			bundleDownloadInfo := japan.BundleDownloadInfo{
				FullPatchPacks: []japan.PatchPack{
					{
						PackName: "patchpack1",
					},
					{
						PackName: "patchpack2",
					},
				},
			}
			bundleDownloadInfoJSON, _ := json.Marshal(bundleDownloadInfo)

			// Set up server responses
			server.AppendHandlers(
				// Version check
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/com.YostarJP.BlueArchive/version.txt"),
					ghttp.RespondWith(http.StatusOK, "1.2.3"),
				),
				// Assets URL
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/com.YostarJP.BlueArchive/1.2.3/GameMainConfig.json"),
					ghttp.RespondWith(http.StatusOK, string(serverInfoJSON)),
				),
				// Version check API call
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/serverinfo.json"),
					ghttp.RespondWith(http.StatusOK, string(versionCheckJSON)),
				),
				// TableCatalog request
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/resources/TableBundles/TableCatalog.bytes"),
					ghttp.RespondWith(http.StatusOK, tableCatalogBytes),
				),
				// MediaCatalog request
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/resources/MediaResources/Catalog/MediaCatalog.bytes"),
					ghttp.RespondWith(http.StatusOK, mediaCatalogBytes),
				),
				// BundleDownloadInfo request
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/resources/Android_PatchPack/BundlePackingInfo.json"),
					ghttp.RespondWith(http.StatusOK, bundleDownloadInfoJSON),
				),
			)

			// Filter for only media files
			resources, err := client.ListResources(ctx, "MediaResources/**")
			Expect(err).NotTo(HaveOccurred())
			Expect(resources).To(HaveLen(2))
			Expect(resources).To(ContainElements(
				resourceapi.Resource{Path: "MediaResources/media/image1.png", Size: 0, Hash: "00000000"},
				resourceapi.Resource{Path: "MediaResources/media/audio/sound1.mp3", Size: 0, Hash: "00000000"},
			))
		})

		It("should list TableCatalog.bytes and TablePatchPack with zero-padded CRC32 and hit cache", func() {
			serverInfoData := japan.ServerInfoData{
				ServerInfoDataURL: server.URL() + "/serverinfo.json",
			}
			serverInfoJSON, err := json.Marshal(serverInfoData)
			Expect(err).NotTo(HaveOccurred())

			versionCheckResponse := japan.VersionCheckResponse{
				ConnectionGroups: []japan.ConnectionGroup{
					{
						OverrideConnectionGroups: []japan.OverrideConnectionGroup{
							{Name: "Test2", AddressablesCatalogURLRoot: server.URL() + "/resources"},
						},
					},
				},
			}
			versionCheckJSON, err := json.Marshal(versionCheckResponse)
			Expect(err).NotTo(HaveOccurred())

			// Construct a non-empty payload whose IEEE CRC32 has a leading zero byte (< 0x01000000).
			var leadingZeroPayload []byte
			var leadingZeroCRC uint32
			for i := range 2000 {
				candidate := fmt.Appendf(nil, "leading-zero-crc-payload-%d", i)
				crc := crc32.ChecksumIEEE(candidate)
				if crc < 0x01000000 {
					leadingZeroPayload = candidate
					leadingZeroCRC = crc
					break
				}
			}
			Expect(leadingZeroPayload).NotTo(BeEmpty())

			tableCatalog := japan.TableCatalog{
				TableBundles: map[string]japan.TableBundle{
					"rootmotion.zip": {
						Path:     "RootMotion.zip",
						Bytes:    1234,
						Crc:      0x00abcdef,
						Includes: []string{"rawdata/rootmotion/a.bytes"},
					},
				},
				TablePatchPack: map[string]japan.TablePatchPack{
					"TablePatchPack_GroundGrid_13.zip": {
						Name: "TablePatchPack_GroundGrid_13.zip",
						Size: int64(len(leadingZeroPayload)),
						Crc:  int64(leadingZeroCRC),
						BundleFiles: []japan.TableBundle{
							{
								Path:     "rb_01_EN0015_p01_d.zip",
								Bytes:    512,
								Crc:      0x007beaac,
								Includes: []string{"rawdata/ground/grid/rb_01_en0015_p01_d.bytes"},
							},
						},
					},
				},
			}
			tableCatalogBytes, err := memorypack.Serialize(&tableCatalog)
			Expect(err).NotTo(HaveOccurred())
			expectedCatalogHash := fmt.Sprintf("%08x", crc32.ChecksumIEEE(tableCatalogBytes))

			mediaCatalogBytes, err := memorypack.Serialize(&japan.MediaCatalog{})
			Expect(err).NotTo(HaveOccurred())
			bundleDownloadInfoJSON, err := json.Marshal(japan.BundleDownloadInfo{})
			Expect(err).NotTo(HaveOccurred())

			server.AppendHandlers(
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/com.YostarJP.BlueArchive/version.txt"),
					ghttp.RespondWith(http.StatusOK, "1.2.3"),
				),
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/com.YostarJP.BlueArchive/1.2.3/GameMainConfig.json"),
					ghttp.RespondWith(http.StatusOK, string(serverInfoJSON)),
				),
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/serverinfo.json"),
					ghttp.RespondWith(http.StatusOK, string(versionCheckJSON)),
				),
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/resources/TableBundles/TableCatalog.bytes"),
					ghttp.RespondWith(http.StatusOK, tableCatalogBytes),
				),
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/resources/MediaResources/Catalog/MediaCatalog.bytes"),
					ghttp.RespondWith(http.StatusOK, mediaCatalogBytes),
				),
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/resources/Android_PatchPack/BundlePackingInfo.json"),
					ghttp.RespondWith(http.StatusOK, bundleDownloadInfoJSON),
				),
			)

			resources, err := client.ListResources(ctx, "TableBundles/**")
			Expect(err).NotTo(HaveOccurred())
			// TableCatalog.bytes must be fetched only once (total 6 HTTP requests).
			Expect(server.ReceivedRequests()).To(HaveLen(6))

			expectedPack := resourceapi.Resource{
				Path: "TableBundles/TablePatchPack_GroundGrid_13.zip",
				Size: int64(len(leadingZeroPayload)),
				Hash: fmt.Sprintf("%08x", leadingZeroCRC),
			}
			Expect(resources).To(Equal([]resourceapi.Resource{
				{
					Path: "TableBundles/RootMotion.zip",
					Size: 1234,
					Hash: "00abcdef",
				},
				{
					Path: "TableBundles/TableCatalog.bytes",
					Size: int64(len(tableCatalogBytes)),
					Hash: expectedCatalogHash,
				},
				expectedPack,
			}))

			// Verify IsResourceCached hits cache for a file whose CRC32 has a leading zero.
			tmpDir := GinkgoT().TempDir()
			packPath := filepath.Join(tmpDir, "TablePatchPack_GroundGrid_13.zip")
			Expect(os.WriteFile(packPath, leadingZeroPayload, 0o600)).To(Succeed())
			Expect(client.IsResourceCached(ctx, expectedPack, packPath)).To(BeTrue())

			// Control: modified content must miss cache.
			Expect(os.WriteFile(packPath, append(leadingZeroPayload, 'x'), 0o600)).To(Succeed())
			Expect(client.IsResourceCached(ctx, expectedPack, packPath)).To(BeFalse())
		})

		It("should reject invalid glob filter patterns", func() {
			_, err := client.ListResources(ctx, "[invalid")
			Expect(err).To(MatchError(doublestar.ErrBadPattern))
			Expect(server.ReceivedRequests()).To(BeEmpty())
		})
	})

	Describe("DownloadResource HTTP status handling", func() {
		setupResourceHost := func(status int, body string) {
			serverInfoJSON, err := json.Marshal(japan.ServerInfoData{
				ServerInfoDataURL: server.URL() + "/serverinfo.json",
			})
			Expect(err).NotTo(HaveOccurred())
			versionCheckJSON, err := json.Marshal(japan.VersionCheckResponse{
				ConnectionGroups: []japan.ConnectionGroup{
					{
						OverrideConnectionGroups: []japan.OverrideConnectionGroup{
							{Name: "Test", AddressablesCatalogURLRoot: server.URL() + "/resources"},
						},
					},
				},
			})
			Expect(err).NotTo(HaveOccurred())

			server.AppendHandlers(
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/com.YostarJP.BlueArchive/version.txt"),
					ghttp.RespondWith(http.StatusOK, "1.2.3"),
				),
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/com.YostarJP.BlueArchive/1.2.3/GameMainConfig.json"),
					ghttp.RespondWith(http.StatusOK, string(serverInfoJSON)),
				),
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/serverinfo.json"),
					ghttp.RespondWith(http.StatusOK, string(versionCheckJSON)),
				),
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", "/resources/TableBundles/blocked.zip"),
					ghttp.RespondWith(status, body),
				),
			)
		}

		It("should return ErrResourceNotFound on HTTP 403", func() {
			setupResourceHost(http.StatusForbidden, "Access Denied")
			reader, size, err := client.DownloadResource(ctx, "TableBundles/blocked.zip")
			Expect(err).To(MatchError(shared.ErrResourceNotFound))
			Expect(reader).To(BeNil())
			Expect(size).To(Equal(int64(0)))
		})

		It("should return ErrResourceNotFound on HTTP 404", func() {
			setupResourceHost(http.StatusNotFound, "Not Found")
			reader, size, err := client.DownloadResource(ctx, "TableBundles/blocked.zip")
			Expect(err).To(MatchError(shared.ErrResourceNotFound))
			Expect(reader).To(BeNil())
			Expect(size).To(Equal(int64(0)))
		})

		It("should return an error on HTTP 500", func() {
			setupResourceHost(http.StatusInternalServerError, "Server Error")
			reader, size, err := client.DownloadResource(ctx, "TableBundles/blocked.zip")
			Expect(err).To(HaveOccurred())
			Expect(err).NotTo(MatchError(shared.ErrResourceNotFound))
			Expect(reader).To(BeNil())
			Expect(size).To(Equal(int64(0)))
		})
	})

	Describe("ParseTableCatalog and Archives", func() {
		It("should parse bundles and nested patch packs preserving mixed-case names", func() {
			orig := japan.TableCatalog{
				TableBundles: map[string]japan.TableBundle{
					"rootmotion.zip": {
						Path:     "RootMotion.zip",
						Bytes:    100,
						Crc:      0x01020304,
						Includes: []string{"rawdata/rootmotion/a.bytes"},
					},
					"rb_01_en0015_p01_d.zip": {
						Path:     "rb_01_EN0015_p01_d.zip",
						Bytes:    200,
						Crc:      0x007beaac,
						Includes: []string{"rawdata/ground/grid/rb_01_en0015_p01_d.bytes"},
					},
				},
				TablePatchPack: map[string]japan.TablePatchPack{
					"TablePatchPack_GroundGrid_00.zip": {
						Name: "TablePatchPack_GroundGrid_00.zip",
						Size: 500,
						Crc:  0x11223344,
						BundleFiles: []japan.TableBundle{
							{
								Path:  "rb_01_EN0015_p01_d.zip",
								Bytes: 200,
								Crc:   0x007beaac,
							},
						},
					},
				},
			}
			raw, err := memorypack.Serialize(&orig)
			Expect(err).NotTo(HaveOccurred())

			parsed, err := japan.ParseTableCatalog(raw)
			Expect(err).NotTo(HaveOccurred())

			archives, err := parsed.Archives()
			Expect(err).NotTo(HaveOccurred())
			Expect(archives).To(Equal([]resourceapi.Archive{
				{
					Name:     "RootMotion.zip",
					Size:     100,
					CRC32:    0x01020304,
					Includes: []string{"rawdata/rootmotion/a.bytes"},
				},
				{
					Name:  "TablePatchPack_GroundGrid_00.zip",
					Size:  500,
					CRC32: 0x11223344,
					Inner: []resourceapi.Archive{
						{
							Name:     "rb_01_EN0015_p01_d.zip",
							Size:     200,
							CRC32:    0x007beaac,
							Includes: []string{"rawdata/ground/grid/rb_01_en0015_p01_d.bytes"},
						},
					},
				},
				{
					Name:     "rb_01_EN0015_p01_d.zip",
					Size:     200,
					CRC32:    0x007beaac,
					Includes: []string{"rawdata/ground/grid/rb_01_en0015_p01_d.bytes"},
				},
			}))
		})

		It("should reject empty or truncated catalog bytes", func() {
			_, err := japan.ParseTableCatalog(nil)
			Expect(err).To(HaveOccurred())

			_, err = japan.ParseTableCatalog([]byte{0x02, 0x01})
			Expect(err).To(HaveOccurred())
		})

		It("should reject out-of-range CRC32 values", func() {
			tc := &japan.TableCatalog{
				TableBundles: map[string]japan.TableBundle{
					"bad": {Path: "bad.zip", Bytes: 10, Crc: -1},
				},
			}
			_, err := tc.Archives()
			Expect(err).To(HaveOccurred())
		})
	})
})
