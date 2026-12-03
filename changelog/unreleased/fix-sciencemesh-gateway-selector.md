Bugfix: Look up the gateway per request in the sciencemesh shares handler

The `create-share` endpoint of the sciencemesh HTTP service resolved the gateway
client once when the service started and kept it. When the gateway moved to
another address, for example after a restart in Kubernetes, the endpoint kept
calling the old address and failed until the service was restarted. It now
asks the gateway selector for a client on every request, like the other
sciencemesh handlers.

https://github.com/owncloud/reva/pull/888
