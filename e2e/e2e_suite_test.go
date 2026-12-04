//go:build linux

// Package e2e_test runs the real kdrive-fuse and kdrive binaries against the
// in-memory API of package fakekdrive. The daemon tests need FUSE: they are
// skipped when /dev/fuse or fusermount3 is missing, and fail instead on CI.
package e2e_test

import (
	"bytes"
	"context"
	"errors"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/stillsource/kdrive-fuse/e2e/fakekdrive"
)

const (
	token   = "e2e-token"
	driveID = "4242"
	// bigSize is above the 16 MiB upload-session threshold: two chunks.
	bigSize = 20 << 20
	// cliTimeout bounds one CLI run, so a hang fails the spec instead of
	// the whole go test run.
	cliTimeout = 2 * time.Minute
)

var binDir string

func TestE2E(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "e2e suite")
}

var _ = BeforeSuite(func() {
	binDir = GinkgoT().TempDir()
	build := exec.Command("go", "build", "-race", "-o", binDir+"/", "../cmd/kdrive-fuse", "../cmd/kdrive")
	build.Stdout, build.Stderr = GinkgoWriter, GinkgoWriter
	Expect(build.Run()).To(Succeed())
})

// api is the kDrive API the binaries talk to: the fake, or the real one in
// the live specs.
type api interface {
	// apiEnv returns the KDRIVE_* vars that point the binaries at it.
	apiEnv() []string
}

// fakeAPI is the in-memory API of package fakekdrive.
type fakeAPI struct{ *fakekdrive.Server }

func (f fakeAPI) apiEnv() []string {
	return []string{
		"KDRIVE_API_TOKEN=" + token,
		"KDRIVE_DRIVE_ID=" + driveID,
		"KDRIVE_BASE_URL=" + f.BaseURL(),
		"KDRIVE_UPLOAD_BASE_URL=" + f.BaseURL(),
	}
}

// newServer starts a fake API and checks, at the end of the spec, that the
// binaries called no route the fake doesn't know.
func newServer() fakeAPI {
	srv := fakekdrive.New(token, driveID)
	DeferCleanup(func() {
		Expect(srv.Unhandled()).To(BeEmpty(), "routes missing from the fake")
		srv.Close()
	})
	return fakeAPI{srv}
}

// env is a clean environment: the user's own KDRIVE_* vars must not leak in.
func env(srv api, home string, extra ...string) []string {
	e := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"XDG_STATE_HOME=" + filepath.Join(home, "state"),
		"XDG_CACHE_HOME=" + filepath.Join(home, "cache"),
		"KDRIVE_CACHE_TTL_SECONDS=1",
	}
	return append(append(e, srv.apiEnv()...), extra...)
}

// kdrive runs the CLI and returns its stdout, stderr and exit code.
func kdrive(srv api, home string, args ...string) (string, string, int) {
	ctx, cancel := context.WithTimeout(context.Background(), cliTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(binDir, "kdrive"), args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	cmd.Env = env(srv, home)
	cmd.Dir = home // keep a .env of the repo out of the way
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	code := 0
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		code = exitErr.ExitCode()
	} else {
		Expect(err).NotTo(HaveOccurred())
	}
	GinkgoWriter.Printf("kdrive %v -> %d\nstdout:\n%s\nstderr:\n%s\n", args, code, out.String(), errb.String())
	return out.String(), errb.String(), code
}

// daemon is a running kdrive-fuse process with its mount point.
type daemon struct {
	mnt  string
	done chan struct{} // closed when the process exits
}

// mount starts kdrive-fuse on a fresh mount point and unmounts it at the end
// of the spec. cacheDir must exist.
func mount(srv api, home, cacheDir string) *daemon {
	requireFUSE()
	d := &daemon{mnt: filepath.Join(home, "mnt"), done: make(chan struct{})}
	Expect(os.MkdirAll(d.mnt, 0o755)).To(Succeed())
	cmd := exec.Command(filepath.Join(binDir, "kdrive-fuse"))
	// If go test dies before the cleanups run, the daemon exits with it.
	// Its mount may then stay behind until a fusermount3 -uz.
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
	cmd.Env = env(srv, home, "KDRIVE_MOUNT="+d.mnt, "KDRIVE_DISK_CACHE_DIR="+cacheDir)
	cmd.Dir = home
	cmd.Stdout, cmd.Stderr = GinkgoWriter, GinkgoWriter
	Expect(cmd.Start()).To(Succeed())
	go func() { _ = cmd.Wait(); close(d.done) }()
	DeferCleanup(func() {
		_ = exec.Command("fusermount3", "-u", d.mnt).Run()
		select {
		case <-d.done:
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			_ = exec.Command("fusermount3", "-uz", d.mnt).Run()
		}
	})
	Eventually(func() bool { return mounted(d.mnt) }, 10*time.Second, 50*time.Millisecond).
		Should(BeTrue(), "kdrive-fuse did not mount")
	return d
}

// alive reports whether the daemon is still running.
func (d *daemon) alive() bool {
	select {
	case <-d.done:
		return false
	default:
		return true
	}
}

func requireFUSE() {
	// On CI a missing FUSE must fail: a skip would leave the job green
	// without a single mount.
	skip := Skip
	if os.Getenv("CI") != "" {
		skip = func(msg string, _ ...int) { Fail(msg) }
	}
	if _, err := os.Stat("/dev/fuse"); err != nil {
		skip("no /dev/fuse")
	}
	if _, err := exec.LookPath("fusermount3"); err != nil {
		skip("no fusermount3")
	}
}

func mounted(mnt string) bool {
	data, err := os.ReadFile("/proc/self/mountinfo")
	return err == nil && strings.Contains(string(data), " "+mnt+" ")
}

// randomBytes returns n reproducible pseudo-random bytes.
func randomBytes(n int, seed uint64) []byte {
	r := rand.New(rand.NewPCG(seed, seed))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return b
}
