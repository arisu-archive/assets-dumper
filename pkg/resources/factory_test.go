package resources_test

import (
	"github.com/arisu-archive/memorypack-go/v2"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
	"github.com/arisu-archive/assets-dumper/pkg/resources"
	"github.com/arisu-archive/assets-dumper/pkg/resources/providers/global"
	"github.com/arisu-archive/assets-dumper/pkg/resources/providers/japan"
)

var _ = Describe("Client", func() {
	Describe("NewClient", func() {
		It("should create a Global client", func() {
			client, err := resources.NewClient(resourceapi.ServerGlobal)
			Expect(err).NotTo(HaveOccurred())
			Expect(client).NotTo(BeNil())
		})

		It("should create a Japan client", func() {
			client, err := resources.NewClient(resourceapi.ServerJapan)
			Expect(err).NotTo(HaveOccurred())
			Expect(client).NotTo(BeNil())
		})

		It("should return error for unknown server", func() {
			client, err := resources.NewClient(resourceapi.ServerUnknown)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("unknown server"))
			Expect(client).To(BeNil())
		})
	})

	Describe("ParseTableCatalog", func() {
		It("should parse a Japan TableCatalog including nested TablePatchPack", func() {
			tc := japan.TableCatalog{
				TableBundles: map[string]japan.TableBundle{
					"rootmotion.zip": {
						Path:     "RootMotion.zip",
						Bytes:    120,
						Crc:      0x01020304,
						Includes: []string{"rawdata/rootmotion/run.bytes"},
					},
				},
				TablePatchPack: map[string]japan.TablePatchPack{
					"TablePatchPack_GroundGrid_00.zip": {
						Name: "TablePatchPack_GroundGrid_00.zip",
						Size: 512,
						Crc:  0x007beaac,
						BundleFiles: []japan.TableBundle{
							{
								Path:     "rb_01_EN0015_p01_d.zip",
								Bytes:    256,
								Crc:      0x12345678,
								Includes: []string{"rawdata/ground/grid/rb_01_en0015_p01_d.bytes"},
							},
						},
					},
				},
			}
			raw, err := memorypack.Serialize(&tc)
			Expect(err).NotTo(HaveOccurred())

			archives, err := resources.ParseTableCatalog(resourceapi.ServerJapan, raw)
			Expect(err).NotTo(HaveOccurred())
			Expect(archives).To(Equal([]resourceapi.Archive{
				{
					Name:     "RootMotion.zip",
					Size:     120,
					CRC32:    0x01020304,
					Includes: []string{"rawdata/rootmotion/run.bytes"},
				},
				{
					Name:  "TablePatchPack_GroundGrid_00.zip",
					Size:  512,
					CRC32: 0x007beaac,
					Inner: []resourceapi.Archive{
						{
							Name:     "rb_01_EN0015_p01_d.zip",
							Size:     256,
							CRC32:    0x12345678,
							Includes: []string{"rawdata/ground/grid/rb_01_en0015_p01_d.bytes"},
						},
					},
				},
			}))
		})

		It("should parse a Global 4-field TableCatalog", func() {
			tc := global.TableCatalog{
				TableBundles: map[string]global.TableBundle{
					"hod.zip": {
						Path:       "hod.zip",
						Crc:        0x00abcdef,
						IsPrologue: false,
						Includes:   []string{"rawdata/ground/grid/hod.bytes"},
					},
				},
			}
			raw, err := memorypack.Serialize(&tc)
			Expect(err).NotTo(HaveOccurred())

			archives, err := resources.ParseTableCatalog(resourceapi.ServerGlobal, raw)
			Expect(err).NotTo(HaveOccurred())
			Expect(archives).To(Equal([]resourceapi.Archive{
				{
					Name:     "hod.zip",
					CRC32:    0x00abcdef,
					Includes: []string{"rawdata/ground/grid/hod.bytes"},
				},
			}))
		})

		It("should return error for unknown server", func() {
			archives, err := resources.ParseTableCatalog(resourceapi.ServerUnknown, []byte{0x02})
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("unknown server"))
			Expect(archives).To(BeNil())
		})

		It("should return error for truncated input on both servers", func() {
			_, err := resources.ParseTableCatalog(resourceapi.ServerJapan, []byte{0x02, 0x01})
			Expect(err).To(HaveOccurred())

			_, err = resources.ParseTableCatalog(resourceapi.ServerGlobal, []byte{0x02, 0x01})
			Expect(err).To(HaveOccurred())
		})
	})
})
