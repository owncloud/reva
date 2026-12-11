Bugfix: Keep the existing file when an upload rollback finds no revision

We fixed these faults in the rollback of an upload in decomposedfs:

- A rollback of an upload to an existing file no longer purges the file when
  it finds no revision to restore. It returns an error.
- A rollback skips a revision that it cannot read. It logs the revision. One
  corrupt revision no longer blocks the rollback of the file.
- The coordinator stops the retry of a commit only when the upload was
  superseded. It retries other aborted errors, also when they are wrapped.
- Decomposedfs refuses to download or delete a revision while the upload
  that wrote it is in postprocessing. The blob of that revision does not
  exist yet.

https://github.com/owncloud/reva/pull/897
