Bugfix: Return 404 for PATCH to a completed TUS upload

With async uploads enabled, an upload session stays on disk after the final
chunk until postprocessing commits it. A subsequent PATCH with the old offset
therefore reached tusd's offset check and returned 409 instead of 404 while
cleanup was still pending. The TUS data path now returns 404 as soon as all
declared bytes have been received, regardless of postprocessing timing.

https://github.com/owncloud/reva/pull/919
