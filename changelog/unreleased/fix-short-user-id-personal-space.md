Bugfix: List personal spaces of users with short ids

Personal spaces of users whose id has 8 characters or fewer were not listed,
because the space index entries written for them were rejected as malformed.
The parser now also accepts these entries.

https://github.com/owncloud/reva/pull/904
https://github.com/owncloud/ocis/issues/13762
