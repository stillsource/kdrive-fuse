package usecase_test

import (
	"context"
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/stillsource/kdrive-fuse/pkg/domain"
	"github.com/stillsource/kdrive-fuse/pkg/service/servicefakes"
	"github.com/stillsource/kdrive-fuse/pkg/usecase"
)

var _ = Describe("ShareFile", func() {
	var (
		sharer *servicefakes.SharesFake
		uc     *usecase.ShareFile
	)

	const fileID int64 = 99

	BeforeEach(func() {
		sharer = &servicefakes.SharesFake{
			PublishResults: map[int64]servicefakes.PublishResult{},
		}
		uc = usecase.NewShareFile(sharer)
	})

	It("returns the share info from Publish on success", func() {
		want := domain.ShareInfo{ShareURL: "https://kdrive.example/s/abc"}
		sharer.PublishResults[fileID] = servicefakes.PublishResult{Info: want}

		got, err := uc.Execute(context.Background(), fileID)
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal(want))

		Expect(sharer.PublishCalls).To(Equal([]int64{fileID}))
	})

	It("returns the error when Publish fails", func() {
		boom := errors.New("publish boom")
		sharer.PublishResults[fileID] = servicefakes.PublishResult{Err: boom}

		got, err := uc.Execute(context.Background(), fileID)
		Expect(err).To(MatchError(boom))
		Expect(got).To(Equal(domain.ShareInfo{}))
	})
})

var _ = Describe("RevokeShare", func() {
	It("revokes the link of the file", func() {
		sharer := &servicefakes.SharesFake{}
		Expect(usecase.NewRevokeShare(sharer).Execute(context.Background(), 99)).To(Succeed())
		Expect(sharer.RevokeCalls).To(Equal([]int64{99}))
	})

	It("returns the error when Revoke fails", func() {
		boom := errors.New("revoke boom")
		sharer := &servicefakes.SharesFake{RevokeErr: boom}
		Expect(usecase.NewRevokeShare(sharer).Execute(context.Background(), 99)).To(MatchError(boom))
	})
})
