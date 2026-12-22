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

package propfind_test

import (
	"context"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	userpb "github.com/cs3org/go-cs3apis/cs3/identity/user/v1beta1"
	"github.com/owncloud/reva/v2/internal/http/services/owncloud/ocdav/net"
	"github.com/owncloud/reva/v2/internal/http/services/owncloud/ocdav/propfind"
	ctxpkg "github.com/owncloud/reva/v2/pkg/ctx"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// desktopClientProbe is the body the ownCloud desktop client sends to check its token
const desktopClientProbe = `<?xml version="1.0" encoding="utf-8"?><d:propfind xmlns:d="DAV:"><d:prop><d:getlastmodified/></d:prop></d:propfind>
`

var _ = Describe("HandleLegacyRootProbe", func() {
	var (
		// newRequest builds a request like the desktop client sends it, change it to test other requests
		newRequest = func(baseURI, path, depth, body string) *http.Request {
			req := httptest.NewRequest("PROPFIND", "/", strings.NewReader(body))
			// ocdav shifts the endpoint prefix off the path, so the root can arrive as "" or "/"
			req.URL.Path = path
			if depth != "" {
				req.Header.Set(net.HeaderDepth, depth)
			}
			req.Header.Set(net.HeaderPrefer, "return=minimal")
			ctx := ctxpkg.ContextSetUser(context.Background(), &userpb.User{Id: &userpb.UserId{OpaqueId: "username"}, Username: "username"})
			return req.WithContext(context.WithValue(ctx, net.CtxKeyBaseURI, baseURI))
		}
		parse = func(rr *httptest.ResponseRecorder) *propfind.MultiStatusResponseUnmarshalXML {
			res := &propfind.MultiStatusResponseUnmarshalXML{}
			Expect(xml.Unmarshal(rr.Body.Bytes(), res)).To(Succeed())
			return res
		}
	)

	DescribeTable("answers the desktop client probe without storage access",
		func(baseURI, path, wantHref string) {
			rr := httptest.NewRecorder()
			req := newRequest(baseURI, path, "0", desktopClientProbe)

			Expect(propfind.HandleLegacyRootProbe(rr, req)).To(BeTrue())
			Expect(rr.Code).To(Equal(http.StatusMultiStatus))
			Expect(rr.Header().Get(net.HeaderContentType)).To(Equal("application/xml; charset=utf-8"))
			Expect(rr.Header().Get(net.HeaderPreferenceApplied)).To(Equal("return=minimal"))

			// RFC 8144 2.1: no 404 propstat, a 200 OK status for the response instead
			res := parse(rr)
			Expect(res.Responses).To(HaveLen(1))
			Expect(res.Responses[0].Href).To(Equal(wantHref))
			Expect(res.Responses[0].Status).To(Equal("HTTP/1.1 200 OK"))
			Expect(res.Responses[0].Propstat).To(BeEmpty())
		},
		Entry("remote.php/webdav with trailing slash", "/remote.php/webdav", "/", "/remote.php/webdav/"),
		Entry("remote.php/webdav without trailing slash", "/remote.php/webdav", "", "/remote.php/webdav/"),
		Entry("webdav", "/webdav", "/", "/webdav/"),
	)

	It("is not answered without an authenticated user", func() {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest("PROPFIND", "/", strings.NewReader(desktopClientProbe))
		req.Header.Set(net.HeaderDepth, "0")
		req.Header.Set(net.HeaderPrefer, "return=minimal")
		req = req.WithContext(context.WithValue(context.Background(), net.CtxKeyBaseURI, "/remote.php/webdav"))

		Expect(propfind.HandleLegacyRootProbe(rr, req)).To(BeFalse())
		Expect(rr.Body.Len()).To(BeZero(), "nothing must be written")
		restored, err := io.ReadAll(req.Body)
		Expect(err).ToNot(HaveOccurred())
		Expect(string(restored)).To(Equal(desktopClientProbe))
	})

	It("keeps Vary values set by earlier middleware", func() {
		rr := httptest.NewRecorder()
		rr.Header().Set(net.HeaderVary, "Origin")
		req := newRequest("/remote.php/webdav", "/", "0", desktopClientProbe)

		Expect(propfind.HandleLegacyRootProbe(rr, req)).To(BeTrue())
		Expect(rr.Header().Values(net.HeaderVary)).To(Equal([]string{"Origin, Prefer"}))
	})

	DescribeTable("leaves every other request to the regular handler",
		func(path, depth, prefer, body string) {
			rr := httptest.NewRecorder()
			req := newRequest("/remote.php/webdav", path, depth, body)
			if prefer == "" {
				req.Header.Del(net.HeaderPrefer)
			} else {
				req.Header.Set(net.HeaderPrefer, prefer)
			}

			Expect(propfind.HandleLegacyRootProbe(rr, req)).To(BeFalse())
			Expect(rr.Body.Len()).To(BeZero(), "nothing must be written")

			// the regular handler must still be able to read the full body
			restored, err := io.ReadAll(req.Body)
			Expect(err).ToNot(HaveOccurred())
			Expect(string(restored)).To(Equal(body))
		},
		Entry("no Prefer header", "/", "0", "", desktopClientProbe),
		Entry("Prefer: return=representation", "/", "0", "return=representation", desktopClientProbe),
		Entry("Depth 1", "/", "1", "return=minimal", desktopClientProbe),
		Entry("Depth infinity", "/", "infinity", "return=minimal", desktopClientProbe),
		Entry("missing Depth header", "/", "", "return=minimal", desktopClientProbe),
		Entry("a sub path", "/Documents/", "0", "return=minimal", desktopClientProbe),
		Entry("an empty body (allprop)", "/", "0", "return=minimal", ""),
		Entry("allprop", "/", "0", "return=minimal", `<d:propfind xmlns:d="DAV:"><d:allprop/></d:propfind>`),
		Entry("propname", "/", "0", "return=minimal", `<d:propfind xmlns:d="DAV:"><d:propname/></d:propfind>`),
		Entry("a quota request", "/", "0", "return=minimal", `<d:propfind xmlns:d="DAV:"><d:prop><d:quota-available-bytes/><d:quota-used-bytes/></d:prop></d:propfind>`),
		Entry("getlastmodified and more", "/", "0", "return=minimal", `<d:propfind xmlns:d="DAV:"><d:prop><d:getlastmodified/><d:getetag/></d:prop></d:propfind>`),
		Entry("getlastmodified in another namespace", "/", "0", "return=minimal", `<d:propfind xmlns:d="DAV:" xmlns:x="urn:x"><d:prop><x:getlastmodified/></d:prop></d:propfind>`),
		Entry("invalid xml", "/", "0", "return=minimal", `<d:propfind xmlns:d="DAV:"><d:prop>`),
		Entry("a body that is too big", "/", "0", "return=minimal", strings.Replace(desktopClientProbe, "<d:prop>", "<d:prop>"+strings.Repeat(" ", 2048), 1)),
	)
})
