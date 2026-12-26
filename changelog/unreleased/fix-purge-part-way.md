Bugfix: Leave nothing half-deleted when a trash purge fails part-way

Purging a trashed folder removed each node before its blob and stopped at the
first error, so a failure part-way (a blob store outage, say) left nodes
without metadata, blobs nothing referenced and folders listing children that
no longer existed; restoring such a folder brought the dangling entries back.
The purge now deletes a node's blobs (its own and its revisions') before the
node, carries on past a failing child, removes a folder only once all of its
children are gone and removes the name link of every purged child at once. A
folder that cannot be listed is no longer removed. Whatever a failed purge
leaves behind is whole, still in the trash, and a retried purge finishes it.

https://github.com/owncloud/reva/issues/786
https://github.com/owncloud/reva/pull/916
