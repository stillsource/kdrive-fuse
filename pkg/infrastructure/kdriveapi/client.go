package kdriveapi

import (
	"log/slog"
	"net/http"
	"time"
)

// Default endpoints for the kDrive REST API v2.
const (
	DefaultBaseURL       = "https://api.infomaniak.com/2/drive"
	DefaultUploadBaseURL = "https://api.kdrive.infomaniak.com/2/drive"
)

const (
	defaultHTTPTimeout    = 60 * time.Second
	defaultUploadTimeout  = 2 * time.Minute
	defaultIdleTimeout    = 60 * time.Second
	defaultMaxRetries     = 5
	defaultInitialBackoff = time.Second
)

// Client is the top-level kDrive API client. It groups operations into services
// (Files, Shares). Safe for concurrent use.
type Client struct {
	http              *http.Client  // JSON calls (list/stat/rename/mkdir/delete)
	stream            *http.Client  // downloads: no total timeout, see headerTimeoutClient
	uploadHTTP        *http.Client  // uploads: no total timeout either, see headerTimeoutClient
	idleTimeout       time.Duration // a download body that stalls this long fails
	log               *slog.Logger
	baseURL           string
	uploadBaseURL     string
	token             string
	driveID           string
	maxRetries        int
	initialBackoff    time.Duration
	metrics           metricsSink
	uploadParallelism int // concurrent chunk uploads; <= 0 means default (4)

	Files  *FilesService
	Shares *SharesService
}

// headerTimeoutClient returns a client for transfers of any length.
// http.Client.Timeout also bounds sending and reading the body, so a big
// download or upload would fail midway on a slow link. This client bounds
// only the wait for the response headers, after the request is sent. A
// download that stalls is cut by its idle timeout (see DownloadStream). A
// transport that is not an *http.Transport (a test double) gets a total
// timeout instead.
func headerTimeoutClient(rt http.RoundTripper, d time.Duration) *http.Client {
	t, ok := rt.(*http.Transport)
	if !ok {
		return &http.Client{Transport: rt, Timeout: d}
	}
	t = t.Clone()
	t.ResponseHeaderTimeout = d
	return &http.Client{Transport: t}
}

// New returns a Client scoped to a single drive.
//
// token is an OAuth bearer token with the "drive" scope.
// driveID is the numeric drive identifier (as a string).
//
// Options override sensible defaults (stdlib http.Client, production URLs,
// slog.Default, 5 retries / 1s backoff).
func New(token, driveID string, opts ...Option) *Client {
	c := &Client{
		http:           &http.Client{Timeout: defaultHTTPTimeout},
		stream:         headerTimeoutClient(http.DefaultTransport, defaultHTTPTimeout),
		uploadHTTP:     headerTimeoutClient(http.DefaultTransport, defaultUploadTimeout),
		idleTimeout:    defaultIdleTimeout,
		log:            slog.Default(),
		baseURL:        DefaultBaseURL,
		uploadBaseURL:  DefaultUploadBaseURL,
		token:          token,
		driveID:        driveID,
		maxRetries:     defaultMaxRetries,
		initialBackoff: defaultInitialBackoff,
	}
	for _, opt := range opts {
		opt(c)
	}
	c.Files = &FilesService{client: c}
	c.Shares = &SharesService{client: c}
	return c
}
