// Package desktopnotify shows the progress of long uploads in a desktop
// notification, through notify-send. A file manager shows a copy into the
// mount as done once the bytes reach the local buffer, and the upload only
// starts at close: this is the only feedback the user gets during it.
package desktopnotify

import (
	"context"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"
	"time"
)

// minSize is the smallest upload that gets a notification.
// shortcut: progress moves by whole accepted chunks (16 MiB, 4 in parallel),
// so a file near this size jumps from 0% to the result; count bytes as they
// are sent if small uploads need a smooth bar.
const minSize = 64 << 20

// barCells is the width of the text bar. Some daemons (noctalia) ignore the
// value hint, so the body draws the bar too.
const barCells = 20

var (
	interval = 2 * time.Second
	// run starts notify-send. A var for tests.
	run runner = func(args ...string) (string, error) {
		// notify-send -p waits for the daemon's reply: bound it.
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "notify-send", args...).Output()
		return strings.TrimSpace(string(out)), err
	}
)

// Progress has the signature of fuse.UploadProgress. done returns the bytes
// the server has accepted. The first notification comes after one interval,
// so a short upload shows nothing unless it fails. The returned func never
// blocks: the result is shown from the notification goroutine.
func Progress(name string, size int64, done func() int64) func(error) {
	if size < minSize {
		return func(error) {}
	}
	result := make(chan error, 1)
	// Read the package vars here, not in the goroutine: tests swap them.
	r, tick := run, time.NewTicker(interval)
	go func() {
		id := ""
		start := time.Now()
		defer tick.Stop()
		for {
			select {
			case err := <-result:
				switch {
				case err != nil:
					r.send(id, "Upload failed: "+name, err.Error(), "")
				case id != "":
					r.send(id, "Uploaded "+name, formatBytes(size), "")
				}
				return
			case <-tick.C:
				if len(result) > 0 {
					continue // select picks at random: the result goes first
				}
				n := min(done(), size)
				// Each tick renews the timeout, so the notification stays while
				// the upload runs and goes away if the daemon dies before the
				// result replaces it.
				id = r.send(id, "Uploading "+name, progressText(n, size, time.Since(start)), "10000",
					"-h", fmt.Sprintf("int:value:%d", n*100/size))
			}
		}
	}()
	return func(err error) { result <- err }
}

// runner runs notify-send with args and returns what it prints.
type runner func(args ...string) (string, error)

// send shows or replaces notification id and returns its id. timeout is in
// ms, empty for the daemon default.
func (r runner) send(id, title, body, timeout string, extra ...string) string {
	args := append([]string{"-p", "-a", "kDrive"}, extra...)
	if id != "" {
		args = append(args, "-r", id)
	}
	if timeout != "" {
		args = append(args, "-t", timeout)
	}
	out, err := r(append(args, title, body)...)
	if err != nil {
		slog.Debug("notify-send", "err", err)
		return id
	}
	return out
}

func progressText(n, size int64, elapsed time.Duration) string {
	full := int(n * barCells / size)
	s := fmt.Sprintf("%s%s %d%%\n%s / %s", strings.Repeat("█", full), strings.Repeat("░", barCells-full),
		n*100/size, formatBytes(n), formatBytes(size))
	if secs := elapsed.Seconds(); n > 0 && secs > 0 {
		rate := float64(n) / secs
		left := time.Duration(float64(size-n) / rate * float64(time.Second)).Round(time.Second)
		s += fmt.Sprintf(" · %s/s · %s left", formatBytes(int64(rate)), left)
	}
	return s
}

func formatBytes(n int64) string {
	switch {
	case n >= 1e9:
		return fmt.Sprintf("%.1f GB", float64(n)/1e9)
	case n >= 1e6:
		return fmt.Sprintf("%.1f MB", float64(n)/1e6)
	default:
		return fmt.Sprintf("%d B", n)
	}
}
