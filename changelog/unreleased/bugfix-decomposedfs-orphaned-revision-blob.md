Bugfix: Don't leave a file pointing at a blob that was never written

When a file was overwritten while an earlier upload of it was still in
postprocessing, the new revision kept the BlobID of that earlier upload. If
writing the earlier upload's blob then failed, rolling it back changed nothing
because a later upload owned the node. Once the later upload was rejected by
postprocessing as well, the file pointed at a blob that did not exist, and
every download failed with "The specified key does not exist".

A revision now keeps the processing mark of the version it captured, until
that upload's blob is written. Rolling back an upload that no longer owns the
file removes only the revisions still marked for it, and restoring a revision
restores its mark, so the earlier upload owns the file again. A rollback holds
the file's metadata lock, reverts the folder sizes by what the file actually
lost, and no longer fails when no upload is processing the file. An upload
whose version was removed this way is not committed when its postprocessing is
restarted, so no blob is written that nothing references.

https://github.com/owncloud/reva/pull/891
