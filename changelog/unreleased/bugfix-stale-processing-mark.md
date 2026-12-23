Bugfix: Do not leave the processing mark of a finished upload behind

A reader that misses the shared metadata cache reads the attributes from disk and
puts them into the cache. When an upload writes the node in between, the reader
can put the older state into the cache after the upload's newer one. The upload
then read its own mark from that older state, skipped removing it, and left the
mark of the finished upload behind. Reads of such a node were refused with 425 Too
Early for good. For the received shares of a user, the share manager then showed
no shares and could not add new ones, because it reads the file before every
write.

An upload now removes its processing mark in one step under the node's lock, on
the stored attributes. The checks before an upload overwrites a node, and a
revision restore, read the stored attributes under the lock as well.

A node that the cache shows as processing is checked against the stored mark, so
a mark that is gone from disk no longer makes a stat, a WebDAV GET, a move or a
delete refuse the node, and the stale cache entry is dropped.

A direct download through the CS3 API, as the share manager makes, of a node that
is still marked as processing on disk clears the mark if the blob of the upload it
names is written. This repairs nodes already stuck this way. It keeps the mark,
and refuses the download, if the blob is not written or cannot be read right now,
and for a mark without an upload, like the one TouchFile sets. A WebDAV GET is
refused from the stat before it downloads, so it does not clear a mark that is
still on disk.

https://github.com/owncloud/reva/pull/XXXX
https://github.com/owncloud/reva/pull/913
