Bugfix: Use the context of the caller in the metadata storage

The CS3 metadata storage ignored the cancel and the deadline of the caller. It
started the calls of each operation from an empty context, and the HTTP calls
had no context. Now the cancel and the deadline of the caller reach the gRPC
calls and the HTTP calls. The token of the caller still does not reach the
storage. The Authenticate call keeps its own timeout.

The Upload operation is the exception. It ignores the cancel of the caller, so
a write does not stop halfway. It has a timeout of its own (60 seconds).

https://github.com/owncloud/reva/pull/874
