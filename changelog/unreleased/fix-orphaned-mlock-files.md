Bugfix: Remove orphaned metadata files on purge

The decomposedfs left files on the disk when a user purged a file from the trash bin. Each orphaned file uses an inode.

- The purge operation now removes the `.mlock` files of the node at the trash path and at the original path. The delete operation keeps the `.mlock` file, because other requests can still hold the lock. The purge operation takes the lock before it removes the file. The metadata backends keep the `.mlock` file on purge, because the caller can hold the lock.
- The messagepack backend removes the `.mpk` file also when the metadata cache fails.
- The purge operation now finds the revisions of a node from the trash bin. It removes the revision files, their metadata files, and their blobs.
- The purge operation removes stale lock files of the revisions. It does not treat them as revisions.
- The purge operation keeps the metadata of a revision that it cannot remove. Without the metadata, the blob of the revision is lost.
- An error after the purge removes the node file does not stop the purge. The purge logs the error and continues. Before, the trash item broke and the user could not purge or restore it.

https://github.com/owncloud/reva/pull/899
https://github.com/owncloud/ocis/issues/13476
