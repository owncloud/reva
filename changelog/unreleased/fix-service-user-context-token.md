Bugfix: Replace the token in the service user context

`utils.GetServiceUserContextWithContext` appended the token of the service user
to the outgoing metadata. When the given context already carried a token, e.g.
the one of a user, the first token was used and the calls ran as the user
instead of the service user. The token is now replaced, in the outgoing
metadata as well as in the context.

https://github.com/owncloud/reva/pull/905
https://github.com/owncloud/ocis/issues/13774
