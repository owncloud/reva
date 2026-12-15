Bugfix: Do not leave a file pointing at a blob that was never written

A user can overwrite a file while an earlier upload of it is in postprocessing.
The new revision then keeps the blob ID of the earlier upload.

The earlier upload can fail. A rollback then changed nothing, because a later
upload owned the file. If postprocessing also rejected the later upload, the
file pointed at a blob that did not exist. Every download failed with
"The specified key does not exist".

Decomposedfs now fixes this in these ways:

- A revision keeps the processing mark of the version it captured. The mark
  stays until the blob of that upload is written.
- A rollback of an upload that does not own the file removes only the
  revisions that carry the mark of that upload.
- A restore of a revision also restores its mark. The earlier upload then
  owns the file again.
- A rollback holds the metadata lock of the file. It reverts the folder sizes
  by the size that the file lost.
- A restarted upload is not committed when its version was removed. No blob is
  written that nothing references.

https://github.com/owncloud/reva/pull/891
