package fuse

import (
	"context"
	"errors"
	"syscall"

	"github.com/stillsource/kdrive-fuse/pkg/domain"
)

// toErrno maps an error of the remote to the errno a program expects, so
// mkdir on an existing name says "File exists" and not "Input/output error".
func toErrno(err error) syscall.Errno {
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return syscall.ENOENT
	case errors.Is(err, domain.ErrConflict):
		return syscall.EEXIST
	case errors.Is(err, domain.ErrAuth):
		return syscall.EACCES
	case errors.Is(err, domain.ErrValidation):
		return syscall.EINVAL
	case errors.Is(err, domain.ErrRateLimit):
		return syscall.EAGAIN
	case errors.Is(err, context.Canceled):
		return syscall.EINTR
	default:
		return syscall.EIO
	}
}
