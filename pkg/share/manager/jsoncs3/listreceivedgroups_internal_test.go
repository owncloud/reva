package jsoncs3

import (
	"fmt"
	"sync/atomic"
	"testing"

	. "github.com/onsi/gomega"
)

// Break: ListReceivedShares reads the share list of each group one after the
// other. A user in many groups then waits one storage round trip for each
// group. Break 2: the reads have no limit, so MaxConcurrency does not limit
// the parallel storage calls.
func TestListReceivedSharesReadsTheGroupsInParallel(t *testing.T) {
	const groups = 6
	for _, tc := range []struct {
		maxConcurrency int
		wantPeak       int32
	}{
		// The groups and the received states of the user.
		{maxConcurrency: 0, wantPeak: groups + 1},
		{maxConcurrency: 3, wantPeak: 3},
	} {
		t.Run(fmt.Sprintf("MaxConcurrency=%d", tc.maxConcurrency), func(t *testing.T) {
			g := NewWithT(t)
			f := newBatchFixture(t)
			memberOf := make([]string, groups)
			for i := range memberOf {
				memberOf[i] = fmt.Sprintf("group%d", i)
				f.share(t, ctxOf("admin"), i, groupGrantee(memberOf[i]), nil)
			}
			fs := &inFlightStorage{Storage: f.storage}
			m, err := New(fs, nil, 0, nopStream{}, tc.maxConcurrency)
			g.Expect(err).ToNot(HaveOccurred())

			received, err := m.ListReceivedShares(ctxOf("member", memberOf...), nil, nil)

			g.Expect(err).ToNot(HaveOccurred())
			g.Expect(received).To(HaveLen(groups))
			g.Expect(atomic.LoadInt32(&fs.max)).To(Equal(tc.wantPeak))
		})
	}
}
