Change: Answer the desktop client connection check without storage access

The ownCloud desktop client sends a `PROPFIND` with `Depth: 0` and `Prefer: return=minimal` for the single property `DAV:getlastmodified` to `/remote.php/webdav/` about once per minute, only to check whether its access token is still valid. Computing the properties of the legacy webdav root needs a lookup of all spaces mounted below it, including every received share, so this check was one of the most expensive requests on servers with many connected desktop clients.

A request of this shape is a status check. ocdav now answers exactly this request on `/webdav/` and `/remote.php/webdav/` without calling the gateway, for authenticated users only. The response is a 207 Multi-Status with a 200 OK status and no properties, the minimal form defined in RFC 8144. The root `getlastmodified` is therefore no longer reported for this request. All other requests, including the same request without `Prefer: return=minimal` and other `Depth: 0` requests for the legacy root like quota lookups, are not affected.

The connection check now only confirms that the client is authenticated. It no longer fails when the gateway or the storage of the user is unavailable, such problems show up in the following sync requests instead.

This is the new default. The new `resolve_legacy_root_properties` option restores the previous behaviour.

https://github.com/owncloud/reva/pull/914
