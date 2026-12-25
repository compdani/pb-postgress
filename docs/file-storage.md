# File storage

Files can be stored locally, in S3, or through a file server. `cmd/bucket` is a small file host for a shared database: other instances send files to it with `PUT /files/...` and a bearer token. See [tools/bucket/README.md](../tools/bucket/README.md).

`NewFilesystemForCollection` caches the resolved file mode and host for up to 1 second (invalidated immediately on local `SetFileMode` / `SetFileHost` calls and transaction completion), so a file host change made by another instance takes up to 1 second to take effect. The public `FileMode()` and `FileHost()` methods still read directly from the database.

