Enhancement: Name the purged item in the ItemPurged event

The ItemPurged event carried no ID, only the reference of the space, so a
consumer could not tell which item had been purged. The search service, for
one, keeps purged items in its index for that reason (owncloud/ocis#13236).
Decomposedfs now reports the id the purged item had before it was trashed, and
the events middleware puts it in ItemPurged.ID; the storage id is filled from
the request. Emptying the whole trash names no single item, so ID stays empty
there, as it does for drivers that do not report it.

https://github.com/owncloud/reva/pull/921
https://github.com/owncloud/reva/issues/786
https://github.com/owncloud/ocis/issues/13236
