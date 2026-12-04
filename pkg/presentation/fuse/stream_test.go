package fuse

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/stillsource/kdrive-fuse/pkg/domain"
	"github.com/stillsource/kdrive-fuse/pkg/service/servicefakes"
)

var _ = Describe("Reading a file above the stream size", func() {
	const size = 4 << 20
	var (
		fx          *mountFixture
		data        []byte
		brokenStart atomic.Bool // the stream from 0 fails after 1 MiB
	)

	BeforeEach(func() {
		data = make([]byte, size)
		for i := range data {
			data[i] = byte(i * 7)
		}
		fake := baseFake()
		fake.ListResults[1] = servicefakes.ListResult{Files: []domain.FileInfo{
			{ID: 40, Name: "video.mkv", Type: domain.FileTypeFile, Size: size, LastModifiedAt: 100},
		}}
		brokenStart.Store(false)
		fake.DownloadStreamStub = func(_ context.Context, _, off, _ int64) (io.ReadCloser, error) {
			if off == 0 && brokenStart.Load() {
				return io.NopCloser(io.MultiReader(bytes.NewReader(data[:1<<20]), errReader{})), nil
			}
			return io.NopCloser(bytes.NewReader(data[off:])), nil
		}
		fx = newMountFixture(fake, func(k *KDriveFS) { k.StreamMinSize = 1 << 20 })
	})

	It("streams it in a few requests instead of caching it whole", func() {
		got, err := os.ReadFile(filepath.Join(fx.Dir, "video.mkv"))
		Expect(err).NotTo(HaveOccurred())
		Expect(bytes.Equal(got, data)).To(BeTrue())
		Expect(len(fx.Fake.GetDownloadStreamCalls())).To(BeNumerically("<=", 4))
		entries, err := os.ReadDir(fx.Cache)
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(BeEmpty(), "nothing in the disk cache")
	})

	It("starts the download at the offset of a seek", func() {
		f, err := os.Open(filepath.Join(fx.Dir, "video.mkv"))
		Expect(err).NotTo(HaveOccurred())
		defer f.Close() //nolint:errcheck // test cleanup
		buf := make([]byte, 100)
		_, err = f.ReadAt(buf, 3<<20)
		Expect(err).NotTo(HaveOccurred())
		Expect(buf).To(Equal(data[3<<20 : 3<<20+100]))
		Expect(fx.Fake.GetDownloadStreamCalls()).NotTo(BeEmpty())
		Expect(fx.Fake.GetDownloadStreamCalls()[0].Off).To(BeNumerically(">=", 2<<20), "no download from 0")
	})

	It("reopens a stream that breaks in the middle", func() {
		brokenStart.Store(true)
		got, err := os.ReadFile(filepath.Join(fx.Dir, "video.mkv"))
		Expect(err).NotTo(HaveOccurred())
		Expect(bytes.Equal(got, data)).To(BeTrue())
	})
})

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, io.ErrClosedPipe }
