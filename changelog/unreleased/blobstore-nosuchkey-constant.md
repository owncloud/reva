Change: Compare the S3 error code with minio.NoSuchKey

The s3ng blobstore's Delete now compares the error code with the minio-go
constant minio.NoSuchKey instead of the string literal, as suggested in the
review of the original change. No change in behaviour.

https://github.com/owncloud/reva/pull/922
https://github.com/owncloud/reva/pull/785
