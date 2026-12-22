Enhancement: Read the group share lists of a user in parallel

The jsoncs3 share manager read the share list of each group of the user one
after the other, and then the received states of the user. A user in many
groups waited one storage round trip for each group. The manager now does
these reads at the same time. The `max_concurrency` setting limits the
reads, as it limits the reads of the spaces.

https://github.com/owncloud/reva/pull/915
