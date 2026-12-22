// Copyright 2018-2021 CERN
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//
// In applying this license, CERN does not waive the privileges and immunities
// granted to it by virtue of its status as an Intergovernmental Organization
// or submit itself to any jurisdiction.

package ocdav_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"

	cs3user "github.com/cs3org/go-cs3apis/cs3/identity/user/v1beta1"
	cs3storageprovider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
	"github.com/owncloud/reva/v2/internal/http/services/owncloud/ocdav"
	"github.com/owncloud/reva/v2/internal/http/services/owncloud/ocdav/config"
	"github.com/owncloud/reva/v2/internal/http/services/owncloud/ocdav/net"
	ctxpkg "github.com/owncloud/reva/v2/pkg/ctx"
	"github.com/owncloud/reva/v2/pkg/rgrpc/status"
	"github.com/owncloud/reva/v2/pkg/rhttp/global"
	"github.com/owncloud/reva/v2/tests/cs3mocks/mocks"
	"github.com/stretchr/testify/mock"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("legacy root probe", func() {
	const probe = `<?xml version="1.0" encoding="utf-8"?><d:propfind xmlns:d="DAV:"><d:prop><d:getlastmodified/></d:prop></d:propfind>`

	var (
		client *mocks.GatewayAPIClient
		ctx    context.Context

		newHandler = func(resolveLegacyRootProperties bool) global.Service {
			cfg := &config.Config{
				FilesNamespace:              "/users/{{.Username}}",
				WebdavNamespace:             "/users/{{.Username}}",
				ResolveLegacyRootProperties: resolveLegacyRootProperties,
			}
			sel := selector{client: client}
			handler, err := ocdav.NewWith(cfg, nil, ocdav.NewCS3LS(sel), nil, sel)
			Expect(err).ToNot(HaveOccurred())
			return handler
		}
		serveWithDepth = func(handler global.Service, path, depth string) *httptest.ResponseRecorder {
			req := httptest.NewRequest("PROPFIND", path, strings.NewReader(probe)).WithContext(ctx)
			req.Header.Set(net.HeaderDepth, depth)
			req.Header.Set(net.HeaderPrefer, "return=minimal")
			rr := httptest.NewRecorder()
			handler.Handler().ServeHTTP(rr, req)
			return rr
		}
		serve = func(handler global.Service, path string) *httptest.ResponseRecorder {
			return serveWithDepth(handler, path, "0")
		}
	)

	BeforeEach(func() {
		user := &cs3user.User{Id: &cs3user.UserId{OpaqueId: "username"}, Username: "username"}
		ctx = ctxpkg.ContextSetUser(context.Background(), user)
		client = &mocks.GatewayAPIClient{}

		// the regular handler looks up the spaces below the requested path
		client.On("ListStorageSpaces", mock.Anything, mock.Anything).Return(&cs3storageprovider.ListStorageSpacesResponse{
			Status:        status.NewOK(ctx),
			StorageSpaces: []*cs3storageprovider.StorageSpace{},
		}, nil)
		client.On("GetUser", mock.Anything, mock.Anything).Return(&cs3user.GetUserResponse{
			Status: status.NewNotFound(ctx, "not found"),
		}, nil)
		client.On("GetUserByClaim", mock.Anything, mock.Anything).Return(&cs3user.GetUserByClaimResponse{
			Status: status.NewNotFound(ctx, "not found"),
		}, nil)
	})

	DescribeTable("is answered without calling the gateway",
		func(path string) {
			rr := serve(newHandler(false), path)

			Expect(rr).To(HaveHTTPStatus(http.StatusMultiStatus))
			Expect(rr.Body.String()).To(ContainSubstring("<d:status>HTTP/1.1 200 OK</d:status>"))
			Expect(client.Calls).To(BeEmpty())
		},
		Entry("at /remote.php/webdav/", "/remote.php/webdav/"),
		Entry("at /remote.php/webdav", "/remote.php/webdav"),
		Entry("at /webdav/", "/webdav/"),
	)

	It("is passed on to the regular handler without Prefer: return=minimal", func() {
		req := httptest.NewRequest("PROPFIND", "/remote.php/webdav/", strings.NewReader(probe)).WithContext(ctx)
		req.Header.Set(net.HeaderDepth, "0")
		rr := httptest.NewRecorder()
		newHandler(false).Handler().ServeHTTP(rr, req)

		// no spaces are mocked, so the regular handler answers with not found
		Expect(rr).To(HaveHTTPStatus(http.StatusNotFound))
		client.AssertCalled(GinkgoT(), "ListStorageSpaces", mock.Anything, mock.Anything)
	})

	It("is passed on to the regular handler without an authenticated user", func() {
		ctx = context.Background()
		rr := serve(newHandler(false), "/remote.php/webdav/")

		Expect(rr.Code).ToNot(Equal(http.StatusMultiStatus))
		client.AssertCalled(GinkgoT(), "GetUser", mock.Anything, mock.Anything)
	})

	DescribeTable("is passed on to the regular handler",
		func(resolveLegacyRootProperties bool, path, depth string) {
			rr := serveWithDepth(newHandler(resolveLegacyRootProperties), path, depth)

			// no spaces are mocked, so the regular handler answers with not found
			Expect(rr).To(HaveHTTPStatus(http.StatusNotFound))
			client.AssertCalled(GinkgoT(), "ListStorageSpaces", mock.Anything, mock.Anything)
		},
		Entry("when resolving legacy root properties is enabled, at /remote.php/webdav/", true, "/remote.php/webdav/", "0"),
		Entry("when resolving legacy root properties is enabled, at /webdav/", true, "/webdav/", "0"),
		Entry("with Depth 1 at /remote.php/webdav/", false, "/remote.php/webdav/", "1"),
		Entry("for a sub path of /remote.php/webdav/", false, "/remote.php/webdav/Documents/", "0"),
		Entry("at the root of the new dav endpoint", false, "/remote.php/dav/files/username/", "0"),
	)
})
