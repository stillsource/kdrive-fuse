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
	defaultMaxRetries     = 5
	defaultInitialBackoff = time.Second
)

// Client is the top-level kDrive API client. It groups operations into services
// (Files, Shares). Safe for concurrent use.
type Client struct {
	http              *http.Client // JSON calls (list/stat/rename/mkdir/delete)
	stream            *http.Client // downloads: no total timeout, see newStreamClient
	uploadHTTP        *http.Client // uploads: longer timeout for large/slow transfers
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

// newStreamClient returns the download client. http.Client.Timeout also
// bounds reading the body, so a download longer than it would fail midway.
// This client bounds only the wait for the response headers; the caller's
// context bounds the rest.
func newStreamClient() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = defaultHTTPTimeout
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
		http:   &http.Client{Timeout: defaultHTTPTimeout},
		stream: newStreamClient(),
		uploadHTTP: &http.Client{
			Timeout: defaultUploadTimeout,
		},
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
