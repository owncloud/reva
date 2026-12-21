Bugfix: Do not leave the processing mark of a finished upload behind

A reader that misses the shared metadata cache reads the attributes from disk and
puts them into the cache. When an upload writes the node in between, the reader
can put the older state into the cache after the upload's newer one. The upload
then took its decisions on that older state: the commit either kept the
processing mark of the finished upload, or refused the upload as superseded
without writing its blob. Reads of such a node were refused for good. For the
received shares of a user, the share manager then showed no shares and could not
add new ones, because it reads the file before every write.

Decisions taken under a node's metadata lock now read the node's attributes, and
those of its revisions, from disk instead of the cache.

A download of a node that is marked as processing checks the mark again under
the lock and repairs a node that is stuck:

- If the mark is gone from disk, it was read from an outdated cache entry.
- If the blob of the upload the mark names is written, the mark is cleared.
- If the blob is not written and the upload's session is gone, the upload ended
  without its blob. The node is reverted to the version before that upload, as
  the stale nodes command does, or purged if the upload created it.

The storage and data providers now pass a service level `upload_directory` on to
the storage driver, so it looks for upload sessions where the upload coordinator
keeps them.

Nodes already stuck this way are repaired on their next download. A node whose
upload session still exists, or whose upload directory cannot be read, keeps
refusing the download while its blob is not written.

https://github.com/owncloud/reva/pull/913
