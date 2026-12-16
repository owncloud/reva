Bugfix: Keep both versions when a revision name is taken

When a file was overwritten and a revision named after the replaced version's
mtime already existed, an upload with matching checksums deleted that
revision's blob and reused the name, even while the replaced content was
still in postprocessing or when that blob was the file's own, so the file's
content could be lost. With differing checksums the upload was refused, and
restoring a version could overwrite another one. The name is now only reused
when both versions are written and identical; otherwise the new revision gets
a free name next to it.

https://github.com/owncloud/reva/pull/892
