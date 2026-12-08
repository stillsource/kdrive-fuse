package desktopnotify

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestDesktopNotify(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "DesktopNotify Suite")
}
