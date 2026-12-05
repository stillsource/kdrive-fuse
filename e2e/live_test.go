//go:build linux && live

package e2e_test

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/stillsource/kdrive-fuse/pkg/infrastructure/kdriveapi"
	"github.com/stillsource/kdrive-fuse/pkg/infrastructure/remoteindex"
)

// The live specs run the binaries against the real kDrive API, in a fresh
// folder under KDRIVE_E2E_FOLDER_ID that is purged at the end. They need
// the build tag live and KDRIVE_API_TOKEN, KDRIVE_DRIVE_ID and
// KDRIVE_E2E_FOLDER_ID in the environment. Run them with make test-e2e-live.

// staleRun is the age after which a run folder left by a crashed run is
// purged by the next one.
const staleRun = 24 * time.Hour

// runName matches the folders this suite creates. Their age is read from the
// name: the v2 listing returns no created_at for a folder.
var runName = regexp.MustCompile(`^run-(\d{8}-\d{6})-\d+$`)

// liveAPI is the real kDrive API, rooted at the folder of this run.
type liveAPI struct {
	token, driveID string
	root           int64
}

func (l liveAPI) apiEnv() []string {
	return []string{
		"KDRIVE_API_TOKEN=" + l.token,
		"KDRIVE_DRIVE_ID=" + l.driveID,
		"KDRIVE_ROOT_FOLDER_ID=" + strconv.FormatInt(l.root, 10),
	}
}

var _ = Describe("against the real kDrive API", Label("live"), Ordered, func() {
	var (
		live   liveAPI
		client *kdriveapi.Client
		ctx    = context.Background()
		// trashed holds what a spec deleted on its own, purged at the end
		// along with the run folder.
		trashed []int64
	)

	// purge deletes an entry for good, so runs don't fill the trash.
	purge := func(id int64) error {
		if err := client.Files.Delete(ctx, id); err != nil {
			return err
		}
		return client.Files.PurgeTrash(ctx, id)
	}

	// index lists every file under the run folder, by path.
	index := func() map[string]remoteindex.Entry {
		idx, err := remoteindex.Build(ctx, client.Files, live.root)
		Expect(err).NotTo(HaveOccurred())
		return idx
	}

	// download returns the remote content of the file at rel.
	download := func(rel string) []byte {
		e, ok := index()[rel]
		Expect(ok).To(BeTrue(), "%s is missing on kDrive", rel)
		rc, err := client.Files.DownloadStream(ctx, e.ID, 0, 0)
		Expect(err).NotTo(HaveOccurred())
		defer rc.Close() //nolint:errcheck // test cleanup
		data, err := io.ReadAll(rc)
		Expect(err).NotTo(HaveOccurred())
		return data
	}

	// idOf returns the id of the file at rel, to purge it once deleted.
	idOf := func(rel string) int64 {
		e, ok := index()[rel]
		Expect(ok).To(BeTrue(), "%s is missing on kDrive", rel)
		return e.ID
	}

	BeforeAll(func() {
		for _, k := range []string{"KDRIVE_API_TOKEN", "KDRIVE_DRIVE_ID", "KDRIVE_E2E_FOLDER_ID"} {
			Expect(os.Getenv(k)).NotTo(BeEmpty(), k+" is required by the live specs")
		}
		parent, err := strconv.ParseInt(os.Getenv("KDRIVE_E2E_FOLDER_ID"), 10, 64)
		Expect(err).NotTo(HaveOccurred())
		Expect(parent).NotTo(Equal(int64(1)), "KDRIVE_E2E_FOLDER_ID must be a dedicated folder, not the drive root")
		live = liveAPI{token: os.Getenv("KDRIVE_API_TOKEN"), driveID: os.Getenv("KDRIVE_DRIVE_ID")}
		client = kdriveapi.New(live.token, live.driveID)

		children, err := client.Files.List(ctx, parent)
		Expect(err).NotTo(HaveOccurred())
		for _, c := range children {
			m := runName.FindStringSubmatch(c.Name)
			if m == nil || !c.IsDir() {
				continue
			}
			started, err := time.Parse("20060102-150405", m[1])
			if err == nil && time.Since(started) > staleRun {
				// A failure here must not block every later run.
				if err := purge(c.ID); err != nil {
					GinkgoWriter.Printf("purge stale %s: %v\n", c.Name, err)
				}
			}
		}

		name := fmt.Sprintf("run-%s-%d", time.Now().UTC().Format("20060102-150405"), os.Getpid())
		run, err := client.Files.Mkdir(ctx, parent, name)
		Expect(err).NotTo(HaveOccurred())
		live.root = run.ID
		DeferCleanup(func() {
			Expect(purge(run.ID)).To(Succeed())
			for _, id := range trashed {
				Expect(client.Files.PurgeTrash(ctx, id)).To(Succeed())
			}
		})
	})

	It("pushes, edits, deletes and pulls back with kdrive sync", func() {
		home := GinkgoT().TempDir()
		local := filepath.Join(home, "local")
		big := randomBytes(bigSize, 10)
		write := func(rel string, content []byte, mtime int64) {
			p := filepath.Join(local, rel)
			Expect(os.MkdirAll(filepath.Dir(p), 0o755)).To(Succeed())
			Expect(os.WriteFile(p, content, 0o644)).To(Succeed())
			Expect(os.Chtimes(p, time.Unix(mtime, 0), time.Unix(mtime, 0))).To(Succeed())
		}
		write("a.txt", []byte("alpha"), 1_700_000_000)
		write("dir/b.txt", []byte("bravo"), 1_700_000_000)
		write("big.bin", big, 1_700_000_000)

		By("pushing a new tree")
		_, _, code := kdrive(live, home, "sync", local, "sync")
		Expect(code).To(Equal(0))
		idx := index()
		Expect(idx).To(HaveKeyWithValue("sync/a.txt", HaveField("Size", int64(5))))
		Expect(idx).To(HaveKeyWithValue("sync/dir/b.txt", HaveField("Size", int64(5))))
		Expect(idx).To(HaveKeyWithValue("sync/big.bin", HaveField("Size", int64(bigSize))))

		By("pushing a same-size edit of the large file")
		big2 := randomBytes(bigSize, 11)
		write("big.bin", big2, 1_700_000_100)
		_, _, code = kdrive(live, home, "sync", local, "sync")
		Expect(code).To(Equal(0))
		Expect(download("sync/big.bin")).To(Equal(big2))

		By("pushing a delete")
		trashed = append(trashed, idOf("sync/a.txt"))
		Expect(os.Remove(filepath.Join(local, "a.txt"))).To(Succeed())
		// 1 of 3 files is above the default 20% delete guard.
		_, _, code = kdrive(live, home, "sync", "--delete-threshold", "1", local, "sync")
		Expect(code).To(Equal(0))
		Expect(index()).NotTo(HaveKey("sync/a.txt"))

		By("pulling the tree into an empty folder")
		pulled := filepath.Join(home, "pulled")
		Expect(os.Mkdir(pulled, 0o755)).To(Succeed())
		_, _, code = kdrive(live, home, "sync", "--pull", pulled, "sync")
		Expect(code).To(Equal(0))
		Expect(os.ReadFile(filepath.Join(pulled, "dir/b.txt"))).To(Equal([]byte("bravo")))
		Expect(os.ReadFile(filepath.Join(pulled, "big.bin"))).To(Equal(big2))
		Expect(filepath.Join(pulled, "a.txt")).NotTo(BeAnExistingFile())
	})

	It("restores and purges from the trash, and shares a file, with the CLI", func() {
		home := GinkgoT().TempDir()
		local := filepath.Join(home, "local")
		Expect(os.MkdirAll(local, 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(local, "keep.txt"), []byte("keep"), 0o644)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(local, "share.txt"), []byte("share"), 0o644)).To(Succeed())
		_, _, code := kdrive(live, home, "sync", local, "cli")
		Expect(code).To(Equal(0))
		listed := func(id int64) bool {
			out, _, code := kdrive(live, home, "trash", "list")
			Expect(code).To(Equal(0))
			return strings.Contains(out, fmt.Sprintf("\t%d\t", id))
		}

		// trash empty is left out: it would empty the trash of the whole drive.
		By("restoring a deleted file")
		id := idOf("cli/keep.txt")
		// Purge it even if the spec fails while it sits in the trash. The
		// error is expected when the spec already purged it.
		DeferCleanup(func() { _ = client.Files.PurgeTrash(ctx, id) })
		Expect(client.Files.Delete(ctx, id)).To(Succeed())
		Expect(listed(id)).To(BeTrue())
		_, _, code = kdrive(live, home, "trash", "restore", strconv.FormatInt(id, 10))
		Expect(code).To(Equal(0))
		Expect(idOf("cli/keep.txt")).To(Equal(id))

		By("purging a deleted file")
		Expect(client.Files.Delete(ctx, id)).To(Succeed())
		_, _, code = kdrive(live, home, "trash", "purge", strconv.FormatInt(id, 10), "--yes")
		Expect(code).To(Equal(0))
		Expect(listed(id)).To(BeFalse())

		By("sharing a file, twice")
		out, _, code := kdrive(live, home, "share", "cli/share.txt")
		Expect(code).To(Equal(0))
		url := strings.TrimSpace(out)
		Expect(url).To(HavePrefix("https://"))
		out, _, code = kdrive(live, home, "share", "cli/share.txt")
		Expect(code).To(Equal(0))
		Expect(strings.TrimSpace(out)).To(Equal(url), "a second share reuses the link")

		By("revoking the link, twice")
		_, _, code = kdrive(live, home, "share", "--revoke", "cli/share.txt")
		Expect(code).To(Equal(0))
		_, _, code = kdrive(live, home, "share", "--revoke", "cli/share.txt")
		Expect(code).To(Equal(0), "no link left is not an error")
	})

	It("reads, writes, renames and deletes through the mount", func() {
		home := GinkgoT().TempDir()
		cache := filepath.Join(home, "cache-dir")
		Expect(os.Mkdir(cache, 0o700)).To(Succeed())
		d := mount(live, home, cache)
		at := func(p string) string { return filepath.Join(d.mnt, p) }
		Expect(os.Mkdir(at("mnt"), 0o755)).To(Succeed())

		By("creating a small and a large file")
		big := randomBytes(bigSize, 12)
		Expect(os.WriteFile(at("mnt/new.txt"), []byte("new"), 0o644)).To(Succeed())
		Expect(os.WriteFile(at("mnt/big.bin"), big, 0o644)).To(Succeed())
		Expect(download("mnt/new.txt")).To(Equal([]byte("new")))
		Expect(download("mnt/big.bin")).To(Equal(big))

		By("editing the large file in place and reading it back")
		big2 := randomBytes(bigSize, 13)
		Expect(os.WriteFile(at("mnt/big.bin"), big2, 0o644)).To(Succeed())
		Expect(download("mnt/big.bin")).To(Equal(big2))
		Expect(os.ReadFile(at("mnt/big.bin"))).To(Equal(big2))

		By("reading the large file from an offset, as the mount streams it")
		rc, err := client.Files.DownloadStream(ctx, idOf("mnt/big.bin"), 3<<20, 0)
		Expect(err).NotTo(HaveOccurred(), "the API must answer a Range with 206")
		head := make([]byte, 100)
		_, err = io.ReadFull(rc, head)
		Expect(rc.Close()).To(Succeed())
		Expect(err).NotTo(HaveOccurred())
		Expect(head).To(Equal(big2[3<<20 : 3<<20+100]))

		By("renaming onto an existing file, which replaces it")
		trashed = append(trashed, idOf("mnt/new.txt"))
		Expect(os.WriteFile(at("mnt/tmp.txt"), []byte("fresh"), 0o644)).To(Succeed())
		Expect(os.Rename(at("mnt/tmp.txt"), at("mnt/new.txt"))).To(Succeed())
		Expect(download("mnt/new.txt")).To(Equal([]byte("fresh")))
		Expect(index()).NotTo(HaveKey("mnt/tmp.txt"))
		Expect(index()).NotTo(HaveKey("mnt/new (1).txt"))

		By("moving into a new folder")
		Expect(os.Mkdir(at("mnt/archive"), 0o755)).To(Succeed())
		Expect(os.Rename(at("mnt/new.txt"), at("mnt/archive/new.txt"))).To(Succeed())
		Expect(download("mnt/archive/new.txt")).To(Equal([]byte("fresh")))

		By("setting the mtime")
		when := time.Unix(1_600_000_000, 0)
		Expect(os.Chtimes(at("mnt/big.bin"), when, when)).To(Succeed())
		Expect(index()).To(HaveKeyWithValue("mnt/big.bin", HaveField("Mtime", when.Unix())))

		By("deleting a file and a folder")
		archive, err := remoteindex.ResolveDir(ctx, client.Files, live.root, "mnt/archive")
		Expect(err).NotTo(HaveOccurred())
		trashed = append(trashed, idOf("mnt/archive/new.txt"), archive)
		Expect(os.Remove(at("mnt/archive/new.txt"))).To(Succeed())
		Expect(os.Remove(at("mnt/archive"))).To(Succeed())
		Expect(index()).NotTo(HaveKey("mnt/archive/new.txt"))
		Expect(d.alive()).To(BeTrue())
	})
})
