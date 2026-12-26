Bugfix: Purging the last item in a trashed folder no longer destroys the folder

Purging a single item inside a trashed folder removed the item's name link
with a helper that also removes every parent directory that becomes empty.
When that item was the folder's last child, the trashed folder's own node
directory went too, so the trash entry pointed at nothing: the folder
vanished from the trash listing and could no longer be restored or purged,
leaving its metadata behind. Now only the item's name link is removed.

https://github.com/owncloud/reva/pull/920
https://github.com/owncloud/reva/issues/786
