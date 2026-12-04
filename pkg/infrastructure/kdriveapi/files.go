package kdriveapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"time"

	scerr "github.com/scality/go-errors"

	"github.com/stillsource/kdrive-fuse/pkg/domain"
	"github.com/stillsource/kdrive-fuse/pkg/infrastructure/kdriveapi/internal/hash"
	"github.com/stillsource/kdrive-fuse/pkg/service"
)

// FilesService implements the file service ports against the live kDrive API.
type FilesService struct {
	client *Client
}

func (c *Client) addUploaded(n int64) {
	if c.metrics != nil {
		c.metrics.AddBytesUploaded(n)
	}
}

type countingReadCloser struct {
	rc  io.ReadCloser
	add func(int64)
}

func (c countingReadCloser) Read(p []byte) (int, error) {
	n, err := c.rc.Read(p)
	if n > 0 {
		c.add(int64(n))
	}
	return n, err
}

func (c countingReadCloser) Close() error { return c.rc.Close() }

// listPageSize is the per-page parameter used by List (kDrive's default is 10).
const listPageSize = 500

// List returns the direct children of folderID, paging until exhausted.
func (s *FilesService) List(ctx context.Context, folderID int64) ([]domain.FileInfo, error) {
	if err := domain.ValidateFolderID(folderID); err != nil {
		return nil, err
	}
	var all []domain.FileInfo
	for page := 1; ; page++ {
		var resp struct {
			Data []domain.FileInfo `json:"data"`
		}
		endpoint := fmt.Sprintf("/files/%d/files?per_page=%d&page=%d", folderID, listPageSize, page)
		if err := s.client.decodeJSON(ctx, http.MethodGet, endpoint, nil, &resp); err != nil {
			return nil, err
		}
		all = append(all, resp.Data...)
		if len(resp.Data) < listPageSize {
			break
		}
	}
	return all, nil
}

// Stat fetches full metadata for a single file or directory.
func (s *FilesService) Stat(ctx context.Context, fileID int64) (domain.FileInfo, error) {
	if err := domain.ValidateFileID(fileID); err != nil {
		return domain.FileInfo{}, err
	}
	var resp struct {
		Data domain.FileInfo `json:"data"`
	}
	endpoint := fmt.Sprintf("/files/%d", fileID)
	if err := s.client.decodeJSON(ctx, http.MethodGet, endpoint, nil, &resp); err != nil {
		return domain.FileInfo{}, err
	}
	return resp.Data, nil
}

// Download fetches the full content of a file into memory.
// Small files only; for large files use DownloadStream.
func (s *FilesService) Download(ctx context.Context, fileID int64) ([]byte, error) {
	rc, err := s.DownloadStream(ctx, fileID, 0, 0)
	if err != nil {
		return nil, err
	}
	defer rc.Close() //nolint:errcheck // cleanup only
	data, err := io.ReadAll(rc)
	if err != nil {
		return nil, scerr.Wrap(domain.ErrServer,
			scerr.WithDetailf("read download body: %v", err),
			scerr.CausedBy(err),
		)
	}
	return data, nil
}

// DownloadStream returns a streaming reader for file content.
// If length > 0, requests Range bytes=off-(off+length-1).
// If length == 0 and off > 0, requests Range bytes=off-.
// If length == 0 and off == 0, returns the full body.
// Caller must Close.
func (s *FilesService) DownloadStream(ctx context.Context, fileID, off, length int64) (io.ReadCloser, error) {
	if err := domain.ValidateFileID(fileID); err != nil {
		return nil, err
	}
	endpoint := fmt.Sprintf("/files/%d/download", fileID)
	var headers map[string]string
	switch {
	case length > 0:
		headers = map[string]string{"Range": fmt.Sprintf("bytes=%d-%d", off, off+length-1)}
	case off > 0:
		headers = map[string]string{"Range": fmt.Sprintf("bytes=%d-", off)}
	}
	ctx, cancel := context.WithCancelCause(ctx)
	resp, err := s.client.doRaw(ctx, s.client.stream, http.MethodGet,
		s.client.baseURL+"/"+s.client.driveID+endpoint,
		"", nil, headers)
	if err != nil {
		cancel(nil)
		return nil, err
	}
	// A 200 to a Range request is the file from byte 0: the caller would
	// read the wrong bytes.
	if headers != nil && resp.StatusCode != http.StatusPartialContent {
		_ = resp.Body.Close()
		cancel(nil)
		return nil, scerr.Wrap(domain.ErrServer,
			scerr.WithDetail(fmt.Sprintf("download range ignored: status %d", resp.StatusCode)))
	}
	var body io.ReadCloser = cancelOnClose{newIdleReader(ctx, resp.Body, s.client.idleTimeout, cancel), cancel}
	if s.client.metrics != nil {
		body = countingReadCloser{body, s.client.metrics.AddBytesDownloaded}
	}
	return body, nil
}

// errStalled is the cause of a transfer cut by an idleReader.
var errStalled = errors.New("transfer stalled")

// idleReader cancels its request when no byte goes through it for d, so a
// stalled transfer fails instead of hanging. It stops watching at EOF.
type idleReader struct {
	io.ReadCloser
	ctx   context.Context
	timer *time.Timer
	d     time.Duration
}

func newIdleReader(ctx context.Context, rc io.ReadCloser, d time.Duration, cancel context.CancelCauseFunc) *idleReader {
	timer := time.AfterFunc(d, func() { cancel(errStalled) })
	return &idleReader{ReadCloser: rc, ctx: ctx, timer: timer, d: d}
}

func (r *idleReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if n > 0 {
		r.timer.Reset(r.d)
	}
	if err != nil {
		r.timer.Stop()
		err = stalledErr(r.ctx, err)
	}
	return n, err
}

// Close stops watching. It leaves the context alone: the transport closes a
// request body before the response is read.
func (r *idleReader) Close() error {
	r.timer.Stop()
	return r.ReadCloser.Close()
}

// modifiedOrNow returns modifiedAt, or now when it is not set.
func modifiedOrNow(modifiedAt, now int64) int64 {
	if modifiedAt > 0 {
		return modifiedAt
	}
	return now
}

// doUpload sends req on the upload client. ResponseHeaderTimeout only starts
// once the body is sent, so the body goes through an idleReader: a server
// that stops reading it fails the request instead of hanging it.
func (c *Client) doUpload(req *http.Request) (*http.Response, error) {
	if req.Body == nil || req.Body == http.NoBody {
		return c.uploadHTTP.Do(req)
	}
	ctx, cancel := context.WithCancelCause(req.Context())
	req = req.WithContext(ctx)
	req.Body = newIdleReader(ctx, req.Body, c.idleTimeout, cancel)
	resp, err := c.uploadHTTP.Do(req)
	if err != nil {
		err = stalledErr(ctx, err)
		cancel(nil)
		return nil, err
	}
	resp.Body = cancelOnClose{resp.Body, cancel}
	return resp, nil
}

// cancelOnClose releases the request context of a response once it is read.
type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelCauseFunc
}

func (c cancelOnClose) Close() error {
	err := c.ReadCloser.Close()
	c.cancel(nil)
	return err
}

// stalledErr names the stall when an idleReader cut the request.
func stalledErr(ctx context.Context, err error) error {
	if errors.Is(context.Cause(ctx), errStalled) {
		return fmt.Errorf("%w (%v)", errStalled, err)
	}
	return err
}

// conflictMode returns a valid kDrive upload conflict value, defaulting to
// "error" for empty or unrecognized input.
func conflictMode(c string) string {
	switch c {
	case "version", "rename":
		return c
	default:
		return "error"
	}
}

// Upload sends the content of in.Body as a kDrive file using the single-shot
// upload endpoint. If in.ExistingFileID > 0, replaces that file's content;
// otherwise creates a new file named in.Name in in.ParentID.
func (s *FilesService) Upload(ctx context.Context, in service.UploadInput) (domain.FileInfo, error) {
	if in.Body == nil {
		return domain.FileInfo{}, scerr.Wrap(domain.ErrValidation, scerr.WithDetail("upload: body required"))
	}
	if in.Size < 0 {
		return domain.FileInfo{}, scerr.Wrap(domain.ErrValidation, scerr.WithDetail("upload: size must be >= 0"))
	}
	if in.ExistingFileID > 0 {
		if err := domain.ValidateFileID(in.ExistingFileID); err != nil {
			return domain.FileInfo{}, err
		}
	} else {
		if err := domain.ValidateFolderID(in.ParentID); err != nil {
			return domain.FileInfo{}, err
		}
		if err := domain.ValidateName(in.Name); err != nil {
			return domain.FileInfo{}, err
		}
	}

	if in.Size > uploadSessionThreshold {
		return s.uploadSession(ctx, in)
	}

	if _, err := in.Body.Seek(0, io.SeekStart); err != nil {
		return domain.FileInfo{}, scerr.Wrap(domain.ErrValidation,
			scerr.WithDetail("upload body: seek to start for hashing"),
			scerr.CausedBy(err),
		)
	}
	hashStr, err := hash.XXH3Stream(in.Body)
	if err != nil {
		return domain.FileInfo{}, scerr.Wrap(domain.ErrServer, scerr.WithDetail("hash upload body"), scerr.CausedBy(err))
	}
	if _, err := in.Body.Seek(0, io.SeekStart); err != nil {
		return domain.FileInfo{}, scerr.Wrap(domain.ErrServer,
			scerr.WithDetail("upload body: seek to start for upload"),
			scerr.CausedBy(err),
		)
	}

	q := url.Values{}
	q.Set("total_size", strconv.FormatInt(in.Size, 10))
	q.Set("total_chunk_hash", hashStr)
	nowUnix := time.Now().Unix()
	now := strconv.FormatInt(nowUnix, 10)
	q.Set("last_modified_at", strconv.FormatInt(modifiedOrNow(in.ModifiedAt, nowUnix), 10))
	if in.ExistingFileID > 0 {
		q.Set("file_id", strconv.FormatInt(in.ExistingFileID, 10))
	} else {
		q.Set("file_name", in.Name)
		q.Set("directory_id", strconv.FormatInt(in.ParentID, 10))
		q.Set("created_at", now)
		q.Set("conflict", conflictMode(in.Conflict))
	}

	endpoint := "/upload?" + q.Encode()
	reqURL := s.client.uploadBaseURL + "/" + s.client.driveID + endpoint

	// The body is an io.ReadSeeker, so we rewind it and retry transient failures
	// (429 / 5xx / transport errors) with exponential backoff, mirroring doRaw.
	// A non-transient 4xx (e.g. hash mismatch) is returned without retry.
	var lastErr error
	backoff := s.client.initialBackoff
	for attempt := 0; attempt <= s.client.maxRetries; attempt++ {
		if attempt > 0 {
			if err := sleepCtx(ctx, backoff); err != nil {
				return domain.FileInfo{}, err
			}
			backoff *= 2
			if _, err := in.Body.Seek(0, io.SeekStart); err != nil {
				return domain.FileInfo{}, scerr.Wrap(domain.ErrServer,
					scerr.WithDetail("upload body: seek to start for retry"),
					scerr.CausedBy(err),
				)
			}
		}

		// Wrap the body so the transport can't close it: http.Client closes the
		// request body after every attempt, but we re-seek and reuse in.Body on
		// retry. Without NopCloser, a transient 5xx/429 leaves the body (e.g. the
		// writeHandle's *os.File) closed, and the retry fails with
		// "seek: file already closed". NopCloser keeps the caller's body open.
		var body io.Reader = io.NopCloser(in.Body)
		if in.Size == 0 {
			body = http.NoBody // anything else goes out chunked, which the API rejects
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, body)
		if err != nil {
			return domain.FileInfo{}, scerr.Wrap(domain.ErrValidation, scerr.WithDetailf("build upload req: %v", err))
		}
		req.Header.Set("Authorization", "Bearer "+s.client.token)
		req.Header.Set("Content-Type", "application/octet-stream")
		req.ContentLength = in.Size

		resp, err := s.client.doUpload(req)
		if err != nil {
			lastErr = err
			if !isRetryableError(ctx, err, false) {
				return domain.FileInfo{}, scerr.Wrap(domain.ErrServer,
					scerr.WithDetail("upload transport"),
					scerr.CausedBy(err),
				)
			}
			s.client.log.Warn("kdrive upload failed",
				slog.Int("attempt", attempt+1),
				slog.String("err", err.Error()),
			)
			continue
		}

		if shouldRetry(resp.StatusCode) && attempt < s.client.maxRetries {
			drainAndClose(resp.Body)
			lastErr = fmt.Errorf("transient %d", resp.StatusCode)
			s.client.log.Warn("kdrive upload transient status",
				slog.Int("status", resp.StatusCode),
				slog.Int("attempt", attempt+1),
			)
			continue
		}

		if resp.StatusCode >= 400 {
			apiErr := fromResponse(resp, "POST /upload")
			drainAndClose(resp.Body)
			return domain.FileInfo{}, apiErr
		}

		var out struct {
			Data domain.FileInfo `json:"data"`
		}
		err = json.NewDecoder(resp.Body).Decode(&out)
		drainAndClose(resp.Body)
		if err != nil {
			return domain.FileInfo{}, scerr.Wrap(domain.ErrServer,
				scerr.WithDetail("decode upload response"),
				scerr.CausedBy(err),
			)
		}
		s.client.addUploaded(in.Size)
		return out.Data, nil
	}

	if lastErr == nil {
		lastErr = fmt.Errorf("kdrive: upload retries exhausted")
	}
	return domain.FileInfo{}, scerr.Wrap(domain.ErrServer,
		scerr.WithDetail("upload retries exhausted"),
		scerr.CausedBy(lastErr),
	)
}

// Mkdir creates a directory named name inside parentID.
func (s *FilesService) Mkdir(ctx context.Context, parentID int64, name string) (domain.FileInfo, error) {
	if err := domain.ValidateFolderID(parentID); err != nil {
		return domain.FileInfo{}, err
	}
	if err := domain.ValidateName(name); err != nil {
		return domain.FileInfo{}, err
	}
	body, err := json.Marshal(map[string]string{"name": name})
	if err != nil {
		return domain.FileInfo{}, scerr.Wrap(domain.ErrServer, scerr.WithDetailf("marshal mkdir: %v", err))
	}
	endpoint := fmt.Sprintf("/files/%d/directory", parentID)
	var resp struct {
		Data domain.FileInfo `json:"data"`
	}
	if err := s.client.decodeJSON(ctx, http.MethodPost, endpoint, body, &resp); err != nil {
		return domain.FileInfo{}, err
	}
	return resp.Data, nil
}

// Delete moves a file or directory to the kDrive trash (soft delete).
func (s *FilesService) Delete(ctx context.Context, fileID int64) error {
	if err := domain.ValidateFileID(fileID); err != nil {
		return err
	}
	endpoint := fmt.Sprintf("/files/%d", fileID)
	resp, err := s.client.do(ctx, http.MethodDelete, endpoint, nil)
	if err != nil {
		return err
	}
	drainAndClose(resp.Body)
	return nil
}

// Rename changes a file or directory's name in place.
func (s *FilesService) Rename(ctx context.Context, fileID int64, newName string) (domain.FileInfo, error) {
	if err := domain.ValidateFileID(fileID); err != nil {
		return domain.FileInfo{}, err
	}
	if err := domain.ValidateName(newName); err != nil {
		return domain.FileInfo{}, err
	}
	body, err := json.Marshal(map[string]string{"name": newName})
	if err != nil {
		return domain.FileInfo{}, scerr.Wrap(domain.ErrServer, scerr.WithDetailf("marshal rename: %v", err))
	}
	endpoint := fmt.Sprintf("/files/%d/rename", fileID)
	var resp struct {
		Data domain.FileInfo `json:"data"`
	}
	if err := s.client.decodeJSON(ctx, http.MethodPost, endpoint, body, &resp); err != nil {
		return domain.FileInfo{}, err
	}
	return resp.Data, nil
}

// SetModifiedAt updates a file's last-modified time (Unix seconds) without
// re-uploading its content. POST /3/drive/{drive}/files/{id}/last-modified:
// the route only exists in API v3, v2 answers method_not_found. Source:
// PostFileModificationDateJob in Infomaniak's desktop-kDrive client.
func (s *FilesService) SetModifiedAt(ctx context.Context, fileID, modifiedAt int64) (domain.FileInfo, error) {
	if err := domain.ValidateFileID(fileID); err != nil {
		return domain.FileInfo{}, err
	}
	body, err := json.Marshal(map[string]int64{"last_modified_at": modifiedAt})
	if err != nil {
		return domain.FileInfo{}, scerr.Wrap(domain.ErrServer, scerr.WithDetailf("marshal set-mtime: %v", err))
	}
	endpoint := fmt.Sprintf("/files/%d/last-modified", fileID)
	var resp struct {
		Data domain.FileInfo `json:"data"`
	}
	if err := s.client.decodeJSONV3(ctx, http.MethodPost, endpoint, body, &resp); err != nil {
		return domain.FileInfo{}, err
	}
	return resp.Data, nil
}

// Move relocates a file or directory into destDirID (preserves its name).
func (s *FilesService) Move(ctx context.Context, fileID, destDirID int64) error {
	if err := domain.ValidateFileID(fileID); err != nil {
		return err
	}
	if err := domain.ValidateFolderID(destDirID); err != nil {
		return err
	}
	endpoint := fmt.Sprintf("/files/%d/move/%d", fileID, destDirID)
	resp, err := s.client.do(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return err
	}
	drainAndClose(resp.Body)
	return nil
}
