package fuse

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"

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
		shrunk      atomic.Bool // the remote file is now 1 MiB, the listing still says 4
		failSeek    atomic.Bool // a stream that starts past 0 cannot open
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
		shrunk.Store(false)
		failSeek.Store(false)
		fake.DownloadStreamStub = func(_ context.Context, _, off, _ int64) (io.ReadCloser, error) {
			if off > 0 && failSeek.Load() {
				return nil, domain.ErrServer
			}
			if shrunk.Load() {
				return io.NopCloser(bytes.NewReader(data[min(off, 1<<20) : 1<<20])), nil
			}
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

	It("fails a read past the end of a file that shrank, without a crash", func() {
		shrunk.Store(true)
		f, err := os.Open(filepath.Join(fx.Dir, "video.mkv"))
		Expect(err).NotTo(HaveOccurred())
		defer f.Close() //nolint:errcheck // test cleanup
		buf := make([]byte, 100)
		_, err = f.ReadAt(buf, 0)
		Expect(err).NotTo(HaveOccurred())
		_, err = f.ReadAt(buf, 1<<20+100<<10)
		Expect(err).To(MatchError(syscall.EIO))
	})

	It("fails a read whose stream cannot open, after one retry", func() {
		failSeek.Store(true)
		f, err := os.Open(filepath.Join(fx.Dir, "video.mkv"))
		Expect(err).NotTo(HaveOccurred())
		defer f.Close() //nolint:errcheck // test cleanup
		_, err = f.ReadAt(make([]byte, 100), 3<<20)
		Expect(err).To(MatchError(syscall.EIO))
		// Two opens per FUSE read; the kernel may retry a failed read once.
		Expect(len(fx.Fake.GetDownloadStreamCalls())).To(BeElementOf(2, 4))
	})
})

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF } // a body cut short
