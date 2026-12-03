//go:build linux

package e2e_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("kdrive sync", func() {
	var home, local string

	BeforeEach(func() {
		home = GinkgoT().TempDir()
		local = filepath.Join(home, "local")
		Expect(os.Mkdir(local, 0o755)).To(Succeed())
	})

	// write creates a local file with a fixed mtime, so a change is always seen.
	write := func(rel string, content []byte, mtime int64) {
		p := filepath.Join(local, rel)
		Expect(os.MkdirAll(filepath.Dir(p), 0o755)).To(Succeed())
		Expect(os.WriteFile(p, content, 0o644)).To(Succeed())
		Expect(os.Chtimes(p, time.Unix(mtime, 0), time.Unix(mtime, 0))).To(Succeed())
	}

	// manifestIDs returns the remote id of each manifest entry.
	manifestIDs := func() map[string]string {
		files, err := filepath.Glob(filepath.Join(home, "state", "kdrive", "*.tsv"))
		Expect(err).NotTo(HaveOccurred())
		Expect(files).To(HaveLen(1))
		data, err := os.ReadFile(files[0])
		Expect(err).NotTo(HaveOccurred())
		ids := map[string]string{}
		for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
			if f := strings.Split(line, "\t"); len(f) == 5 {
				ids[f[4]] = f[2]
			}
		}
		return ids
	}

	It("pushes new files, then a same-size edit of a large file", func() {
		srv := newServer()
		big := randomBytes(bigSize, 4)
		write("docs/a.txt", []byte("aaa"), 1_000)
		write("big.bin", big, 1_000)

		out, _, code := kdrive(srv, home, "sync", local, "Backup")
		Expect(code).To(Equal(0))
		Expect(out).To(ContainSubstring("synced: 2 uploaded"))
		_, content, _ := srv.Lookup("Backup/big.bin")
		Expect(content).To(Equal(big))
		for rel, id := range manifestIDs() {
			Expect(id).NotTo(Equal("0"), "manifest id of "+rel)
		}

		out, _, code = kdrive(srv, home, "sync", local, "Backup")
		Expect(code).To(Equal(0))
		Expect(out).To(ContainSubstring("synced: 0 uploaded, 0 overwritten"))

		big2 := randomBytes(bigSize, 5)
		write("big.bin", big2, 2_000)
		out, _, code = kdrive(srv, home, "sync", local, "Backup")
		Expect(code).To(Equal(0))
		Expect(out).To(ContainSubstring("1 overwritten"))
		_, content, _ = srv.Lookup("Backup/big.bin")
		Expect(content).To(Equal(big2))
	})

	It("deletes on the remote a file deleted locally", func() {
		srv := newServer()
		write("a.txt", []byte("a"), 1_000)
		write("b.txt", []byte("b"), 1_000)
		_, _, code := kdrive(srv, home, "sync", local, "Backup")
		Expect(code).To(Equal(0))

		Expect(os.Remove(filepath.Join(local, "b.txt"))).To(Succeed())
		out, _, code := kdrive(srv, home, "sync", "--delete-threshold", "1", local, "Backup")
		Expect(code).To(Equal(0))
		Expect(out).To(ContainSubstring("1 deleted"))
		_, _, ok := srv.Lookup("Backup/b.txt")
		Expect(ok).To(BeFalse())
	})

	It("pulls a remote tree, large file included", func() {
		srv := newServer()
		big := randomBytes(bigSize, 6)
		srv.Seed("Photos/2026/big.bin", big)
		srv.Seed("Photos/readme.txt", []byte("hi"))

		out, _, code := kdrive(srv, home, "sync", "--pull", local, "Photos")
		Expect(code).To(Equal(0))
		Expect(out).To(ContainSubstring("pulled: 2 downloaded"))
		Expect(os.ReadFile(filepath.Join(local, "2026", "big.bin"))).To(Equal(big))
		Expect(os.ReadFile(filepath.Join(local, "readme.txt"))).To(Equal([]byte("hi")))
	})

	It("pulls a folder with more entries than one listing page", func() {
		srv := newServer()
		const n = 501 // the client lists 500 entries per page
		for i := range n {
			srv.Seed(fmt.Sprintf("Many/f%03d.txt", i), []byte("x"))
		}
		out, _, code := kdrive(srv, home, "sync", "--pull", local, "Many")
		Expect(code).To(Equal(0))
		Expect(out).To(ContainSubstring(fmt.Sprintf("pulled: %d downloaded", n)))
		entries, err := os.ReadDir(local)
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(HaveLen(n))
	})

	It("applies a local and a remote change in one two-way run", func() {
		srv := newServer()
		write("local.txt", []byte("v1"), 1_000)
		write("remote.txt", []byte("v1"), 1_000)
		_, _, code := kdrive(srv, home, "sync", "--two-way", local, "Shared")
		Expect(code).To(Equal(0))

		write("local.txt", []byte("v2 from local"), 2_000)
		srv.Seed("Shared/remote.txt", []byte("v2 from remote"))
		out, _, code := kdrive(srv, home, "sync", "--two-way", local, "Shared")
		Expect(code).To(Equal(0))
		Expect(out).To(ContainSubstring("two-way: 1 pushed, 1 pulled, 0 conflicts, 0 failed"))
		_, content, _ := srv.Lookup("Shared/local.txt")
		Expect(string(content)).To(Equal("v2 from local"))
		Expect(os.ReadFile(filepath.Join(local, "remote.txt"))).To(Equal([]byte("v2 from remote")))
	})

	DescribeTable("--verify also runs with --dry-run",
		func(mode ...string) {
			srv := newServer()
			write("a.txt", []byte("a"), 1_000)
			_, _, code := kdrive(srv, home, "sync", local, "Backup")
			Expect(code).To(Equal(0))

			args := append([]string{"sync"}, mode...)
			out, _, code := kdrive(srv, home, append(args, "--dry-run", "--verify", local, "Backup")...)
			Expect(code).To(Equal(0))
			Expect(out).To(ContainSubstring("verify: ok=1 missing-remote=0 missing-local=0 sizediff=0"))
		},
		Entry("push"),
		Entry("pull", "--pull"),
		Entry("two-way", "--two-way"),
	)
})
