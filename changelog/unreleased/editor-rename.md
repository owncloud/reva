Enhancement: Allow the opening editor session to rename a locked file

We added a host-only session field to the app open response and used it to
authorize WebDAV MOVE requests for locked documents. Refreshing the lock
preserves the original session. We also added the OC-If-FileId header so a
rename can check the source file ID and avoid moving a replacement file.

https://github.com/owncloud/reva/pull/910
