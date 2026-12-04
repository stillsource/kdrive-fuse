package contentcache

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/stillsource/kdrive-fuse/pkg/domain"
	"github.com/stillsource/kdrive-fuse/pkg/service/servicefakes"
)

type testObserver struct {
	hits   int
	misses int
	bytes  int64
}

func (o *testObserver) CacheHit()             { o.hits++ }
func (o *testObserver) CacheMiss()            { o.misses++ }
func (o *testObserver) SetCacheBytes(n int64) { o.bytes = n }

var _ = Describe("DiskCache", func() {
	var (
		dir  string
		fake *servicefakes.FilesFake
		ctx  context.Context
	)

	BeforeEach(func() {
		dir = GinkgoT().TempDir()
		fake = &servicefakes.FilesFake{}
		ctx = context.Background()
	})

	It("downloads on miss and caches the content", func() {
		fake.DownloadStreamResults = map[int64]servicefakes.DownloadStreamResult{
			10: {Data: []byte("hello cached")},
		}
		dc, err := NewDiskCache(dir, 1024, fake, nil)
		Expect(err).NotTo(HaveOccurred())

		f, err := dc.Open(ctx, 10, 1700000000, 12)
		Expect(err).NotTo(HaveOccurred())
		defer f.Close()
		got, _ := io.ReadAll(f)
		Expect(string(got)).To(Equal("hello cached"))
		Expect(fake.DownloadStreamCalls).To(HaveLen(1))
	})

	It("serves subsequent opens from disk without re-downloading", func() {
		fake.DownloadStreamResults = map[int64]servicefakes.DownloadStreamResult{
			10: {Data: []byte("x")},
		}
		dc, _ := NewDiskCache(dir, 1024, fake, nil)

		f1, _ := dc.Open(ctx, 10, 42, 1)
		_ = f1.Close()
		f2, err := dc.Open(ctx, 10, 42, 1)
		Expect(err).NotTo(HaveOccurred())
		defer f2.Close()
		Expect(fake.DownloadStreamCalls).To(HaveLen(1))
	})

	It("re-downloads when mtime key changes (invalidation)", func() {
		fake.DownloadStreamStub = func(_ context.Context, id, _, _ int64) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader([]byte("v"))), nil
		}
		dc, _ := NewDiskCache(dir, 1024, fake, nil)

		f1, _ := dc.Open(ctx, 10, 1, 1)
		_ = f1.Close()
		f2, _ := dc.Open(ctx, 10, 2, 1) // different mtime
		_ = f2.Close()
		Expect(fake.DownloadStreamCalls).To(HaveLen(2))
	})

	It("evicts oldest entries when cache exceeds budget", func() {
		// Each download returns 5 bytes; budget is 8 bytes total (below two entries).
		fake.DownloadStreamStub = func(_ context.Context, _, _, _ int64) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader([]byte("abcde"))), nil
		}
		dc, _ := NewDiskCache(dir, 8, fake, nil)

		_, _ = dc.Open(ctx, 1, 1, 5)
		time.Sleep(10 * time.Millisecond) // separate atime
		_, _ = dc.Open(ctx, 2, 1, 5)

		entries, _ := os.ReadDir(dir)
		Expect(len(entries)).To(BeNumerically("<=", 1))
	})

	It("does not evict the partial file of a download in progress", func() {
		started, release := make(chan struct{}), make(chan struct{})
		fake.DownloadStreamStub = func(_ context.Context, id, _, _ int64) (io.ReadCloser, error) {
			if id == 1 {
				close(started)
				<-release
			}
			return io.NopCloser(bytes.NewReader([]byte("abcde"))), nil
		}
		dc, _ := NewDiskCache(dir, 8, fake, nil)
		done := make(chan error, 1)
		go func() {
			f, err := dc.Open(ctx, 1, 1, 5)
			if err == nil {
				_ = f.Close()
			}
			done <- err
		}()
		<-started
		f, err := dc.Open(ctx, 2, 1, 9) // over budget: evicts
		Expect(err).NotTo(HaveOccurred())
		_ = f.Close()
		close(release)
		Expect(<-done).To(Succeed())
	})

	It("refuses a cache dir another cache holds", func() {
		first, err := NewDiskCache(dir, 8, fake, nil)
		Expect(err).NotTo(HaveOccurred())
		_, err = NewDiskCache(dir, 8, fake, nil)
		Expect(err).To(MatchError(ContainSubstring("in use by another kdrive-fuse")))
		Expect(first).NotTo(BeNil()) // keeps the first lock alive until here
	})

	It("drops the partial downloads a crash left", func() {
		stale := filepath.Join(dir, "9_9.tmp")
		Expect(os.WriteFile(stale, []byte("x"), 0o600)).To(Succeed())
		_, err := NewDiskCache(dir, 8, fake, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(stale).NotTo(BeAnExistingFile())
	})

	It("propagates download error", func() {
		fake.DownloadStreamResults = map[int64]servicefakes.DownloadStreamResult{
			1: {Err: domain.ErrNotFound},
		}
		dc, _ := NewDiskCache(dir, 1024, fake, nil)
		_, err := dc.Open(ctx, 1, 1, 1)
		Expect(err).To(MatchError(domain.ErrNotFound))
	})

	It("restricts an existing cache dir to 0700 and cached files to 0600", func() {
		Expect(os.Chmod(dir, 0o755)).To(Succeed())
		// A stale temp file left world-readable by a crash.
		Expect(os.WriteFile(filepath.Join(dir, "10_1700000000.tmp"), []byte("old"), 0o644)).To(Succeed())
		fake.DownloadStreamResults = map[int64]servicefakes.DownloadStreamResult{
			10: {Data: []byte("secret")},
		}
		dc, err := NewDiskCache(dir, 1024, fake, nil)
		Expect(err).NotTo(HaveOccurred())
		f, err := dc.Open(ctx, 10, 1700000000, 6)
		Expect(err).NotTo(HaveOccurred())
		defer f.Close()

		st, err := os.Stat(dir)
		Expect(err).NotTo(HaveOccurred())
		Expect(st.Mode().Perm()).To(Equal(os.FileMode(0o700)))
		st, err = f.Stat()
		Expect(err).NotTo(HaveOccurred())
		Expect(st.Mode().Perm()).To(Equal(os.FileMode(0o600)))
	})

	It("rejects a non-writable dir on construction", func() {
		bad := filepath.Join(dir, "nope", "\x00")
		_, err := NewDiskCache(bad, 1024, fake, nil)
		Expect(err).To(HaveOccurred())
	})

	It("calls observer on hit, miss, and reports bytes", func() {
		fake.DownloadStreamResults = map[int64]servicefakes.DownloadStreamResult{
			5: {Data: []byte("data")},
		}
		obs := &testObserver{}
		dc, err := NewDiskCache(dir, 1024, fake, obs)
		Expect(err).NotTo(HaveOccurred())

		// First open: miss
		f1, err := dc.Open(ctx, 5, 1, 4)
		Expect(err).NotTo(HaveOccurred())
		_ = f1.Close()
		Expect(obs.misses).To(Equal(1))
		Expect(obs.hits).To(Equal(0))
		Expect(obs.bytes).To(BeNumerically(">", 0))

		// Second open: hit
		f2, err := dc.Open(ctx, 5, 1, 4)
		Expect(err).NotTo(HaveOccurred())
		_ = f2.Close()
		Expect(obs.hits).To(Equal(1))
		Expect(obs.misses).To(Equal(1))
	})
})
