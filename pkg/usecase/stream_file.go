package usecase

import (
	"context"
	"io"

	"github.com/stillsource/kdrive-fuse/pkg/service"
)

// StreamFile streams the remote content of a file from an offset, without the
// disk cache (for files too big to cache whole).
type StreamFile struct {
	files service.FileReader
}

func NewStreamFile(files service.FileReader) *StreamFile {
	return &StreamFile{files: files}
}

func (u *StreamFile) Execute(ctx context.Context, fileID, off int64) (io.ReadCloser, error) {
	return u.files.DownloadStream(ctx, fileID, off, 0)
}
