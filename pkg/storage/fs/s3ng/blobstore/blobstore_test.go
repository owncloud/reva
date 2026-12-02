// Copyright 2018-2026 CERN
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

package blobstore_test

import (
	"net/http"
	"net/http/httptest"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/owncloud/reva/v2/pkg/storage/fs/s3ng/blobstore"
	"github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/node"
)

// s3 answers every DELETE with the given status; 404 carries a NoSuchKey body like GCS does.
func s3(status int) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		if r.Method == http.MethodHead || r.URL.Query().Has("location") {
			_, _ = w.Write([]byte(`<LocationConstraint>us-east-1</LocationConstraint>`))
			return
		}
		w.WriteHeader(status)
		switch status {
		case http.StatusNotFound:
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><Error><Code>NoSuchKey</Code><Message>The specified key does not exist.</Message></Error>`))
		case http.StatusForbidden:
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><Error><Code>AccessDenied</Code><Message>denied</Message></Error>`))
		}
	}))
}

var _ = Describe("Blobstore", func() {
	Describe("Delete", func() {
		var n *node.Node

		BeforeEach(func() {
			n = &node.Node{SpaceID: "space", BlobID: "aabbccdd-1111-2222-3333-444455556666"}
		})

		del := func(status int) error {
			srv := s3(status)
			defer srv.Close()
			bs, err := blobstore.New(srv.URL, "us-east-1", "bucket", "key", "secret", blobstore.Options{})
			Expect(err).ToNot(HaveOccurred())
			return bs.Delete(n)
		}

		It("succeeds when the store deletes the object", func() {
			Expect(del(http.StatusNoContent)).To(Succeed())
		})

		It("treats 404 NoSuchKey as already deleted", func() {
			Expect(del(http.StatusNotFound)).To(Succeed())
		})

		It("still fails on other errors", func() {
			err := del(http.StatusForbidden)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("could not delete object"))
		})
	})
})
