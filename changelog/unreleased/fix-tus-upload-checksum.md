Bugfix: Validate the TUS Upload-Checksum header again

Since the move to tusd v2 the `Upload-Checksum` header of TUS uploads was ignored. It is now verified when the upload finishes, and a mismatch returns 460 Checksum Mismatch. The value may be base64 (as the TUS spec requires) or hex encoded. Only a request that carries the whole file, a single PATCH or a creation-with-upload POST, is verified; the checksums of partial chunks are ignored. Uploads with a malformed checksum or an unsupported algorithm are now rejected instead of being accepted.

https://github.com/owncloud/reva/pull/879
https://github.com/owncloud/reva/pull/903
