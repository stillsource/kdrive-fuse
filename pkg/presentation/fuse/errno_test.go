package fuse

import (
	"context"
	"errors"
	"fmt"
	"syscall"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/stillsource/kdrive-fuse/pkg/domain"
)

var _ = DescribeTable("toErrno",
	func(err error, want syscall.Errno) {
		Expect(toErrno(fmt.Errorf("op: %w", err))).To(Equal(want))
	},
	Entry("not found", domain.ErrNotFound, syscall.ENOENT),
	Entry("conflict", domain.ErrConflict, syscall.EEXIST),
	Entry("auth", domain.ErrAuth, syscall.EACCES),
	Entry("validation", domain.ErrValidation, syscall.EINVAL),
	Entry("rate limit", domain.ErrRateLimit, syscall.EAGAIN),
	Entry("canceled", context.Canceled, syscall.EINTR),
	Entry("anything else", errors.New("boom"), syscall.EIO),
)
