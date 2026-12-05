package kdriveapi

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/stillsource/kdrive-fuse/pkg/domain"
)

var _ = Describe("SharesService.Publish", func() {
	var fx *testFixture
	var ctx context.Context

	BeforeEach(func() {
		fx = newTestFixture()
		ctx = context.Background()
		DeferCleanup(fx.Server.Close)
	})

	It("returns the existing link without creating one", func() {
		var postCalled atomic.Bool
		fx.Mux.HandleFunc("/2/drive/1234/files/5/link", func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case "GET":
				writeJSON(w, 200, `{"result":"success","data":{"url":"https://kdrive.io/s/abc","right":"public"}}`)
			case "POST":
				postCalled.Store(true)
				writeJSON(w, 200, `{"result":"success","data":{"url":"https://kdrive.io/s/new"}}`)
			}
		})
		info, err := fx.Client.Shares.Publish(ctx, 5)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.ShareURL).To(Equal("https://kdrive.io/s/abc"))
		Expect(postCalled.Load()).To(BeFalse())
	})

	It("creates a public link when GET answers 404", func() {
		var postQuery string
		fx.Mux.HandleFunc("/2/drive/1234/files/5/link", func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case "GET":
				writeJSON(w, 404, `{"result":"error","error":{"code":"object_not_found"}}`)
			case "POST":
				postQuery = r.URL.RawQuery
				writeJSON(w, 200, `{"result":"success","data":{"url":"https://kdrive.io/s/fresh","right":"public"}}`)
			}
		})
		info, err := fx.Client.Shares.Publish(ctx, 5)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.ShareURL).To(Equal("https://kdrive.io/s/fresh"))
		Expect(postQuery).To(Equal("right=public"))
	})

	It("returns a GET error other than 404 without creating a link", func() {
		var postCalled atomic.Bool
		fx.Mux.HandleFunc("/2/drive/1234/files/5/link", func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "POST" {
				postCalled.Store(true)
			}
			writeJSON(w, 403, `{"result":"error","error":{"code":"forbidden"}}`)
		})
		_, err := fx.Client.Shares.Publish(ctx, 5)
		Expect(err).To(HaveOccurred())
		Expect(postCalled.Load()).To(BeFalse())
	})

	It("reads the link when the POST finds it already created", func() {
		var gets atomic.Int32
		fx.Mux.HandleFunc("/2/drive/1234/files/5/link", func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "POST" {
				writeJSON(w, 400, `{"result":"error","error":{"code":"file_share_link_already_exists"}}`)
				return
			}
			if gets.Add(1) == 1 {
				writeJSON(w, 404, `{"result":"error","error":{"code":"object_not_found"}}`)
				return
			}
			writeJSON(w, 200, `{"result":"success","data":{"url":"https://kdrive.io/s/race"}}`)
		})
		info, err := fx.Client.Shares.Publish(ctx, 5)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.ShareURL).To(Equal("https://kdrive.io/s/race"))
	})

	It("fails if the reply has no url", func() {
		fx.Mux.HandleFunc("/2/drive/1234/files/5/link", func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "GET" {
				writeJSON(w, 404, `{"result":"error"}`)
				return
			}
			writeJSON(w, 200, `{"result":"success","data":{}}`)
		})
		_, err := fx.Client.Shares.Publish(ctx, 5)
		Expect(err).To(HaveOccurred())
		Expect(errors.Is(err, domain.ErrServer)).To(BeTrue())
	})

	It("rejects invalid file id", func() {
		_, err := fx.Client.Shares.Publish(ctx, 0)
		Expect(errors.Is(err, domain.ErrValidation)).To(BeTrue())
	})
})

var _ = Describe("SharesService.Revoke", func() {
	var fx *testFixture
	var ctx context.Context

	BeforeEach(func() {
		fx = newTestFixture()
		ctx = context.Background()
		DeferCleanup(fx.Server.Close)
	})

	It("deletes the link", func() {
		var method string
		fx.Mux.HandleFunc("/2/drive/1234/files/5/link", func(w http.ResponseWriter, r *http.Request) {
			method = r.Method
			writeJSON(w, 200, `{"result":"success","data":true}`)
		})
		Expect(fx.Client.Shares.Revoke(ctx, 5)).To(Succeed())
		Expect(method).To(Equal(http.MethodDelete))
	})

	It("succeeds when the file has no link", func() {
		fx.Mux.HandleFunc("/2/drive/1234/files/5/link", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 404, `{"result":"error","error":{"code":"object_not_found"}}`)
		})
		Expect(fx.Client.Shares.Revoke(ctx, 5)).To(Succeed())
	})

	It("rejects invalid file id", func() {
		Expect(errors.Is(fx.Client.Shares.Revoke(ctx, 0), domain.ErrValidation)).To(BeTrue())
	})
})
