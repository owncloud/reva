Enhancement: Cache the machine token of the metadata storage

The CS3 metadata storage called Authenticate before each operation. Now it
keeps the machine token until 80 % of its lifetime is over. Parallel callers
share one Authenticate call. When a service rejects the token, the storage gets
one new token and runs the operation one more time.

https://github.com/owncloud/reva/pull/872
