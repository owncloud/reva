Bugfix: Restore the replaced version when an upload is rolled back

Rolling back an upload restored the revision with the newest name. A revision
is named after the mtime of the version it replaced, which clients can set,
so after an upload with an older mtime than the version before it, a rollback
restored an older version and the committed one only survived in the version
list. Revisions now carry a capture number, and a rollback restores the one
captured last.

https://github.com/owncloud/reva/pull/892
