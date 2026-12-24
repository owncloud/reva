Bugfix: Remove orphaned metadata files on purge

The decomposedfs left files on the disk when a user purged a file from the trash bin. Each orphaned file uses an inode.

- The metadata backends now remove the `.mlock` file when they purge a node.
- The purge operation now removes the `.mlock` file at the original path of the node. The delete operation keeps this file, because other requests can still hold the lock.
- The purge operation now finds the revisions of a node from the trash bin. It removes the revision files, their metadata files, and their blobs.
- The purge operation removes stale lock files of the revisions. It does not treat them as revisions.
- An error after the purge removes the node file does not stop the purge. The purge logs the error and continues. Before, the trash item broke and the user could not purge or restore it.

https://github.com/owncloud/reva/pull/849
https://github.com/owncloud/ocis/issues/13476
