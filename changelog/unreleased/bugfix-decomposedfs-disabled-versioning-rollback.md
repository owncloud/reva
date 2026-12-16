Bugfix: Keep the file when an upload fails with versioning disabled

With versioning disabled, no previous version was kept while an upload was in
postprocessing, so rolling back a failed upload deleted the file, and the blob
of every overwritten version was left behind in the blobstore. The replaced
version is now kept until the file settles: a failed upload restores it, and
once an upload is committed it is dropped and its blob deleted. Such versions
are never listed, and versions from before versioning was disabled stay.

https://github.com/owncloud/reva/pull/892
