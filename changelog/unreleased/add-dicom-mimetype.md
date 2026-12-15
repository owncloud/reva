Enhancement: Add the DICOM MIME type

Files with the `.dcm` extension are now detected as `application/dicom`
instead of `application/octet-stream`, so apps registered for DICOM
files, such as the ownCloud Web DICOM viewer, can open them.

https://github.com/owncloud/reva/pull/893
