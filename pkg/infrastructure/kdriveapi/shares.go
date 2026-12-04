package kdriveapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	scerr "github.com/scality/go-errors"

	"github.com/stillsource/kdrive-fuse/pkg/domain"
)

// SharesService implements the Sharer port against the live kDrive API.
type SharesService struct {
	client *Client
}

// Publish returns the public link of fileID, creating it if it has none.
// See the kDrive API quirks in CLAUDE.md for the /link route.
func (s *SharesService) Publish(ctx context.Context, fileID int64) (domain.ShareInfo, error) {
	if err := domain.ValidateFileID(fileID); err != nil {
		return domain.ShareInfo{}, err
	}
	endpoint := fmt.Sprintf("/files/%d/link", fileID)
	var resp struct {
		Data domain.ShareInfo `json:"data"`
	}
	err := s.client.decodeJSON(ctx, http.MethodGet, endpoint, nil, &resp)
	if errors.Is(err, domain.ErrNotFound) {
		err = s.client.decodeJSON(ctx, http.MethodPost, endpoint+"?right=public", nil, &resp)
		// A retried POST, or a concurrent share, finds the link already
		// created: read it instead of failing.
		if err != nil && s.client.decodeJSON(ctx, http.MethodGet, endpoint, nil, &resp) == nil {
			err = nil
		}
	}
	if err != nil {
		return domain.ShareInfo{}, err
	}
	if resp.Data.ShareURL == "" {
		return domain.ShareInfo{}, scerr.Wrap(domain.ErrServer, scerr.WithDetail("share link reply has no url"))
	}
	return resp.Data, nil
}

// Revoke deletes the public link of fileID. A file with no link is already in
// the wanted state, so that is not an error.
func (s *SharesService) Revoke(ctx context.Context, fileID int64) error {
	if err := domain.ValidateFileID(fileID); err != nil {
		return err
	}
	var resp struct{}
	err := s.client.decodeJSON(ctx, http.MethodDelete, fmt.Sprintf("/files/%d/link", fileID), nil, &resp)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	return err
}
