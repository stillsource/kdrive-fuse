package desktopnotify

import (
	"errors"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Progress", func() {
	var (
		mu    sync.Mutex
		calls [][]string
	)
	// snapshot copies the calls recorded so far.
	snapshot := func() [][]string {
		mu.Lock()
		defer mu.Unlock()
		return append([][]string(nil), calls...)
	}
	last := func() []string {
		c := snapshot()
		if len(c) == 0 {
			return nil
		}
		return c[len(c)-1]
	}

	BeforeEach(func() {
		mu.Lock()
		calls = nil // a goroutine of the previous spec may still record
		mu.Unlock()
		oldRun, oldInterval := run, interval
		run = func(args ...string) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			calls = append(calls, args)
			return "7", nil
		}
		interval = 5 * time.Millisecond
		DeferCleanup(func() { run, interval = oldRun, oldInterval })
	})

	It("updates one notification, then replaces it with the result", func() {
		size := int64(minSize * 2)
		end := Progress("a.mkv", size, func() int64 { return size / 2 })
		Eventually(snapshot).ShouldNot(BeEmpty())
		end(nil)
		Eventually(last).Should(ContainElement("Uploaded a.mkv"))

		c := snapshot()
		first := c[0]
		Expect(first).To(ContainElements("Uploading a.mkv", "int:value:50"))
		Expect(first).NotTo(ContainElement("-r")) // the first call creates it
		Expect(first[len(first)-1]).To(HavePrefix("██████████░░░░░░░░░░ 50%\n"))
		Expect(c[len(c)-1]).To(ContainElements("-r", "7")) // the result replaces it
	})

	It("returns at once, even when notify-send is slow", func() {
		run = func(args ...string) (string, error) {
			time.Sleep(200 * time.Millisecond)
			mu.Lock()
			defer mu.Unlock()
			calls = append(calls, args)
			return "7", nil
		}
		end := Progress("slow", minSize, func() int64 { return 0 })
		time.Sleep(20 * time.Millisecond) // a tick is in flight
		start := time.Now()
		end(nil)
		Expect(time.Since(start)).To(BeNumerically("<", 150*time.Millisecond))
		Eventually(last, 3*time.Second).Should(ContainElement("Uploaded slow")) // shown later
	})

	It("shows nothing for a small upload or a short one", func() {
		Progress("small", minSize-1, func() int64 { return 0 })(nil)
		interval = time.Hour
		Progress("quick", minSize, func() int64 { return 0 })(nil)
		Consistently(snapshot, 50*time.Millisecond).Should(BeEmpty())
	})

	It("shows a failure even when the upload was short", func() {
		interval = time.Hour
		Progress("x", minSize, func() int64 { return 0 })(errors.New("boom"))
		Eventually(last).Should(ContainElements("Upload failed: x", "boom"))
		Expect(snapshot()).To(HaveLen(1))
	})
})

var _ = Describe("progressText", func() {
	It("shows the bar, the bytes, the rate and the time left", func() {
		Expect(progressText(250e6, 1e9, 10*time.Second)).To(Equal(
			"█████░░░░░░░░░░░░░░░ 25%\n250.0 MB / 1.0 GB · 25.0 MB/s · 30s left"))
	})
})
