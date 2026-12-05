package syncer_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/stillsource/kdrive-fuse/pkg/domain"
	"github.com/stillsource/kdrive-fuse/pkg/infrastructure/manifest"
	"github.com/stillsource/kdrive-fuse/pkg/syncer"
)

var _ = Describe("Push --refresh", func() {
	It("re-bootstraps and reconciles a stale remote id without re-uploading", func() {
		root := GinkgoT().TempDir()
		mpath := filepath.Join(GinkgoT().TempDir(), "m.tsv")
		Expect(os.WriteFile(filepath.Join(root, "a.jpg"), []byte("aaa"), 0o644)).To(Succeed())

		// Manifest pre-seeded with a STALE remote id for a.jpg.
		stale := manifest.New()
		stale.Set("a.jpg", manifest.Entry{Size: 3, LocalMtime: 1, RemoteID: 999, RemoteMtime: 50})
		Expect(stale.Save(mpath)).To(Succeed())

		// The remote actually has a.jpg as id 7, same size.
		files := &recordingFiles{folders: map[int64][]domain.FileInfo{
			1: {{ID: 7, Name: "a.jpg", Type: domain.FileTypeFile, Size: 3, LastModifiedAt: 100}},
		}}

		res, err := syncer.Push(context.Background(), syncer.PushOptions{LocalRoot: root, Jobs: 2, Refresh: true}, files, 1, mpath, &strings.Builder{})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Uploaded).To(Equal(0)) // size matches after re-bootstrap -> no upload

		got, err := manifest.Load(mpath)
		Expect(err).NotTo(HaveOccurred())
		e, ok := got.Get("a.jpg")
		Expect(ok).To(BeTrue())
		Expect(e.RemoteID).To(Equal(int64(7))) // reconciled from the fresh index
	})

	It("uploads again a tracked file that was deleted on the web", func() {
		root := GinkgoT().TempDir()
		mpath := filepath.Join(GinkgoT().TempDir(), "m.tsv")
		p := filepath.Join(root, "a.jpg")
		Expect(os.WriteFile(p, []byte("aaa"), 0o644)).To(Succeed())
		Expect(os.Chtimes(p, time.Unix(1, 0), time.Unix(1, 0))).To(Succeed())
		old := manifest.New()
		old.Set("a.jpg", manifest.Entry{Size: 3, LocalMtime: 1, RemoteID: 7, RemoteMtime: 100})
		Expect(old.Save(mpath)).To(Succeed())
		files := &recordingFiles{folders: map[int64][]domain.FileInfo{}} // a.jpg is gone remotely

		res, err := syncer.Push(context.Background(), syncer.PushOptions{LocalRoot: root, Jobs: 2, Refresh: true}, files, 1, mpath, &strings.Builder{})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Uploaded).To(Equal(1))
	})
})

// Entries with remote id 0, as some old manifests have for files above 16 MB (#47).
var _ = Describe("Push with remote id 0 in the manifest", func() {
	var (
		root, mpath string
		files       *recordingFiles
	)

	BeforeEach(func() {
		root = GinkgoT().TempDir()
		mpath = filepath.Join(GinkgoT().TempDir(), "m.tsv")
		files = &recordingFiles{folders: map[int64][]domain.FileInfo{
			1: {{ID: 7, Name: "big.bin", Type: domain.FileTypeFile, Size: 3, LastModifiedAt: 100}},
		}}
		old := manifest.New()
		old.Set("big.bin", manifest.Entry{Size: 3, LocalMtime: 1, RemoteID: 0, RemoteMtime: 0})
		Expect(old.Save(mpath)).To(Succeed())
	})

	push := func() syncer.Result {
		res, err := syncer.Push(context.Background(), syncer.PushOptions{LocalRoot: root, Jobs: 2, DeleteThreshold: 1}, files, 1, mpath, &strings.Builder{})
		Expect(err).NotTo(HaveOccurred())
		return res
	}

	writeLocal := func(content string, mtime int64) {
		p := filepath.Join(root, "big.bin")
		Expect(os.WriteFile(p, []byte(content), 0o644)).To(Succeed())
		Expect(os.Chtimes(p, time.Unix(mtime, 0), time.Unix(mtime, 0))).To(Succeed())
	}

	It("heals the id and transfers nothing when the file is unchanged", func() {
		writeLocal("aaa", 1)
		res := push()
		Expect(res.Uploaded + res.Overwritten).To(Equal(0))

		got, err := manifest.Load(mpath)
		Expect(err).NotTo(HaveOccurred())
		e, _ := got.Get("big.bin")
		Expect(e.RemoteID).To(Equal(int64(7)))
		Expect(e.RemoteMtime).To(Equal(int64(100)))
	})

	It("still pushes a local change of the same size", func() {
		writeLocal("bbb", 2)
		res := push()
		Expect(res.Overwritten).To(Equal(1))
		Expect(files.uploads).To(HaveLen(1))
		Expect(files.uploads[0].ExistingFileID).To(Equal(int64(7)))
	})

	It("deletes the remote file by its real id when it is gone locally", func() {
		res := push()
		Expect(res.Deleted).To(Equal(1))
		Expect(files.deleted).To(Equal([]int64{7}))
	})

	It("uploads the file again when it is gone remotely", func() {
		files.folders[1] = nil
		writeLocal("aaa", 1)
		res := push()
		Expect(res.Uploaded).To(Equal(1))
	})
})
