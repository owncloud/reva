Bugfix: Revert stale uploads like failed ones

`ocis storage-users uploads delete-stale-nodes` reverts every node still
marked processing whose upload session is gone. The revert ran without the
node's lock, left the parent folder sizes too large, and could restore a
version whose own upload was still in postprocessing, leaving the file
pointing at a blob that was never written. A revision marked processing was
handled as a node and removed the file's name entry. Stale nodes are now
reverted like a failed upload, a stale revision is dropped, and both are left
alone if the upload's session exists again by then.

https://github.com/owncloud/reva/pull/892
