// Package assets builds and publishes the assets of a cloud assembly: upstream's cdk-assets-lib, which toolkit-lib publishes with, and toolkit-lib's glue around it (H.2).
//
// A [Publisher] serves one action; the work graph's asset nodes call [Publisher.Build] and [Publisher.Publish], and its pruning calls [Publisher.IsPublished] (I.2).
// [AllowCrossAccount] reads whether an environment's toolkit stack lets assets go to another account's bucket, and [Manifest] collects the assets a deployment adds itself, such as a large template (F.3).
// File assets are published here; container images arrive with H.3.
//
// # Design
//
// One Publisher serves every stack and manifest of an action, where toolkit-lib keeps one per manifest and environment (H.2-D1).
// Its caches key on what they are about: bucket ownership on the bucket and the expected account, bucket encryption on the bucket, and each destination's account on its environment and role, while AWS access is [awsauth.Access]'s, cached per environment, region and role.
// A destination is reached with its own role, assumed for writing, in its own region or else its stack's, its placeholders resolved with its stack's environment (H.1-D3), through [awsauth.Access.ForDestination], which falls back to the base credentials for the right account as every other access does.
// S3 clients take [awsauth.S3Options], for path-style addressing with S3 emulators (H.2-D7).
//
// Publishing a file asset follows upstream's file handler: the bucket's owner is checked with GetBucketLocation, without and, when cross-account publishing is forbidden, with the expected owner, giving upstream's three errors; the existence check, unless forced, lists the key with ListObjectsV2, never HeadObject, and counts an object of 22 bytes or less as missing (H.2-D5); the bucket's default encryption, read once per bucket, gives the upload's encryption headers; then the asset is packaged and uploaded with its content type and a SHA-256 checksum.
// A directory is zipped into the manifest directory's .cache/<asset ID>.zip, reused when it is there; a file is uploaded as it is, with the content type mime 2.6.0 gives its name; an executable source runs, never through a shell, and the path it prints is uploaded as a zip.
// The upload is the port's own, on the S3 client, where upstream's is lib-storage's: one PutObject up to 5 MiB, and a multipart upload beyond, 4 parts at a time, aborted when it fails (H.2-D2).
//
// The zip is deterministic within Go, and has the same entries as the CLI's, but not its bytes, whose deflate is zlib's (H.2-D3, ADR 0001): regular files only, symbolic links followed, dotfiles included, each with its mode, deflated, and dated 1980-01-01 00:00 with no extended timestamp, so that an empty directory gives the 22-byte empty zip.
// Both tools check and upload the key the asset manifest names, which synthesis hashes from the source, so each finds the other's object published whatever its bytes.
//
// The content types come from a table generated from mime 2.6.0's type lists, which `./walle upstream mime` copies from the npm registry and `./walle check` verifies; until it has run, the table is empty, and every file but a zip is uploaded as application/octet-stream.
//
// Messages are upstream's progress events as toolkit-lib turns them into messages: start, success and fail are CDK_ASSETS_I5270, I5275 and E5279, and the rest CDK_ASSETS_I5271, each "<stack name>: <type>: <text>", in plain text, where upstream's stack name is bold.
// They are sent with the host's Notify, whose error fails the action, where upstream doesn't wait for them.
// An executable's command line and each line of its output are sent too, where upstream discards them, and a failure carries its standard error (Epic H's EH-2).
//
// Every S3 call and command takes ctx; a cancelled zip removes its temporary file, a cancelled command's process group is killed, and a failed multipart upload is aborted under context.WithoutCancel, as cleanup (G.10).
// No upload starts anything the next run can't see: an object exists only once a PutObject or CompleteMultipartUpload completes, and the existence check finds one whose outcome cancellation hid.
//
// Upstream's defects that are fixed:
//
//   - each build and publish returns its own error, where upstream's publisher keeps every failure it has had, so that one failure fails every later build and publish of the manifest (Epic H's EH-5).
//
// Upstream behaviours that are mirrored while their fixes wait for review, each in one function that names its decision:
//
//   - an asset with several destinations is packaged once per destination, concurrently, its command run each time (H.2-D4, packageOnce);
//   - IsPublished doesn't check the bucket's owner, so where cross-account publishing is forbidden an object in another account's bucket counts as published (H.2-D5, ownedForSkipping);
//   - a bucket whose default encryption is aws:kms:dsse gets no encryption header (H.2-D6, encryptionFor);
//   - the progress percentage is counted over the entries of the asset's manifest, builds and publishes both, so it passes 100; messages start with the stack name of the manifest's first entry seen; and the event's asset is never set (H.2-D8, publishEvent, which is why [Entry] has Manifest and ManifestEntries);
//   - the zip's entries are in fast-glob's order, breadth first, and a symbolic link that can't be followed, a cycle's included, is left out (H.2-D3, zipEntries);
//   - a zip that fails for any reason but cancellation leaves its temporary file (H.2-D3, keepTempZip);
//   - a cancelled context counts as not published, as any failure to check does (H.2-D9, notPublishedAfter);
//   - the S3 endpoint path-style addressing tests is read from AWS_ENDPOINT_URL_S3 or AWS_ENDPOINT_URL (H.2-D7, in awsauth).
//
// The legacy publishAssets for CDK v1 metadata assets isn't ported, as such stacks are refused (Epic E's EE-3).
package assets
