//go:build linux

package e2e_test

import (
	"os"
	"path/filepath"
	"syscall"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("kdrive-fuse daemon", func() {
	It("reads small and large files with no metrics set, and keeps its cache private", func() {
		srv := newServer()
		small := []byte("hello from the fake drive\n")
		big := randomBytes(bigSize, 1)
		srv.Seed("docs/a.txt", small)
		srv.Seed("big.bin", big)

		home := GinkgoT().TempDir()
		cache := filepath.Join(home, "cache-dir")
		Expect(os.Mkdir(cache, 0o755)).To(Succeed()) // made beforehand, like a unit's mkdir -p
		d := mount(srv, home, cache)

		Expect(os.ReadFile(filepath.Join(d.mnt, "docs", "a.txt"))).To(Equal(small))
		Expect(os.ReadFile(filepath.Join(d.mnt, "big.bin"))).To(Equal(big))
		Expect(d.alive()).To(BeTrue())

		st, err := os.Stat(cache)
		Expect(err).NotTo(HaveOccurred())
		Expect(st.Mode().Perm()).To(Equal(os.FileMode(0o700)))
		entries, err := os.ReadDir(cache)
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).NotTo(BeEmpty())
		for _, e := range entries {
			info, err := e.Info()
			Expect(err).NotTo(HaveOccurred())
			want := os.FileMode(0o600)
			if e.IsDir() { // the write buffers dir
				want = 0o700
			}
			Expect(info.Mode().Perm()).To(Equal(want), e.Name())
		}
	})

	It("exits on SIGTERM while a shell sits in the mount", func() {
		srv := newServer()
		srv.Seed("docs/a.txt", []byte("a"))
		home := GinkgoT().TempDir()
		cache := filepath.Join(home, "cache-dir")
		Expect(os.Mkdir(cache, 0o700)).To(Succeed())
		d := mount(srv, home, cache)

		busy, err := os.Open(filepath.Join(d.mnt, "docs")) // like a shell's cwd
		Expect(err).NotTo(HaveOccurred())
		defer busy.Close() //nolint:errcheck // test cleanup
		Expect(d.proc.Signal(syscall.SIGTERM)).To(Succeed())

		Eventually(d.alive, 10*time.Second, 50*time.Millisecond).Should(BeFalse())
		Expect(mounted(d.mnt)).To(BeFalse(), "no dead mount left behind")
	})

	It("frees the mount point on SIGTERM when busy, and still commits the open file", func() {
		srv := newServer()
		srv.Seed("docs/a.txt", []byte("a"))
		home := GinkgoT().TempDir()
		cache := filepath.Join(home, "cache-dir")
		Expect(os.Mkdir(cache, 0o700)).To(Succeed())
		d := mount(srv, home, cache)

		busy, err := os.Create(filepath.Join(d.mnt, "new.txt")) // like an editor holding a file
		Expect(err).NotTo(HaveOccurred())
		_, err = busy.WriteString("precious")
		Expect(err).NotTo(HaveOccurred())
		Expect(d.proc.Signal(syscall.SIGTERM)).To(Succeed())

		Eventually(func() bool { return mounted(d.mnt) }, 10*time.Second, 50*time.Millisecond).
			Should(BeFalse(), "the mount point is free while the file is still open")
		Expect(d.alive()).To(BeTrue(), "the daemon waits for the open file")
		Expect(busy.Close()).To(Succeed())
		Eventually(d.alive, 10*time.Second, 50*time.Millisecond).Should(BeFalse())
		_, content, ok := srv.Lookup("new.txt")
		Expect(ok).To(BeTrue())
		Expect(string(content)).To(Equal("precious"))
	})

	It("writes, edits, renames, moves and deletes through the mount", func() {
		srv := newServer()
		srv.Seed("docs/old.txt", []byte("old"))
		home := GinkgoT().TempDir()
		cache := filepath.Join(home, "cache-dir")
		Expect(os.Mkdir(cache, 0o700)).To(Succeed())
		d := mount(srv, home, cache)
		at := func(p string) string { return filepath.Join(d.mnt, p) }

		By("creating a small and a large file")
		big := randomBytes(bigSize, 2)
		Expect(os.WriteFile(at("new.txt"), []byte("new"), 0o644)).To(Succeed())
		Expect(os.WriteFile(at("big.bin"), big, 0o644)).To(Succeed())
		_, content, ok := srv.Lookup("new.txt")
		Expect(ok).To(BeTrue())
		Expect(string(content)).To(Equal("new"))
		info, content, ok := srv.Lookup("big.bin")
		Expect(ok).To(BeTrue())
		Expect(content).To(Equal(big))
		bigID := info.ID

		By("writing after a flush, like a shell redirect whose child exits")
		f, err := os.Create(at("log.txt"))
		Expect(err).NotTo(HaveOccurred())
		_, err = f.WriteString("one\n")
		Expect(err).NotTo(HaveOccurred())
		dup, err := syscall.Dup(int(f.Fd()))
		Expect(err).NotTo(HaveOccurred())
		Expect(syscall.Close(dup)).To(Succeed()) // closing a copy of the fd sends FLUSH
		_, err = f.WriteString("two\n")
		Expect(err).NotTo(HaveOccurred())
		Expect(f.Close()).To(Succeed())
		_, content, _ = srv.Lookup("log.txt")
		Expect(string(content)).To(Equal("one\ntwo\n"))
		_, _, ok = srv.Lookup("log (1).txt")
		Expect(ok).To(BeFalse(), "the second commit edits the file")

		By("editing the large file in place")
		big2 := randomBytes(bigSize, 3)
		Expect(os.WriteFile(at("big.bin"), big2, 0o644)).To(Succeed())
		info, content, _ = srv.Lookup("big.bin")
		Expect(info.ID).To(Equal(bigID), "an edit keeps the file id")
		Expect(content).To(Equal(big2))

		By("making a folder, renaming and moving into it")
		Expect(os.Mkdir(at("archive"), 0o755)).To(Succeed())
		Expect(os.Rename(at("docs/old.txt"), at("docs/renamed.txt"))).To(Succeed())
		Expect(os.Rename(at("docs/renamed.txt"), at("archive/renamed.txt"))).To(Succeed())
		_, content, ok = srv.Lookup("archive/renamed.txt")
		Expect(ok).To(BeTrue())
		Expect(string(content)).To(Equal("old"))
		_, _, ok = srv.Lookup("docs/old.txt")
		Expect(ok).To(BeFalse())

		By("renaming onto an existing file, which replaces it")
		Expect(os.WriteFile(at("archive/tmp.txt"), []byte("fresh"), 0o644)).To(Succeed())
		Expect(os.Rename(at("archive/tmp.txt"), at("archive/renamed.txt"))).To(Succeed())
		_, content, ok = srv.Lookup("archive/renamed.txt")
		Expect(ok).To(BeTrue())
		Expect(string(content)).To(Equal("fresh"))
		_, _, ok = srv.Lookup("archive/tmp.txt")
		Expect(ok).To(BeFalse())

		By("setting the mtime")
		when := time.Unix(1_600_000_000, 0)
		Expect(os.Chtimes(at("new.txt"), when, when)).To(Succeed())
		info, _, _ = srv.Lookup("new.txt")
		Expect(info.LastModifiedAt).To(Equal(when.Unix()))

		By("deleting a file and a folder")
		Expect(os.Remove(at("new.txt"))).To(Succeed())
		Expect(os.Remove(at("archive/renamed.txt"))).To(Succeed())
		Expect(os.Remove(at("archive"))).To(Succeed())
		for _, p := range []string{"new.txt", "archive"} {
			_, _, ok = srv.Lookup(p)
			Expect(ok).To(BeFalse(), p)
		}
		Expect(d.alive()).To(BeTrue())
	})
})
