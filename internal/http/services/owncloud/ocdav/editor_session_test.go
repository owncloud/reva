// SPDX-License-Identifier: Apache-2.0

package ocdav

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	provider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
	"github.com/owncloud/reva/v2/pkg/utils"
	"github.com/stretchr/testify/require"
)

func TestEditorRenameSession(t *testing.T) {
	lock := &provider.Lock{LockId: "provider-token", AppName: "OnlyOffice"}
	const prefix = "urn:ocis:edit:"
	digest := sha256.Sum256([]byte("session-a"))
	_, ok := moveLockID(lock, prefix+"session-a")
	require.False(t, ok)
	lock.Opaque = utils.AppendPlainToOpaque(nil, "edit-session", hex.EncodeToString(digest[:]))
	for _, presented := range []string{"", lock.LockId, prefix, prefix + "session-b"} {
		id, ok := moveLockID(lock, presented)
		require.False(t, ok)
		require.Empty(t, id)
	}
	id, ok := moveLockID(lock, prefix+"session-a")
	require.True(t, ok)
	require.Equal(t, lock.LockId, id)
	_, ok = moveLockID(nil, prefix+"session-a")
	require.False(t, ok)
}

func TestOrdinaryMoveLock(t *testing.T) {
	id, ok := moveLockID(&provider.Lock{LockId: "dav-token"}, "dav-token")
	require.True(t, ok)
	require.Equal(t, "dav-token", id)
}
