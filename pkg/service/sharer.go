package service

import (
	"context"

	"github.com/stillsource/kdrive-fuse/pkg/domain"
)

// Sharer publishes and revokes the public share link of a file.
type Sharer interface {
	Publish(ctx context.Context, fileID int64) (domain.ShareInfo, error)
	Revoke(ctx context.Context, fileID int64) error
}
