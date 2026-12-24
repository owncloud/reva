package receivedsharecache_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	collaboration "github.com/cs3org/go-cs3apis/cs3/sharing/collaboration/v1beta1"
	provider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/owncloud/reva/v2/pkg/share/manager/jsoncs3/receivedsharecache"
	helpers "github.com/owncloud/reva/v2/pkg/share/manager/jsoncs3/testhelpers"
)

// Two caches on one storage are two pods. The pods change the received shares
// of one user at the same time: they add new shares, accept shares and remove
// shares. No change may get lost. metadata.Disk cannot prove this, so the test
// uses the CAS-correct fake.
func TestTwoPodsLoseNoReceivedState(t *testing.T) {
	const (
		user    = "alice"
		pods    = 2
		writers = 4 // writers on each pod
		each    = 10
		seeds   = pods * writers * each // pending shares before the start
	)
	spaceOf := func(i int) string { return fmt.Sprintf("storage$space-%d", i%3) }
	received := func(id string, state collaboration.ShareState, mount string) *collaboration.ReceivedShare {
		rs := &collaboration.ReceivedShare{
			Share: &collaboration.Share{Id: &collaboration.ShareId{OpaqueId: id}},
			State: state,
		}
		if mount != "" {
			rs.MountPoint = &provider.Reference{Path: mount}
		}
		return rs
	}

	storage := helpers.NewCASStorage()
	ctx := context.Background()
	seeder := receivedsharecache.New(storage, time.Second)
	for i := 0; i < seeds; i++ {
		require.NoError(t, seeder.Add(ctx, user, spaceOf(i), received(fmt.Sprintf("seed-%d", i), collaboration.ShareState_SHARE_STATE_PENDING, "")))
	}

	type want struct {
		space string
		state collaboration.ShareState
		mount string
	}
	expected := map[string]want{} // share ID -> state at the end. A removed share is not in the map.
	for i := 0; i < seeds; i++ {
		expected[fmt.Sprintf("seed-%d", i)] = want{space: spaceOf(i), state: collaboration.ShareState_SHARE_STATE_PENDING}
	}

	// Each seed share has exactly one writer. The writer accepts the share
	// (seed share number i with i%3 == 0), removes it (i%3 == 1) or adds a
	// new share in the same space (i%3 == 2).
	type step struct {
		id     string
		space  string
		remove bool
		share  *collaboration.ReceivedShare
	}
	plan := make([][]step, pods*writers)
	for i := 0; i < seeds; i++ {
		w := i % (pods * writers)
		id := fmt.Sprintf("seed-%d", i)
		switch i % 3 {
		case 0:
			mount := fmt.Sprintf("/mount-%d", i)
			plan[w] = append(plan[w], step{id: id, space: spaceOf(i), share: received(id, collaboration.ShareState_SHARE_STATE_ACCEPTED, mount)})
			expected[id] = want{space: spaceOf(i), state: collaboration.ShareState_SHARE_STATE_ACCEPTED, mount: mount}
		case 1:
			plan[w] = append(plan[w], step{id: id, space: spaceOf(i), remove: true})
			delete(expected, id)
		default:
			nid := fmt.Sprintf("new-%d", i)
			plan[w] = append(plan[w], step{id: nid, space: spaceOf(i), share: received(nid, collaboration.ShareState_SHARE_STATE_PENDING, "")})
			expected[nid] = want{space: spaceOf(i), state: collaboration.ShareState_SHARE_STATE_PENDING}
		}
	}

	caches := make([]receivedsharecache.Cache, pods)
	for p := range caches {
		caches[p] = receivedsharecache.New(storage, time.Second)
		// Each pod reads the document first, so that it starts from a cached
		// entry, as a pod that has served a listing.
		_, err := caches[p].List(ctx, user)
		require.NoError(t, err)
	}

	var wg sync.WaitGroup
	for w := range plan {
		c := &caches[w%pods]
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, s := range plan[w] {
				if s.remove {
					assert.NoError(t, c.Remove(ctx, user, s.space, s.id))
					continue
				}
				assert.NoError(t, c.Add(ctx, user, s.space, s.share))
			}
		}()
	}
	wg.Wait()

	fresh := receivedsharecache.New(storage, time.Second)
	spaces, err := fresh.List(ctx, user)
	require.NoError(t, err)
	got := map[string]want{}
	for space, sp := range spaces {
		for id, st := range sp.States {
			w := want{space: space, state: st.State}
			if st.MountPoint != nil {
				w.mount = st.MountPoint.GetPath()
			}
			got[id] = w
		}
	}
	assert.Equal(t, expected, got)
}
