Enhancement: Cache the service user token

The function GetServiceUserToken called Authenticate on the gateway for each
call. Many services use it for each event or for each request. Now it keeps the
token of each service user until 80 % of its lifetime is over, but for 5
minutes at most. Parallel callers share one Authenticate call. A cancel of one
caller does not stop the shared call, and a timeout of 10 seconds limits it.
The metadata storage and GetServiceUserToken use the same cache code.

https://github.com/owncloud/reva/pull/918
