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

package decomposedfs

import (
	"context"
	"os"

	provider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
	"github.com/owncloud/reva/v2/pkg/appctx"
	"github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/metadata"
	"github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/metadata/prefixes"
	"github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/node"
	"github.com/rogpeppe/go-internal/lockedfile"
)

// clearStaleProcessing reports whether the processing mark n was read with is stale,
// and clears a stale mark. An upload writes its blob before it clears its mark, so a
// mark whose blob is written was left behind, and a mark that is gone from disk was
// read from an outdated cache entry. Any other mark is kept: a mark without a session
// id, like the one TouchFile sets, a mark whose blob is not written, and a mark whose
// blob cannot be read right now. An upload that ended without writing its blob is
// reverted by the stale nodes command, not by a read.
func (fs *Decomposedfs) clearStaleProcessing(ctx context.Context, n *node.Node) bool {
	log := appctx.GetLogger(ctx).With().Str("nodeid", n.ID).Logger()

	// Without the lock first: an upload in progress, the usual reason for a mark, has
	// no blob yet, and is refused without waiting for the lock it may hold.
	sessionID, err := n.ProcessingID(ctx)
	if err != nil || sessionID == "" {
		return false
	}
	var checked *checkedBlob
	if sessionID == n.BlobID {
		checked = &checkedBlob{id: n.BlobID, size: n.Blobsize, written: fs.blobWritten(n.SpaceID, n.ID, n.BlobID, n.Blobsize)}
		if !checked.written {
			log.Debug().Str("sessionid", sessionID).Msg("refusing to read a node whose upload has not written its blob")
			return false
		}
	}

	f, err := lockedfile.OpenFile(fs.lu.MetadataBackend().LockfilePath(n.InternalPath()), os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		log.Error().Err(err).Msg("could not lock the node to check its processing mark")
		return false
	}
	defer func() {
		if cerr := f.Close(); cerr != nil {
			log.Error().Err(cerr).Msg("could not close the processing check lock")
		}
	}()
	n.ResetXattrsCache()
	ctx = metadata.ContextWithLockedNode(ctx, n.InternalPath())

	sessionID, err = n.ProcessingID(ctx)
	switch {
	case metadata.IsAttrUnset(err):
		return true // cleared meanwhile; reading it under the lock refreshed the cache
	case err != nil:
		log.Error().Err(err).Msg("could not read the processing mark")
		return false
	case sessionID == "":
		return false // a mark without an upload, e.g. set by TouchFile
	}
	blobID, size, err := fs.lu.ReadBlobIDAndSizeAttr(ctx, n.InternalPath(), nil)
	if err != nil {
		log.Error().Err(err).Msg("could not read the blob of the processing mark")
		return false
	}
	if blobID != sessionID {
		return false // the node does not hold this upload's blob
	}
	// A blob does not change once written, so a check of the same blob without the
	// lock still holds.
	written := checked != nil && checked.id == blobID && checked.size == size && checked.written
	if !written {
		written = fs.blobWritten(n.SpaceID, n.ID, blobID, size)
	}
	if !written {
		return false // not written, or not readable right now
	}
	if err := n.RemoveXattr(ctx, prefixes.StatusPrefix, false); err != nil {
		log.Error().Err(err).Msg("could not clear the processing mark")
		return false
	}
	log.Warn().Str("sessionid", sessionID).Msg("cleared the processing mark of an upload whose blob is written")
	return true
}

// checkedBlob is the outcome of a blobWritten check made without the node lock.
type checkedBlob struct {
	id      string
	size    int64
	written bool
}

// blobWritten reports whether the blob is known to be written: only a blob that can
// be opened counts, any error, also a transient one, does not. The s3ng blobstore
// refuses to open a blob of another size. The ocis blobstore moves the finished upload
// file into place; only if that rename fails it copies it.
func (fs *Decomposedfs) blobWritten(spaceID, nodeID, blobID string, size int64) bool {
	if blobID == "" {
		return false
	}
	r, err := fs.tp.ReadBlob(node.New(spaceID, nodeID, "", "", size, blobID, provider.ResourceType_RESOURCE_TYPE_FILE, nil, fs.lu))
	if err != nil {
		return false
	}
	_ = r.Close()
	return true
}
