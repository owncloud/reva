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
those of its revisions, from disk instead of the cache. A download of a node that
is marked as processing checks the mark again under the lock: if the blob of the
upload the mark names is written, or the mark is gone from disk, the mark is
cleared and the download proceeds. This also repairs nodes that are already stuck
this way. A mark whose blob is not written yet still refuses the download.

https://github.com/owncloud/reva/pull/XXXX
