# Potential improvements

Revalidated against the code 2026-09-15. Items confirmed fixed were removed; the rest were checked to still apply.

## Bugs

- The ~60 `wfutils.SendTelegramText` / `telegram.SendText` call sites hand-build legacy Markdown with `fmt.Sprintf`, interpolating filenames, paths and error strings raw. Any unbalanced `_`, `*`, `` ` `` or `[` in those values makes Telegram reject the message ("can't parse entities"); the sender now retries in plain text, so the alert survives but loses its formatting. The root fix is an escaping send helper (`notifications.escapeMarkdown` is the piece to export or mirror) or a move to MarkdownV2, which can also escape inside code entities.
- QScan's repository id is an unvalidated default (`QSCAN_REPOSITORY_ID`, 2), and nothing in the code can tell a wrong repository from an unreachable one: the workflow sends only a repository-relative path, so the server/share half of the resolved path lives entirely in QScan's config. A `ListRepositories` call in `QScanActivities.ready()` (or a startup check) asserting that repository's root would turn a silent per-file `file_error` into one clear configuration failure.
- `runQScanFile` (`workflows/misc/qscan_master.go`, shared by `QScanMaster` and the `QScanFile` children of `QScanRawImport`) turns every non-success terminal status into a non-retryable `QScanAnalysisFailed`. `file_error` is not always about the file: an SMB outage on the QScan host reports the same status, and that transient infrastructure failure becomes a permanent "QC ERROR" alert with no retry. Worth distinguishing `file_error` (retry a few times, widely spaced) from `analysis_error`/`unsupported` (genuinely permanent).
- `notifications.Simple.RenderMarkdown` emits `# Title`, which legacy Markdown has no heading syntax for — Telegram shows the literal `#`. It also forwards `Message` unescaped, which is deliberate for callers that pass their own markup but means `Simple` cannot be used for text from another system.
- `RawMaterialForm` (`workflows/ingest/raw_material.go`) has had no production caller since commit 0ac6d6c removed the XML order form. The watcher path (`cmd/httpin/watchers.go` `doRawImport`) starts one `RawMaterial` per file event with no metadata, so files uploaded together land in separate runs and output folders, get separate QC mails at best, and carry no uploader address at all. A JSON sidecar form for raw material (like `jsonFormSpecs` has for masters) would restore batching and the uploader.
- `utils.IsMedia` (`utils/files.go`) lists only `.mxf`, `.mov` and `.wav`, so an `.mp4` raw upload is imported but gets no ffprobe analysis, thumbnails, previews, transcription or QC.

## Security

- `cmd/httpin/main.go:162` — `ExecuteFFmpeg` trigger gives arbitrary ffmpeg argv (read/write/exfil primitive). Delete or gate it.
- No in-process auth on any httpin route; only CORS middleware. Includes state-changing routes.
- `cmd/httpin/main.go:266` — `cors.Default()` allows all origins; drop or allowlist.
- `cmd/httpin/main.go:269` — workflow triggers reachable over `GET`; no CSRF tokens in any trigger_ui form.
- `cmd/httpin/main.go:30` — `triggeredBy` comes from the request, so the audit trail is caller-controlled.
- `cmd/trigger_ui/masters.go:157` and `cmd/trigger_ui/main.go:67` — form paths are joined under the configured master-trigger and overlay roots, but `..` segments are not rejected, so a crafted value still escapes the root.
- `services/vidispine/vsapi/xml_templates.go` — metadata interpolated into XML via `text/template`, no escaping. Use `encoding/xml`.
- `services/rclone/upload.go:15` — hardcoded internal endpoint, and rclone sends Basic auth over plain HTTP. (The ClickUp token is a public view share token by design, not a secret.)
- `cmd/trigger_ui/templates/*` — 13 templates load Tailwind from a CDN, no SRI/CSP. Vendor the CSS.
- gin runs in debug mode in production (no `SetMode` outside tests); `bootstrap.Serve` (`internal/bootstrap/bootstrap.go`) uses `router.Run`, so there are no server timeouts, body size limits, or graceful shutdown.
- `cmd/httpin/watchers.go` — hardcoded `/mnt/...` paths bypass the mount-prefix overrides; unknown paths fall through to transcode; fixed `LIVE-INGEST` workflow ID collides on concurrent events.
- `services/transcode/multitrack.go:49` — filenames interpolated unescaped into a `drawtext` filter (ffmpeg filter-grammar injection).
- `worker.Dockerfile` — runs as root (the httpin and trigger_ui images set `USER`), unpinned `alpine:latest`, no ffmpeg (audio/video queues panic in that image).

## CI and tooling

- `services/vidispine/vsapi/search_integration_test.go` (build tag `integration`) no longer compiles: it calls `NewClient` with three strings, but `NewClient` takes a `Config` now. Nothing builds that tag in CI, so it went unnoticed; it also makes `golangci-lint --build-tags integration ./...` stop with a typecheck error.
- CI (`.github/workflows/ci.yml`) runs vet, tests, workflowcheck and golangci-lint, but golangci-lint uses `only-new-issues`, so the pre-existing backlog (errcheck, staticcheck, ineffassign, unused) stays. Burn it down and drop the grandfathering.
- No image scanning in `deploy-images.yml` (a Trivy step was drafted and dropped; revisit once base-image noise is acceptable).
- Low or zero test coverage: `workflows/export`, `activities`, `services/ffmpeg`, and no tests at all for `services/baton`, `services/ftp`, `services/filecatalyst`.
- Only `vidispine.Client` has an interface + mock; the other service clients expose a `Config` interface but are concrete structs, untestable without network.
- Test helpers in `utils/testutils` (`audio.go`, `video.go`) panic instead of `t.Fatal`/`t.Skip`, so a machine without ffmpeg sees the ingest and activities suites panic rather than skip.
- `services/transcode` tests were seen failing on ffmpeg 7.x (ProRes `top` AVOption gone) in `Test_ProResHyperdeck`. CI installs Ubuntu's ffmpeg. Either pin the ffmpeg version the tests expect or drop `top`. (`-vsync` was replaced by `-fps_mode cfr`.)

## Simplification and cleanup

- `workflows/vb_export/` — `abekas`, `hyperdeck` re-run `AnalyzeFile` although `VBExport` (`vb_export.go:210`) already analysed the input and could pass the result down.
- Enum stragglers, second round (the first round is done: watch folders, Vidispine job states and shape tags, Directus short status / media item type / image style, `VBExportParams.Destinations`; all encode as bare strings via `internal/enumjson`, so no history migration was needed): `VXExportParams.Destinations []string` (`vx_export.go:42`) although `AssetExportDestinations` exists; `MoveMBFileParams.Shapes []string` and `VBExportParams.SubtitleShapeTag string` could be `vsapi.ShapeTag`; `languages.MBPreviewTag string` is a shape tag too; Cantemo task states `"STARTED"`/`"SUCCESS"` in `activities/cantemo/files.go:54`; `paths.Drive` hand-rolls the JSON methods `internal/enumjson` now provides.
- JSON tags on workflow payload structs are inconsistent (~200 snake_case vs ~250 camelCase in `workflows/`); settle one convention — the choice is permanent for replay.
- `interface{}`/`any` where types would do; 15 activities return `(any, error)` to satisfy `Execute`.
- Dead code: `cmd/fakerclone/` (unreferenced), `vsapi.ListFilesForStorage` + `ListFilesFilter` (defined, never called), assorted unused helpers flagged by `unused`.
- Long functions: `doIncremental` (`incremental_ingest.go`), `VXExport` (`vx_export.go`), `GenerateShort` (`generate_short.go`) are each well over 120 lines and decompose naturally.
- `emails.Message` carries `CC`/`BCC` that `UtilActivities.SendEmail` never reads; every recipient gets a separate `To`-only mail. Either honour them or drop the fields.

## Config

- `cmd/httpin/watchers.go:128` — the transcode-root regexp is a package-level var built from `environment.Get()`, so it is evaluated before `bootstrap.LoadEnv` runs in `main` and ignores a `.env` override.
- `cmd/worker/readme.md` documents 4 of the 6 queues in `environment/queues.go` (missing `live-ingest` and `debug`).
- Mount-prefix getters in `environment/environment.go` still hand-roll the default-fallback pattern; defaults belong in `Config`.

## Demux check (added 2026-09-17)

- The verdict hinges on ffmpeg's log severities plus a regexp (`demuxCorruptionWarning`) that promotes "corrupt", "sync lost", "partial file" and "truncat" warnings to errors. Any other demuxer warning that means damage still yields PASSED WITH WARNINGS. Review real-world reports for a while and extend the list.
- The check runs on every ingest site except `Incremental` (growing live files, where a full read is meaningless) and the derived imports (previews, subtitles, transcriptions). The raw-material path filters with `utils.IsMedia`, so its `.mp4` gap (see Bugs) applies here too.
- `demuxCheckBeforeImport` (`workflows/ingest/demux_check.go`) never blocks the import. A `FailOnErrors` switch, or routing FAILED verdicts to a holding folder instead of Mediabanken, is the natural next step once the reports have earned trust.
- `ffmpeg.ProbeResultToInfo` (`services/ffmpeg/progress.go`) indexes `info.Streams[0]` without checking, so a probe of a file with zero streams panics the activity. `DemuxCheck` guards it locally; `GetStreamInfo` and every caller of it do not.
- `BmmIngestUpload` mails `params.UploadedBy` as if it were an address; the demux check filters non-addresses out (`emailRecipients`), but the "BMM Upload successful" mail at the end of the workflow does not, and SendGrid rejects a bare name.
- The production Video worker's ffmpeg rebased subtitle timestamps to an output `-ss` point, while ffmpeg 8.0.1 and 9.0.1 keep source times (the VX-517822 export put its first cue at 00:00:00). `MergeSubtitles` no longer uses ffmpeg, but other cuts may also depend on `-ss` semantics. Check which ffmpeg the Video queue workers actually run against `transcode-worker.Dockerfile` (8.0.3).
- `SeqToClips` (`services/vidispine/clips.go`) computes seconds as `Samples / TimeBase.Denominator` and ignores `TimeBase.Numerator`, which is wrong for any timebase whose numerator isn't 1.
- `MergeSubtitles` keeps ffmpeg's cut semantics: a cue straddling a clip's in-point is dropped, and one straddling the out-point keeps its end and overlaps the next segment. Clamping both to the clip range is probably what viewers expect.
- `MergeSubtitlesByOffset` still shifts with ffmpeg `-itsoffset`; a negative offset would make ffmpeg shift the whole stream so the first cue sits at 0, the same failure as above. It could reuse the Go SRT helpers in `services/transcode/srt.go`.

## Moving files between storages (added 2026-10-02)

- `MoveFilesWorkerFlow` (`workflows/misc/slow_move_files.go`) only logs a failed move and carries on, and `MoveMBFile` only signals it, so the workflow the trigger UI started reports success even when the file never moved.
- The `/move-files` VX-ID form always sends `Shapes: ["original"]`, although `MoveMBFileParams` takes any shape tags.
- `Cantemo.MoveFileWait` returns nil when it finds no `MOVE_FILE` job, and `WaitForJobCompletion` returns a FAILED or ABORTED status without an error, so a move can "succeed" without moving the file. `MoveStorageFiles` works around it by skipping a file that is still listed on the source after its move.
- The trigger UI's workflow details page doesn't show a workflow's result, so the `MoveStorageFiles` dry-run counts can only be read in the Temporal UI.

## Worker scheduling and the Temporal SDK (added 2026-10-26)

- `cmd/worker/main.go` sets `MaxConcurrentActivityExecutionSize: activityCount` with the comment "Doesn't make sense to have more than one activity running at a time", but `ACTIVITY_COUNT` defaults to 5 (`environment/config.go`). A transcode node running several heavy ffmpeg jobs still polls for more while other nodes are idle.
- `services/transcode` tests fail against ffmpeg 9.0.1: the ProRes Hyperdeck command passes `top` as an encoder option (`Codec AVOption top ... is not a encoding option`). HAP and multitrack tests fail too. Production images are on 8.0.3, so this bites on the next ffmpeg upgrade.
- `services/cantemo` and `services/telegram` tests reach the network (vault.bcc.media, api.telegram.org) and fail offline; they could be integration-tagged.
## Transcription (added 2026-10-13)

Found while switching to the new transcriber service (`../transcriber`).

- Resolved 2026-10-14: a retry of `Transcribe` resumes the job its last attempt left on the same transcriber (heartbeat details `TranscribeHeartbeat`). What it still can't resume is in the items below.
- Resolved 2026-10-14: a transcriber `FAILED` with `error: "timeout"` is no longer retried (`TRANSCRIBER_JOB_TIMEOUT`).
- Resolved 2026-12-01: the transcriber is a Temporal worker itself and serves `Transcribe` on the `transcribe` queue, so the flows-side HTTP client, the `transcribe` flows worker, `TRANSCRIBER_BASE_URL` and `TRANSCRIBE_QUEUE_ENABLED` are gone. This also resolved the orphan-before-heartbeat, cross-host-identity and shared-alias items that were here: the job is submitted in-process, and a retry finds the previous job by ID in the transcriber's own store. What remains lives in the transcriber: a retry after a hard crash (no graceful stop) that lands on another transcriber still submits a new job, and the crashed host reruns its recovered copy on restart.
- `workflows/misc/upddate_relations.go`: the filename has a typo ("upddate").
- `UpdateAssetRelations` (`activities/vidispine/meta.go`) reads `title[len(title)-4]` without checking the title's length. A related item whose title, after the extension is cut off, is shorter than 4 characters makes the activity panic.
- The safe-title logic (spaces to `_`, strip non-alphanumerics, collapse `_`) is written inline in `GetDataForExport` (`services/vidispine/export.go`). Moving it into a helper would let other jobs, such as `CopyVXWithRelated`, name their folder by title instead of by VXID.

## Media Brain transcript delivery (added 2026-11-17)

- `TranscribeVX` hardcodes `Language: "no"` for the `ImportSidecarSubtitle` child, whatever language the run was asked to transcribe. A transcript in another language is registered in Mediabanken as Norwegian.
- Brain: an asset's versions are fetched with `versions(first: 500)` to pick the latest. A `latestVersion` field on `Asset` would avoid paging and the cap.

## Transcription model (added 2026-11-20)

- `services/transcode/subtitles_test.go` is not gofmt-clean.
- The ingest workflows (`workflows/ingest/*`) start `TranscribeVX` without a model, so they always get the transcriber's default. If a model should be chosen per source or language, they would need a setting for it.

## Cantemo move polling (added 2026-11-20)

- `MoveFileWait` (`activities/cantemo/files.go`) waits with `time.Sleep`, so a cancelled activity keeps polling until the task ends. A `select` on `ctx.Done()` would stop it promptly.
- `MoveFileWait` only treats `PENDING` and `STARTED` as in progress. If Cantemo's tasks are Celery tasks, `RETRY` also means "not done yet" and currently fails the move.
- `cantemo.Client.GetTask` (`services/cantemo/client.go`) doesn't check the HTTP status. An error response decodes to an empty state, and the move fails with the unhelpful "task failed with status: ".

## QScan and transcription (added 2026-11-25)

- QScan files that end in `file_error` "No thread available" are reported as an analysis failure. With the QScanLock this should only happen when someone starts a job by hand in the QScan GUI. Treating that status as "busy, try again" would also cover that case, but needs a way to re-queue an errored file, and `QScanEnsureFile` currently returns the errored entry again.
- `QScanEnsureJob` creates one QScan job for each file and never pauses or removes it. If QScan counts a finished job as still running, the jobs pile up in the GUI. Reusing one job for each template would avoid that.
- The transcriber answers an unknown `model` with HTTP 400 (`unknown model: scribe-3`). `Submit` returns it as an ordinary error, so the activity retries a request that can never succeed. A 4xx from `POST /transcription/job` should become a non-retryable error. Checking the model against `GET /models` in httpin would also reject a typo before a workflow starts.

- `workflows/vb_export/vb_export_hippo_v2.go` `copyImageToOutputDir` discards the error from `wfutils.CopyFile` (`_ = ...`), so a failed image copy goes unnoticed until the rclone copy of a missing file fails (or worse, copies a stale file).
- `AddFileToPlaceholder` (`activities/vidispine/files.go`) retries Vidispine's 400 "That file has already been imported" like any other error. That can never succeed on retry; it should be non-retryable, or treated as success when the file already belongs to the target item (e.g. an earlier attempt that timed out after the import went through).
- `IngestSyncFix` (`workflows/ingest/sync_fix.go`) writes the shifted audio over the Vidispine files in place. The only copy of the originals is in the workflow temp folder, which gets cleaned up. A bad sync can't be undone once that folder is gone. It should keep a durable pre-sync copy, or write to a new file and swap the shape.
- `RelateAudioToVideo` (`workflows/ingest/import_audio_from_reaper.go`) logs `fmt.Sprintf("SetVXMetadataFieldActivity: %s", err)` instead of a message with key/value pairs.
- **Live ingest corrupts the MXF.** `rsync.IncrementalCopy` (`services/rsync`) runs with `--inplace --append`, which only ever copies bytes past the destination's current length. The recorder goes back and rewrites earlier parts of the MXF, such as the header and partition packs, including after ingest finishes. Those rewrites never reach the copy. For VX-520363 the Isilon copy ended up the same size as the source but with different bytes at the start, middle and end, and a broken index ("PreviousPartition isn't a PartitionPack", "failed to find absolute offset ... partial file?"). Exports of it failed, and the auto sync measured -52 min from it. After the transfer-complete signal, the final copy should run without `--append` (rsync's delta mode, or a checksum compare), or check the copy against the source.
- **Retries fail with "Permission denied".** Transcode outputs in `/mnt/temp` are created `rwx------` and the workers run as different users. If an attempt fails and leaves a partial output, the next attempt on a worker running as another user can't overwrite it. That's what made the VX-520409 export retry 15 times. Remove the old output before running ffmpeg, or create outputs group-writable.
- **ffmpeg's error gets cut off.** `utils.tailForError` keeps 4 KB of stderr. For a multi-track MXF that is almost all stream-listing noise, and together with the stack trace it goes over Temporal's failure size limit. The server cuts off the end, which is where ffmpeg says what went wrong, or replaces the whole message with "Failure exceeds size limit". Keep about 1 KB and drop the indented stream and metadata lines.
- **The video merge runs on the main export's 10-attempt retry policy**, and when the child workflow fails it is retried as a whole. A deterministic failure is retried about 20 times before anyone sees it.
- Nothing deletes `s3://transcriber-temp/workflows/<run>/` (uploaded audio and transcripts) after a transcription; it relies on a lifecycle rule on the bucket in garage. Check there is one, or add a cleanup step.
- `S3CopyFile` sends an S3 copy through the rclone server's `garage:` remote, while the `AssetIngestDrive`/`MassiveIngestDrive` paths go through `s3prod:`. S3 locations are spread between `paths` drives and raw s3:// URLs; an S3 drive or type in `paths` could join them up.
- `paths.Parse` is ambiguous for the S3, Brunstad and LucidLink drives. They all share the Linux and client prefix `/dev/null/`, and `Parse` walks a map, so `p.Linux()` parsed back can come out as any of those drives. Only the rclone form round-trips. Give each drive its own placeholder prefix, or have `Parse` skip `/dev/null/`.

## Scrub sheets (added 2026-12-04)

- Nothing deletes the scrub sheets of older runs. Each `ScrubSheetsMediaBrain` run writes a new `<root>/<assetId>/<runId>/` folder and replaces the version's set in Brain, but the earlier folders stay on disk. Once Brain no longer refers to them they could be removed, for example by a scheduled sweep that asks Brain which copies under the scrub location are still in use.
- `ffmpeg`'s `fps` filter with its default `round=near` takes the last frame before `(n+0.5)/fps`, not the frame on screen at `n/fps`. For frame sampling at a time (thumbnails, contact sheets), `round=up` is the exact one. Any other code that samples frames with `fps=` should be checked for this half-interval shift.
- `services/transcode/subtitles_test.go` is not gofmt-formatted.

## Audio relations (added 2026-12-06)

- The `UpdateAssetRelations` activity (`activities/vidispine/meta.go`) indexes `title[len(title)-4]` without checking the length. A related item whose title is shorter than 4 characters after the extension is dropped (for example "ab.wav") panics the activity.
- Relations are added through Cantemo (`cantemo.Client.AddRelation`) but read and, since `RelinkAudio`, deleted through Vidispine. If Portal keeps its own copy of relations, a Vidispine delete may not show up in the Portal UI right away. If it doesn't, move to a Cantemo delete endpoint.

## VOD encode ladder (added 2026-12-11)

- `VideoH264` (`services/transcode/video.go`) never reads `Bitrate` or `BufferSize`, so the bitrate table in `workflows/export/prepare_files.go` (10M down to 320k, 2M buffer) has no effect. Every rung is plain CRF 22 with no `-maxrate`/`-bufsize`, so peak bitrates are unbounded, which is bad for adaptive streaming. Either wire them in as a VBV cap or delete the table.
- `VideoH264` asks for `-profile:v high422` with `-level:v 1.3` and outputs `yuv420p`. Level 1.3 is far too low for HD, and the profile doesn't match 4:2:0 output, so x264 either overrides both or writes wrong signalling. Use `high` and drop the level, or set it per resolution. Measured on WOSH S01E01: x264 really encodes with `ref=1` because of level 1.3, and the uncapped 1080p rung averages 13.4 Mbps (peaks 21 Mbps per 5.76 s segment), 6.6× the 720p rung.
- Audio languages are spread across the rung MP4s (`mux_files.go`) only because of MediaPackage's 9-track limit. If MediaPackage goes away, every audio language can go in its own audio-only CMAF track instead.

## Rclone job waits (added 2026-12-14)

- `RcloneWaitForJob` (`activities/rclone.go`) turns every `CheckJobStatus` error into the non-retryable `rclone_job_failed`, including rclone's `job not found`. When thousands of copies are queued (seen after resetting ~15k TranscribeVX runs), the wait activity starts after rclone has already finished and expired the job, so a copy that worked fails the workflow. Treat `job not found` as "check the destination" (or retryable), and/or raise the rclone server's `--rc-job-expire-duration`.

## Shape paths (added 2026-12-15)

- `Shape.GetPath` (`services/vidispine/vsapi/shapes.go`) strips the URI scheme with `URI[0][7:]`. That assumes `file://`: a URI shorter than 7 characters panics, and an `s3://` or other URI gives a wrong path. Parse the URI and check its scheme instead.
- `workflows/vb_export/vb_export.go` calls `paths.MustParse(shape.GetPath())` in workflow code (lines ~223 and ~268). A shape on unknown storage panics the workflow task, and Temporal retries that task forever instead of failing the workflow. Use `paths.Parse` and return the error.

## B2 export (added 2026-12-23)

- `VXExport` (`workflows/export/vx_export.go`) reads `data.Clips[0]` right after `announceExportStarted` has announced "No clips found". An export without clips panics the workflow task, which Temporal retries forever. Return an error instead.
- `wfutils.PublishEvent` (`utils/workflows/event.go`) calls `uuid.NewString()` directly in workflow code, so the event ID differs on replay. Use `workflow.SideEffect`.
- The `activities` tests write to `activities/testdata/generated` and fail with "File exists" when the outputs of an earlier run are still there. Use `t.TempDir()`, or pass `-y`.
- `GetTimedMetadataChapters` (`activities/platform/chapters.go`) replaces a chapter timestamp of 0 with `OriginalStart`, the clip's in-point in the source item. A chapter at the start of a subclip then gets a time past the end of the export. A B2 export stops with an error on it; VOD exports send it on.
- The download files' `Resolution` (`handleFileWorkflowFuture` in `workflows/export/vx_export_vod.go`) is the requested size, not the encoded one. A 4:3 source exported at 1920x1080 becomes 1440x1080 but is announced as 1920x1080.
- `prepareAudioFiles` (`workflows/export/vx_export_vod.go`) only logs a failed AAC encode, and `assignLanguagesToResolutions` drops languages beyond 8 per rendition. In both cases a VOD export succeeds with languages missing. B2 exports check for both.
