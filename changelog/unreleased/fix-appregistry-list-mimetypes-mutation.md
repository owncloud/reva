Bugfix: Don't modify registered app providers when listing mime types

Listing the supported mime types cleared the mime types of the app providers
stored in the app registry, without holding the registry lock. This was a data
race, and an app provider that registered again with fewer mime types stayed
listed for the removed ones until the app registry restarted. The app registry
now hides the mime types on copies of the providers.

https://github.com/owncloud/reva/pull/907
https://github.com/owncloud/reva/issues/906
