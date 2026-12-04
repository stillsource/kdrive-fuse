package manifest_test

import (
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/stillsource/kdrive-fuse/pkg/infrastructure/manifest"
)

var _ = Describe("Lock", func() {
	It("lets one holder at a time, and frees the lock on unlock", func() {
		path := filepath.Join(GinkgoT().TempDir(), "state", "m.tsv")
		unlock, err := manifest.Lock(path)
		Expect(err).NotTo(HaveOccurred())

		_, err = manifest.Lock(path)
		Expect(err).To(MatchError(ContainSubstring("another kdrive sync")))

		unlock()
		again, err := manifest.Lock(path)
		Expect(err).NotTo(HaveOccurred())
		again()
	})
})
