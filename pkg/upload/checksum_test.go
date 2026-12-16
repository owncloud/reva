package upload

import (
	"crypto/md5"  //nolint:gosec
	"crypto/sha1" //nolint:gosec
	"encoding/base64"
	"encoding/hex"
	"hash"
	"hash/adler32"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/owncloud/reva/v2/pkg/errtypes"
)

var _ = Describe("WholeFileChecksum", func() {
	const header = "SHA1 CLhfFsqpcRmSDv3nZW5x2l/WaHE="

	It("returns the normalised checksum for a single request covering the whole file", func() {
		cs, ok := WholeFileChecksum(header, 0, 5, 5)
		Expect(ok).To(BeTrue())
		Expect(cs).To(Equal("sha1 CLhfFsqpcRmSDv3nZW5x2l/WaHE="))
	})

	DescribeTable("ignores the header when the request is not the whole file",
		func(h string, offset, contentLength, size int64) {
			cs, ok := WholeFileChecksum(h, offset, contentLength, size)
			Expect(ok).To(BeFalse())
			Expect(cs).To(BeEmpty())
		},
		Entry("first chunk of a multi-chunk upload", header, int64(0), int64(3), int64(5)),
		Entry("later chunk of a multi-chunk upload", header, int64(3), int64(2), int64(5)),
		Entry("unknown content length", header, int64(0), int64(-1), int64(5)),
		Entry("empty body", header, int64(0), int64(0), int64(0)),
		Entry("deferred upload length", header, int64(0), int64(5), int64(0)),
		Entry("no header", "", int64(0), int64(5), int64(5)),
		Entry("header without value", "sha1", int64(0), int64(5), int64(5)),
		Entry("header with empty algorithm", " abc", int64(0), int64(5), int64(5)),
		Entry("header with empty value", "sha1 ", int64(0), int64(5), int64(5)),
	)
})

var _ = Describe("checkHash", func() {
	content := []byte("12345")

	sum := func(h hash.Hash) []byte {
		h.Reset()
		_, _ = h.Write(content)
		return h.Sum(nil)
	}

	DescribeTable("accepts the correct checksum as hex and as base64",
		func(newHash func() hash.Hash) {
			h := newHash()
			_, _ = h.Write(content)
			raw := sum(newHash())

			Expect(checkHash(hex.EncodeToString(raw), h)).To(Succeed())
			Expect(checkHash(base64.StdEncoding.EncodeToString(raw), h)).To(Succeed())
		},
		Entry("sha1", func() hash.Hash { return sha1.New() }), //nolint:gosec
		Entry("md5", func() hash.Hash { return md5.New() }),   //nolint:gosec
		Entry("adler32", func() hash.Hash { return adler32.New() }),
	)

	DescribeTable("rejects a wrong checksum",
		func(newHash func() hash.Hash) {
			h := newHash()
			_, _ = h.Write(content)
			wrong := newHash()
			_, _ = wrong.Write([]byte("54321"))
			raw := wrong.Sum(nil)

			err := checkHash(hex.EncodeToString(raw), h)
			Expect(err).To(HaveOccurred())
			Expect(err).To(BeAssignableToTypeOf(errtypes.ChecksumMismatch("")))

			err = checkHash(base64.StdEncoding.EncodeToString(raw), h)
			Expect(err).To(HaveOccurred())
			Expect(err).To(BeAssignableToTypeOf(errtypes.ChecksumMismatch("")))
		},
		Entry("sha1", func() hash.Hash { return sha1.New() }), //nolint:gosec
		Entry("md5", func() hash.Hash { return md5.New() }),   //nolint:gosec
		Entry("adler32", func() hash.Hash { return adler32.New() }),
	)

	It("does not treat base64 of a different length as a digest", func() {
		h := sha1.New() //nolint:gosec
		_, _ = h.Write(content)
		hexDigest := hex.EncodeToString(sum(sha1.New())) //nolint:gosec

		// base64 of the hex text decodes to 40 bytes, not the 20-byte digest
		Expect(checkHash(base64.StdEncoding.EncodeToString([]byte(hexDigest)), h)).ToNot(Succeed())
	})
})
