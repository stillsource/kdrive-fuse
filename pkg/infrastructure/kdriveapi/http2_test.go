package kdriveapi

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/stillsource/kdrive-fuse/pkg/service"
)

// The API answers in HTTP/2, whose header timeout is a different error from
// the HTTP/1 one: the retry rules must hold for both.
var _ = Describe("an upload over HTTP/2", func() {
	It("is not replayed when its reply comes after the header timeout", func() {
		var calls atomic.Int32
		mux := http.NewServeMux()
		mux.HandleFunc("/2/drive/1234/upload", func(w http.ResponseWriter, r *http.Request) {
			_ = readBody(r)
			calls.Add(1)
			time.Sleep(200 * time.Millisecond) // stored, but answered late
			writeJSON(w, 200, `{"data":{"id":9,"name":"p.jpg","type":"file","size":1}}`)
		})
		srv := httptest.NewUnstartedServer(mux)
		srv.EnableHTTP2 = true
		srv.StartTLS()
		DeferCleanup(srv.Close)

		c := New(testToken, testDriveID,
			WithBaseURL(srv.URL+"/2/drive"), WithUploadBaseURL(srv.URL+"/2/drive"),
			WithLogger(slog.New(&recordingHandler{})), WithRetries(2, 5*time.Millisecond),
			WithHTTPClient(srv.Client()), WithUploadTimeout(50*time.Millisecond))
		_, err := c.Files.Upload(context.Background(), service.UploadInput{
			ParentID: 1, Name: "p.jpg", Body: bytes.NewReader([]byte("x")), Size: 1,
		})
		Expect(err).To(HaveOccurred())
		Expect(calls.Load()).To(Equal(int32(1)))
	})
})

var _ = Describe("a session chunk over HTTP/2", func() {
	It("is replayed when its reply comes after the header timeout", func() {
		withSmallChunks(4, 4)
		var starts, chunks, finishes atomic.Int32
		mux := http.NewServeMux()
		mux.HandleFunc("/2/drive/1234/upload/session/start", func(w http.ResponseWriter, r *http.Request) {
			_ = readBody(r)
			starts.Add(1)
			writeJSON(w, 200, `{"data":{"token":"SESS"}}`)
		})
		mux.HandleFunc("/2/drive/1234/upload/session/SESS/chunk", func(w http.ResponseWriter, r *http.Request) {
			_ = readBody(r)
			if chunks.Add(1) == 1 {
				time.Sleep(400 * time.Millisecond) // stored, but answered late
			}
			writeJSON(w, 200, `{}`)
		})
		mux.HandleFunc("/2/drive/1234/upload/session/SESS/finish", func(w http.ResponseWriter, r *http.Request) {
			_ = readBody(r)
			finishes.Add(1)
			writeJSON(w, 200, `{"data":{"file":{"id":99,"name":"big.bin","type":"file","size":10}}}`)
		})
		srv := httptest.NewUnstartedServer(mux)
		srv.EnableHTTP2 = true
		srv.StartTLS()
		DeferCleanup(srv.Close)

		c := New(testToken, testDriveID,
			WithBaseURL(srv.URL+"/2/drive"), WithUploadBaseURL(srv.URL+"/2/drive"),
			WithLogger(slog.New(&recordingHandler{})), WithRetries(2, 5*time.Millisecond),
			WithHTTPClient(srv.Client()), WithUploadTimeout(100*time.Millisecond),
			WithUploadParallelism(1))
		content := []byte("0123456789") // 3 chunks
		info, err := c.Files.Upload(context.Background(), service.UploadInput{
			ParentID: 1, Name: "big.bin", Body: bytes.NewReader(content), Size: int64(len(content)),
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(info.ID).To(Equal(int64(99)))
		Expect(chunks.Load()).To(Equal(int32(4)), "3 chunks, the slow one sent twice")
		Expect(starts.Load()).To(Equal(int32(1)))
		Expect(finishes.Load()).To(Equal(int32(1)))
	})
})

var _ = Describe("a TLS handshake timeout", func() {
	It("is retried on a POST: nothing reached the server", func() {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(ln.Close)
		done := make(chan struct{})
		DeferCleanup(func() { close(done) })
		go func() { // accept and never speak TLS
			c, err := ln.Accept()
			if err != nil {
				return
			}
			<-done
			_ = c.Close()
		}()
		hc := &http.Client{Transport: &http.Transport{TLSHandshakeTimeout: 50 * time.Millisecond}}
		resp, err := hc.Post("https://"+ln.Addr().String(), "text/plain", nil)
		if resp != nil {
			_ = resp.Body.Close()
		}
		Expect(err).To(MatchError(ContainSubstring("TLS handshake timeout")))
		Expect(isRetryableError(context.Background(), err, false)).To(BeTrue())
	})
})
