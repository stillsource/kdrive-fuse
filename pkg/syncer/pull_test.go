package syncer_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/stillsource/kdrive-fuse/pkg/domain"
	"github.com/stillsource/kdrive-fuse/pkg/infrastructure/manifest"
	"github.com/stillsource/kdrive-fuse/pkg/syncer"
)

// fakeRemote is an in-memory remote (folder tree + file content) for Pull tests.
type fakeRemote struct {
	folders map[int64][]domain.FileInfo
	content map[int64][]byte
}

func (f *fakeRemote) List(_ context.Context, folderID int64) ([]domain.FileInfo, error) {
	return f.folders[folderID], nil
}

func (f *fakeRemote) DownloadStream(_ context.Context, fileID, _, _ int64) (io.ReadCloser, error) {
	b, ok := f.content[fileID]
	if !ok {
		return nil, errors.New("missing content")
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

var _ = Describe("Pull", func() {
	var (
		root  string
		mpath string
		rem   *fakeRemote
	)
	BeforeEach(func() {
		root = GinkgoT().TempDir()
		mpath = filepath.Join(GinkgoT().TempDir(), "m.tsv")
		rem = &fakeRemote{
			folders: map[int64][]domain.FileInfo{
				1: {{ID: 7, Name: "a.jpg", Type: domain.FileTypeFile, Size: 5, LastModifiedAt: 100}},
			},
			content: map[int64][]byte{7: []byte("hello")},
		}
	})
	opts := func() syncer.PullOptions { return syncer.PullOptions{LocalRoot: root, Jobs: 4} }

	It("downloads remote files on a first pull and saves the manifest", func() {
		res, err := syncer.Pull(context.Background(), opts(), rem, 1, mpath, &strings.Builder{})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Downloaded).To(Equal(1))
		data, err := os.ReadFile(filepath.Join(root, "a.jpg"))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(Equal("hello"))
		_, err = os.Stat(mpath)
		Expect(err).NotTo(HaveOccurred())
	})

	It("skips the folders the local walk prunes, so a later push can't delete them", func() {
		rem.folders[1] = append(rem.folders[1],
			domain.FileInfo{ID: 20, Name: ".dtrash", Type: domain.FileTypeDir},
			domain.FileInfo{ID: 30, Name: "à trier", Type: domain.FileTypeDir})
		rem.folders[20] = []domain.FileInfo{{ID: 21, Name: "x.jpg", Type: domain.FileTypeFile, Size: 1, LastModifiedAt: 100}}
		rem.folders[30] = []domain.FileInfo{{ID: 31, Name: "y.jpg", Type: domain.FileTypeFile, Size: 1, LastModifiedAt: 100}}
		rem.content[21], rem.content[31] = []byte("x"), []byte("y")

		res, err := syncer.Pull(context.Background(), opts(), rem, 1, mpath, &strings.Builder{})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Downloaded).To(Equal(1))
		Expect(filepath.Join(root, ".dtrash")).NotTo(BeAnExistingFile())
		Expect(filepath.Join(root, "à trier")).NotTo(BeAnExistingFile())
		m, err := os.ReadFile(mpath)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(m)).NotTo(ContainSubstring("x.jpg"))
		Expect(string(m)).NotTo(ContainSubstring("y.jpg"))
	})

	It("ignores manifest entries under a skipped folder, left by an older sync", func() {
		rem.folders[1] = append(rem.folders[1], domain.FileInfo{ID: 30, Name: "à trier", Type: domain.FileTypeDir})
		rem.folders[30] = []domain.FileInfo{{ID: 31, Name: "y.jpg", Type: domain.FileTypeFile, Size: 1, LastModifiedAt: 100}}
		Expect(os.MkdirAll(filepath.Join(root, "à trier"), 0o755)).To(Succeed())
		y := filepath.Join(root, "à trier", "y.jpg")
		Expect(os.WriteFile(y, []byte("y"), 0o644)).To(Succeed())
		old := manifest.New()
		old.Set("à trier/y.jpg", manifest.Entry{Size: 1, RemoteID: 31, RemoteMtime: 100})
		Expect(old.Save(mpath)).To(Succeed())

		o := opts()
		o.DeleteThreshold = 1
		_, err := syncer.Pull(context.Background(), o, rem, 1, mpath, &strings.Builder{})
		Expect(err).NotTo(HaveOccurred())
		Expect(y).To(BeAnExistingFile())
	})

	It("is a no-op on a second identical pull", func() {
		_, err := syncer.Pull(context.Background(), opts(), rem, 1, mpath, &strings.Builder{})
		Expect(err).NotTo(HaveOccurred())
		res, err := syncer.Pull(context.Background(), opts(), rem, 1, mpath, &strings.Builder{})
		Expect(err).NotTo(HaveOccurred())
		Expect(res).To(Equal(syncer.PullResult{}))
	})

	It("pulls into a not-yet-existing local directory", func() {
		fresh := filepath.Join(GinkgoT().TempDir(), "newdir")
		o := syncer.PullOptions{LocalRoot: fresh, Jobs: 2}
		res, err := syncer.Pull(context.Background(), o, rem, 1, mpath, &strings.Builder{})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Downloaded).To(Equal(1))
		data, err := os.ReadFile(filepath.Join(fresh, "a.jpg"))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(Equal("hello"))
	})

	It("skips a download that would clobber a locally-modified file", func() {
		_, err := syncer.Pull(context.Background(), opts(), rem, 1, mpath, &strings.Builder{})
		Expect(err).NotTo(HaveOccurred())
		// Remote changes (download planned) AND local changes (drift).
		rem.folders[1] = []domain.FileInfo{{ID: 7, Name: "a.jpg", Type: domain.FileTypeFile, Size: 9, LastModifiedAt: 200}}
		rem.content[7] = []byte("newcontent")
		Expect(os.WriteFile(filepath.Join(root, "a.jpg"), []byte("LOCAL EDIT"), 0o644)).To(Succeed())
		var out strings.Builder
		res, err := syncer.Pull(context.Background(), opts(), rem, 1, mpath, &out)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Downloaded).To(Equal(0))
		Expect(out.String()).To(ContainSubstring("skip (local changed)"))
		data, _ := os.ReadFile(filepath.Join(root, "a.jpg"))
		Expect(string(data)).To(Equal("LOCAL EDIT")) // not clobbered
	})

	It("dry-run prints a plan and changes nothing", func() {
		o := opts()
		o.DryRun = true
		var out strings.Builder
		res, err := syncer.Pull(context.Background(), o, rem, 1, mpath, &out)
		Expect(err).NotTo(HaveOccurred())
		Expect(res).To(Equal(syncer.PullResult{}))
		Expect(out.String()).To(ContainSubstring("dry-run"))
		_, statErr := os.Stat(filepath.Join(root, "a.jpg"))
		Expect(os.IsNotExist(statErr)).To(BeTrue())
	})

	// emptyRemote establishes a baseline (pulls a.jpg), then removes it from the
	// remote so the next pull plans a local delete.
	It("adopts a local file that already matches the remote on a first pull", func() {
		Expect(os.WriteFile(filepath.Join(root, "a.jpg"), []byte("hello"), 0o644)).To(Succeed())
		var out strings.Builder
		res, err := syncer.Pull(context.Background(), opts(), rem, 1, mpath, &out)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Downloaded).To(Equal(0))
		Expect(out.String()).NotTo(ContainSubstring("skip"))
		Expect(out.String()).NotTo(ContainSubstring("adopt"), "a first pull adopts everything, silently")
		m, err := os.ReadFile(mpath)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(m)).To(ContainSubstring("a.jpg"), "tracked, so the next pull is quiet")
	})

	It("prints an adoption on a later pull, and 'would adopt' in dry-run", func() {
		old := manifest.New()
		old.Set("gone.jpg", manifest.Entry{Size: 1, RemoteID: 99, RemoteMtime: 1})
		Expect(old.Save(mpath)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(root, "a.jpg"), []byte("hello"), 0o644)).To(Succeed())

		var dry strings.Builder
		_, err := syncer.Pull(context.Background(), syncer.PullOptions{LocalRoot: root, Jobs: 1, NoDelete: true, DryRun: true}, rem, 1, mpath, &dry)
		Expect(err).NotTo(HaveOccurred())
		Expect(dry.String()).To(ContainSubstring("would adopt (same size): a.jpg\n"))

		var out strings.Builder
		_, err = syncer.Pull(context.Background(), syncer.PullOptions{LocalRoot: root, Jobs: 1, NoDelete: true}, rem, 1, mpath, &out)
		Expect(err).NotTo(HaveOccurred())
		Expect(out.String()).To(ContainSubstring("adopted (same size): a.jpg\n"))
	})

	It("does not adopt a local file whose size differs from the remote", func() {
		Expect(os.WriteFile(filepath.Join(root, "a.jpg"), []byte("mine!!"), 0o644)).To(Succeed())
		var out strings.Builder
		_, err := syncer.Pull(context.Background(), opts(), rem, 1, mpath, &out)
		Expect(err).NotTo(HaveOccurred())
		Expect(out.String()).To(ContainSubstring("skip (local changed): a.jpg"))
		data, err := os.ReadFile(filepath.Join(root, "a.jpg"))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(Equal("mine!!"))
	})

	emptyRemote := func() {
		_, err := syncer.Pull(context.Background(), opts(), rem, 1, mpath, &strings.Builder{})
		Expect(err).NotTo(HaveOccurred())
		rem.folders[1] = nil
		rem.content = map[int64][]byte{}
	}

	It("with --no-delete, keeps a locally-present file that was deleted remotely", func() {
		emptyRemote()
		o := opts()
		o.NoDelete = true
		res, err := syncer.Pull(context.Background(), o, rem, 1, mpath, &strings.Builder{})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Deleted).To(Equal(0))
		_, statErr := os.Stat(filepath.Join(root, "a.jpg"))
		Expect(statErr).NotTo(HaveOccurred()) // still there
	})

	It("keeps a locally-modified file that was deleted remotely", func() {
		emptyRemote()
		Expect(os.WriteFile(filepath.Join(root, "a.jpg"), []byte("LOCAL EDIT"), 0o644)).To(Succeed())
		o := opts()
		o.DeleteThreshold = 1 // past the guard without --force, which also skips this check
		var out strings.Builder
		res, err := syncer.Pull(context.Background(), o, rem, 1, mpath, &out)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Deleted).To(Equal(0))
		Expect(out.String()).To(ContainSubstring("skip (local changed): a.jpg"))
		data, err := os.ReadFile(filepath.Join(root, "a.jpg"))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(Equal("LOCAL EDIT"))
		m, err := os.ReadFile(mpath)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(m)).NotTo(ContainSubstring("a.jpg"), "untracked, so a push uploads it as new")
	})

	It("counts a kept locally-modified file in the delete guard baseline", func() {
		for i := range int64(4) {
			name := string(rune('a'+i)) + ".txt"
			rem.folders[1] = append(rem.folders[1], domain.FileInfo{ID: 10 + i, Name: name, Type: domain.FileTypeFile, Size: 1, LastModifiedAt: 100})
			rem.content[10+i] = []byte("x")
		}
		_, err := syncer.Pull(context.Background(), opts(), rem, 1, mpath, &strings.Builder{})
		Expect(err).NotTo(HaveOccurred())
		// 5 tracked; a.txt and b.txt go remotely, b.txt was edited locally.
		rem.folders[1] = rem.folders[1][:1:1]
		rem.folders[1] = append(rem.folders[1], domain.FileInfo{ID: 12, Name: "c.txt", Type: domain.FileTypeFile, Size: 1, LastModifiedAt: 100},
			domain.FileInfo{ID: 13, Name: "d.txt", Type: domain.FileTypeFile, Size: 1, LastModifiedAt: 100})
		Expect(os.WriteFile(filepath.Join(root, "b.txt"), []byte("LOCAL EDIT"), 0o644)).To(Succeed())

		res, err := syncer.Pull(context.Background(), opts(), rem, 1, mpath, &strings.Builder{})
		Expect(err).NotTo(HaveOccurred(), "1 delete of 5 tracked is not above the 20% guard")
		Expect(res.Deleted).To(Equal(1))
	})

	It("still deletes an unmodified file that was deleted remotely", func() {
		emptyRemote()
		o := opts()
		o.DeleteThreshold = 1
		res, err := syncer.Pull(context.Background(), o, rem, 1, mpath, &strings.Builder{})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Deleted).To(Equal(1))
		_, statErr := os.Stat(filepath.Join(root, "a.jpg"))
		Expect(os.IsNotExist(statErr)).To(BeTrue())
	})

	It("refuses to delete locally beyond the guard threshold", func() {
		emptyRemote() // baseline of 1, one local delete planned -> 1*5 > 1
		_, err := syncer.Pull(context.Background(), opts(), rem, 1, mpath, &strings.Builder{})
		Expect(err).To(MatchError(ContainSubstring("refusing to delete")))
	})

	It("dry-run prints a local delete (with --force past the guard)", func() {
		emptyRemote()
		o := opts()
		o.DryRun = true
		o.Force = true
		var out strings.Builder
		_, err := syncer.Pull(context.Background(), o, rem, 1, mpath, &out)
		Expect(err).NotTo(HaveOccurred())
		Expect(out.String()).To(ContainSubstring("delete-local"))
		_, statErr := os.Stat(filepath.Join(root, "a.jpg"))
		Expect(statErr).NotTo(HaveOccurred()) // dry-run changed nothing
	})
})
