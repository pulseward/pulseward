---
title: Archive
description: Copy the audit log, logs, traces and metrics of an organization to an S3 bucket or a network drive before Pulseward deletes them.
order: 20
---

Pulseward deletes data once its [retention](configuration.md) ends. An organization can have it copied to storage of its own first: **Organization settings > Archive** (admins). That is an S3 bucket, or a directory of the server if its operator offers one.

S3 works with AWS S3 and storage with an S3-compatible API, such as Cloudflare R2, Hetzner Object Storage or MinIO.

## Archive to S3

1. Create a bucket and an access key that may write to it. On AWS, `s3:PutObject` and `s3:AbortMultipartUpload` are enough; Pulseward never reads, lists or deletes files.
2. Enter endpoint, region, bucket and keys, and choose **Test connection**. It writes a small `connection-test.txt`.
3. Choose what to archive and start.

The storage must be reachable at a public `https` address. For one in your own network, the operator of the instance sets `PULSEWARD_ARCHIVE_ALLOW_PRIVATE=true`.

## Archive to a directory or network drive

The operator of the instance offers a directory; organizations then choose **Server directory** on the Archive page. For a network drive, mount it on the host (NFS, SMB) and pass it to the container. With Compose, in `compose.override.yaml`:

```yaml
services:
  pulseward:
    environment:
      PULSEWARD_ARCHIVE_DIR: /archive
    volumes:
      - /mnt/nas/pulseward:/archive
```

1. Mount the drive on the host before the container starts.
2. Make the directory writable for the server, uid `10001` in the image: `chown 10001:10001 /mnt/nas/pulseward`. On an SMB mount, use the mount option `uid=10001` instead.
3. Create the marker file, with the drive mounted: `touch /mnt/nas/pulseward/.pulseward-archive`. Pulseward writes only where it finds this file. Without the drive the mount point is an ordinary directory, and the archive would fill the server's own disk.
4. Restart Pulseward, then choose **Test connection** on the Archive page.

Good to know:

- Every organization of the instance may use the directory. Each has a folder of its own, `<organization>-<id>`; it cannot choose a path or open the files in Pulseward.
- Several Pulseward servers of one instance need the same directory at the same path.
- On the disk of the database the archive saves only what compression saves, and is lost with that disk.
- There is no Object Lock: whoever has access to the server or drive can change the files.

## What is copied, and when

In a server directory, `<folder>/<organization>` is `<organization>-<id>`.

| Data | When | File |
|---|---|---|
| Audit log | every night, the day before; at the start also all earlier days | `<folder>/<organization>/audit/2026-12-26.ndjson.gz` |
| Logs, traces, metrics | when the retention of a day ends, until then late data can still arrive | `<folder>/<organization>/<project>/logs/2026-12-26.ndjson.gz` |

Days are UTC. Days without data have no file. The files are gzipped JSON Lines, one entry per line, and readable without Pulseward:

```sh
zcat 2026-12-26.ndjson.gz | jq -r 'select(.severity_number >= 17) | .body'
```

DuckDB reads them directly: `SELECT * FROM read_json('*.ndjson.gz')`. Archived data cannot be searched in or restored to Pulseward.

## When an upload fails

Pulseward tries again, at growing intervals of up to 6 hours, and notifies the organization's admins. Logs, traces and metrics stay for up to 7 days longer than their retention; after that they are deleted without a copy, so that broken storage cannot fill the disk. If only some files fail, the limit is 14 days. The Archive page lists such days.

A single file may take up to 6 hours to write.

For the operator: telemetry is deleted by whole days, so while one organization waits for its storage, the data of that day stays for all of them.

The audit log does not wait for the upload. With its default retention of 365 days there is plenty of time to fix the storage.

After a change of storage, days already copied stay where they are and are not copied again.

## Privacy and protection

- The files hold personal data: names, email and IP addresses, and whatever your logs contain. Pulseward does not delete them, not even when a user or project is deleted. Set lifecycle rules in the bucket, or clean up the directory yourself.
- To keep files from being changed or deleted, for example for an audit, use S3 and turn on Object Lock with a default retention in the bucket.
- The secret key is stored encrypted and never shown again. Changing the storage and stopping the archive are recorded in the audit log.
- An archive is no backup of Pulseward: see [Backup](../operations.md#backup).
