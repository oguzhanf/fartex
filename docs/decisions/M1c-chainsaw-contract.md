# M1c: the Chainsaw contract

Status: measured on 2026-12-12 with the pinned versions below. This file says what
Chainsaw really does. The code in `internal/detect/chainsaw` follows this file, not
the plan. Where the two differ, the section "Differences from the plan" says so.

## Versions and pins

Every URL below was fetched and its SHA-256 compared before it was written here.
`deploy/detect/ruleset.json` holds the same values, and `deploy/detect/detect_test.go`
fails if the Dockerfile and the manifest differ.

| What | Pin |
|---|---|
| Chainsaw binary | `https://github.com/WithSecureOpenSource/chainsaw/releases/download/v2.18.1/chainsaw_x86_64-unknown-linux-gnu.tar.gz`, SHA-256 `903c993dcf43455992863437b0215e6d79a7746d6a362c50401ed3373073f901` |
| Chainsaw source | tag `v2.18.1`, commit `a9501263afe05c6ecc7bb9d04e492f9492dfadb4`; archive `https://github.com/WithSecureOpenSource/chainsaw/archive/refs/tags/v2.18.1.tar.gz`, SHA-256 `68b9abf1037ab0460554cfc3fa1d2d79505204fa2fea2b2b0547e39d5a99603e` |
| Sigma rules | release `r2026-07-01`, commit `552f3fee420ef232a8e5790c4fae591847e32347`; `https://github.com/SigmaHQ/sigma/releases/download/r2026-07-01/sigma_all_rules.zip`, SHA-256 `5725c91b5813587ad6a4b0b8e0233fa44348b1595f818d8b7fd39d6033385085` |
| `ruleset_version` stored with each run | `sigma-552f3fe` |
| Sigma licence file | `https://raw.githubusercontent.com/SigmaHQ/sigma/552f3fee420ef232a8e5790c4fae591847e32347/LICENSE`, SHA-256 `4213ed7e21d9435b0aa0aa7d11016e6ab3e4664fa71738ff507306fadce79597` (it points to DRL 1.1) |
| DRL 1.1 text | `https://raw.githubusercontent.com/SigmaHQ/Detection-Rule-License/bcbdc605172d00390572cd774ba395ec9e975dfc/LICENSE.Detection.Rules.md`, SHA-256 `d5f4c36a0528e01cfdd9e4fc60879201d3af49b41c520200643d321fe53da5f9` |
| Build image | `golang:1.25.5-bookworm@sha256:d9132cce84391efab786495288756d60e1da215b1f94e87860aeefc3d4c45b6d` |
| Runtime image | `gcr.io/distroless/cc-debian12:nonroot@sha256:9dac0a79194e45a7da0158a9c6da57b217585af0786db3845d1f0ec1a0dd182f` (Chainsaw is a glibc binary, so the static base of the other services does not work) |

`chainsaw --version` prints `chainsaw 2.18.1`. The service reads that line at start
and stores `engine_version` = `2.18.1`; the ruleset version comes from the manifest in the image.

The Chainsaw GitHub release has no rules. The rules are the Sigma release zip; the
build keeps only `rules/windows/**/*.yml` (2,240 files). Chainsaw loads 2,210 of them
and says `30 not loaded` (rules that need a Sigma feature Chainsaw 2.18.1 does not have).
That is normal and is not an error. The count is logged at start.

Risk: GitHub builds source archives of a tag when asked, and does not promise the same
bytes forever. The binary and the Sigma zip are release assets, which are stable. If the
source archive hash ever changes, the `source-check` stage of `build/detect.Dockerfile`
fails and the commit above still names the exact source. This is an open item.

## The command

```
chainsaw --no-banner hunt <input.evtx> -s <rules dir> --mapping <mapping file> --jsonl
```

Real values in the image: `/app/chainsaw/chainsaw`, rules `/app/rules/windows`,
mapping `/app/chainsaw/mappings/sigma-event-logs-all.yml`. Fartex starts it with an
argument list (no shell), with a minimal environment (`PATH`, `HOME` set to the private
scratch directory, `LANG`, `RUST_BACKTRACE=0`), in its own process group, and with the
working directory set to the scratch directory.

The input is a copy of the evidence file named `input.evtx` in a private directory
made by fartex (`<scratch>/run-*/`). The original file name never reaches Chainsaw.
`-q` is not used (it hides the line that counts the detections, which fartex checks).
`--skip-errors` is not used (a file that Chainsaw cannot read must be a failed run, not a
silent one).

Output:

* stdout holds only the detections, one JSON object per line (JSON Lines).
* stderr holds progress and errors, with ANSI colour codes. Fartex strips the codes,
  keeps at most 64 KiB, logs it, and never sends it to the analyst.
* All detections are printed at the end, after the whole file was read. Chainsaw does
  not stream. A limit on the number of events therefore cannot save Chainsaw memory;
  it limits what fartex reads and writes.
* The order of the lines is not stable between runs.

stderr lines that fartex relies on (colour removed):

```
[+] Loading detection rules from: /app/rules/windows
[!] Loaded 2210 detection rules (30 not loaded)
[+] Loading forensic artefacts from: input.evtx (extensions: .evtx, .evt)
[+] Loaded 1 forensic artefacts (68.0 KiB)
[+] 2 Detections found on 1 documents
```

The last line says how many detection lines were written (the first number) and on how
many events (the second). Fartex compares the first number with the lines it read. A
difference ends the run as failed (`incomplete`), so a cut pipe cannot look like a clean run.

## The JSON Lines shape

One line is one detection: one rule that matched one event (or, for `aggregate`, a group
of events). One event can match several rules and then appears in several lines. The
sample `tchopper` gives 488 lines on 244 distinct events.

```json
{"group":"Sigma","kind":"individual",
 "document":{"kind":"evtx","path":"/work/in/input.evtx","data":{"Event":{
   "EventData":{"CommandLine":"cmd.exe /C whoami > ...","NewProcessName":"C:\\Windows\\System32\\cmd.exe",
                "SubjectUserName":"FS01$","SubjectDomainName":"OFFSEC", "...":"..."},
   "System":{"EventID":4688,"Channel":"Security","Computer":"fs01.offsec.lan","EventRecordID":2004853,
             "TimeCreated_attributes":{"SystemTime":"2021-06-10T21:21:26.3907508Z"},
             "Provider_attributes":{"Name":"Microsoft-Windows-Security-Auditing","Guid":"{...}"}},
   "Event_attributes":{"xmlns":"http://schemas.microsoft.com/win/2004/08/events/event"}}}},
 "name":"HackTool - CrackMapExec Execution Patterns",
 "timestamp":"2021-06-10T21:21:26.390750800+00:00",
 "authors":["Thomas Patzke"],
 "level":"high","source":"sigma","status":"stable",
 "falsepositives":["Unknown"],
 "id":"058f4380-962d-40a5-afce-50207d36d7e2",
 "logsource":{"category":"process_creation","product":"windows"},
 "references":["https://github.com/byt3bl33d3r/CrackMapExec"],
 "tags":["attack.privilege-escalation","attack.execution","attack.t1059.003"]}
```

Facts that the parser (`internal/detect/chainsaw/parser.go`) depends on:

* `kind` is `individual` (one `document`) or `aggregate` (a list `documents`). Both are handled.
  An aggregate line (a count rule) gives one match for each event that made the rule match, marked as aggregate.
* `document.data.Event.System`: `EventID` is a number, or an object with a `#text` key when
  the event has qualifiers. `EventRecordID` is a number. `Channel` and `Computer` are text.
  The time is `TimeCreated_attributes.SystemTime` (UTC, 100 ns resolution). A record
  without a channel or a record id cannot be linked back to the file, so it is skipped and counted.
* The event body is `EventData` for most events and `UserData` for some (for example
  the System log service-control events). Fartex reads both.
* `level` is `informational`, `low`, `medium`, `high` or `critical`. `informational`
  becomes the fartex severity `info`. An unknown level becomes `info`.
* `tags` are Sigma tags: `attack.<tactic>` and `attack.t<id>[.<sub>]`. Fartex splits them
  into tactics and technique ids (upper-case `T1059.003`), and keeps other tags out.
* `authors` is a list and may be missing or hold one long string. It is cut and bounded.
* `references` is a list and may hold anything. It is bounded to 10; the API returns only
  `http` and `https` links.
* Field names are those of the event. Only the allow-list in `internal/detect/normalize`
  (24 names such as `CommandLine`, `Image`, `TargetUserName`) is kept, each cut at 4 KiB,
  64 KiB per event. The whole `data` object is never stored.
* The `path` field holds the scratch path. It is ignored and not stored.
* Lines can be long (the event is repeated in full). Fartex reads with a limit of 16 MiB
  per line; a longer line ends the run as failed.

## Exit codes and bad input

All measured with the pinned build, with no `-q` and no `--skip-errors`.

| Input | Exit | stdout | stderr, last line |
|---|---|---|---|
| good file, matches | 0 | detections | `[+] N Detections found on M documents` |
| good file, no match | 0 | empty | `[+] 0 Detections found on 0 documents` |
| empty file (0 bytes) | 1 | empty | the file is loaded (0 B), then an error |
| text file named `.evtx` | 1 | empty | the file is loaded (18 B), then an error |
| `ElfFile\0` then zeros | 0 | empty | silent: no error and no detection |
| real log cut at 40,000 of 69,632 bytes | 0 | empty | silent: no error and no detection |
| missing input file | 1 | empty | `[x] Specified event log path is invalid - <path>` |
| missing rules directory | 1 | empty | `[x] Specified event log path is invalid - <path>` |
| no input path | 1 | empty | `[x] No valid detection rules were found in the provided paths` |
| unknown option | 2 | empty | usage text (seen in the spike) |

The important result: a cut-off or damaged log gives exit 0 and no output. That looks the
same as a log with no matches. Fartex must not report that as a clean analysis. So
fartex checks the structure of the file itself, before Chainsaw runs, in
`internal/detect/evtx`: the magic `ElfFile\0`, the header size (128), the header block (4096),
and that every chunk that the header declares is present and starts with `ElfChnk\0`. A file
that fails is never passed to Chainsaw; the run ends `failed` with one of these plain messages:

* "This file is not a Windows event log, so it was not analysed."
* "This event log is cut off: the file is shorter than its header says. It was not analysed."
* "This event log is damaged: some of its parts are not valid. It was not analysed."

### Damage inside the file (review, 2026-12-13)

The first check looked at the header and at the chunk magic only. It now checks the file header
checksum, the header checksum and the event-records checksum of every chunk (CRC-32), and walks the
records of every chunk. Chainsaw checks none of these. Measured with the pinned build on
`c_tchopper_service` (244 events), one change at a time:

| Damage | Chainsaw alone | Fartex |
|---|---|---|
| one byte changed in the records of one chunk | Chainsaw ignores the checksums, so it gives no sign; what it reads of the damaged records depends on where the byte is | the chunk is found by its checksum; the run is `partial`: "1 of 17 parts of this log could not be read and were skipped." |
| the magic of one chunk flipped | exit 1 for the whole file, no output | the chunk is cut out; the rest is analysed; `partial` |
| the first record signature of one chunk flipped | exit 1 for the whole file | the same |
| every chunk bad | not measured | `failed`: "This event log is damaged: some of its parts are not valid. It was not analysed." |
| the dirty flag set, or only the last chunk bad (a log copied while Windows wrote to it) | not measured with a real live log; the test builds one | `partial` with the same text and the sentence "The log was probably still in use when it was collected, so this is expected and is not a sign of tampering." |

The bad chunks are cut out of the scratch copy (`evtx.Repack`, in place, the original in the
evidence store is not touched) before Chainsaw runs. The real-engine test is
`TestRealEngineSkipsADamagedPartAndSaysSo` (212 of 244 events remain, against 244 for the undamaged file, and the message is there).
Tests of the check: `TestEveryChunkOfEveryRealSamplePasses`, `TestAFlippedByteIsDetected`,
`TestRecordsSeenCoversWhatTheEngineReports`, `TestCheckAllocatesLittleOnALargeInput`,
`TestRandomDamageNeverBreaksTheCheck` (3,000 random corruptions) and `FuzzCheck`.

The same check at upload time looks only at the first 8 bytes (the magic). That is why a
cut-off log is queued and then fails in plain words, while a text file named `.evtx` is
never queued (event_log is false, no job, no run, no noise).

## Memory and time

Measured in the detect test image with the pinned ruleset (2,210 rules), one file at a time,
peak resident memory from `/proc/<pid>/status` (`VmHWM`), wall time from the shell. The
machine is a Windows 11 laptop with Docker Desktop; numbers are only an order of size.

| Sample | Size | Detection lines | Events | Time | Peak RSS |
|---|---|---|---|---|---|
| a_atexec | 68 KiB | 2 | 1 | 1.6 s | 203 MiB |
| b_wmiexec_sysmon | 68 KiB | 0 | 0 | 1.6 s | 202 MiB |
| c_tchopper_service | 1.07 MiB | 488 | 244 | 1.6 s | 210 MiB |
| g_memssp_sysmon11 | 68 KiB | 1 | 1 | 1.4 s | 201 MiB |
| f_petipotam_10mb | 10.1 MiB | 0 | 0 | 3.1 s | 250 MiB |

So Chainsaw has a baseline of about 200 MiB (the rules), and costs little more for small
files. Chainsaw keeps every detection until the end, so a log with a very large number of
matches can use much more memory; the limits (2 GiB resident, 15 minutes, a kill of the whole
process group) are the guard for that.

### Does the watchdog count the tmpfs copy of the log? (review experiment, 2026-12-13)

No. The worker copies the evidence to a tmpfs (`/scratch`) and Chainsaw reads that file. A
tmpfs file is page cache in shared memory; if Chainsaw mapped it, the pages would show as
`RssShmem` or `RssFile` in its `/proc/<pid>/status`, and the watchdog (which reads `VmRSS`)
would count them. It does not map it: during a 1 GiB run `RssShmem` stayed 0 and `input.evtx`
never appeared in `/proc/<pid>/maps`. Chainsaw reads the file with ordinary reads. So:

* `VmRSS` of Chainsaw (what the 2 GiB limit watches) does not include the scratch copy.
* The scratch copy counts against the container's cgroup (3.5 GiB), together with the engine's
  resident memory and the worker. The sum is checked below.
* The 2 GiB engine limit and the 1.152 GiB scratch (1 GiB of file and 128 MiB of room; a bad part is cut out in place, so the copy never grows) therefore add up to 3.15 GiB, leaving about 384 MiB for the worker and
  the kernel's own use inside the 3.5 GiB. That is enough for the numbers below and has little
  margin. Sizes stay as they are.

Measured in the detect image with its real limits (container memory 3.5 GiB, scratch tmpfs
1,152 MiB `noexec,nosuid,nodev`, 1 GiB log built from the real samples by
`evtxtest/genlarge`; its chunks repeat, so it has the size of a large log and about 246
different events):

| Log | Chunks | Time | Peak `VmRSS` of Chainsaw | Peak of the container | Scratch |
|---|---|---|---|---|---|
| 200 MiB | 3,200 | about 40 s (no CPU limit) | 285 MiB (`RssAnon` 276, `RssFile` 8, `RssShmem` 0) | 501 MiB | 201 MiB |
| 1,073,680,384 bytes | 16,383 | 231 s (no CPU limit) | 331 MiB (`RssAnon` 323, `RssFile` 8, `RssShmem` 0) | 1,439 MiB | 1,024 MiB |
| the same, through the whole stack (api upload, detect service, ledger), CPU limit 4 | 16,383 | **11 min (660 s)** | not read; the container peaked at 1.25 GiB | 1.25 GiB (1 GiB of it is the scratch copy) | 1,024 MiB |

Notes on these numbers:

* Chainsaw reported 24,354 documents and 48,609 detection lines. The repeated chunks repeat
  their record ids, so only about 246 distinct events came out; those 246 events held 48,609
  matches, and the per-event bound (100 matches for one event) left most of them out. The run
  ended `partial`. This showed that the first wording of that message ("left out N lower-severity
  matches at the limit") was wrong for the per-event bound; it has its own message now
  ("N matches were left out because some events matched more than 100 rules; the first 100 matches
  of each such event were kept.") and its own counter (`DroppedPerEvent`). A real log has unique
  record ids, so the case is rare there.
* **The time is the finding.** With all 32 cores of the test machine, a 1 GiB log took 231 s. The
  detect container is limited to 4 CPUs (`FARTEX_DETECT_CPUS`, default 4), and the same log took
  660 s on a machine that other work shared. The time limit is 15 minutes (900 s). A slower machine,
  or a larger share of other work, can push a 1 GiB log over it; the run then ends `failed` with the
  message that names the 15 minutes, and nothing is lost but the analysis. Two ways to keep a margin:
  raise `FARTEX_DETECT_CPUS`, or lower `MaxEvidenceBytes`. Neither was changed here; it is an
  open item.
* Memory is not the limit: the engine used about 330 MiB, far under 2 GiB, and the container used
  1.25 GiB of 3.5 GiB. A log with very many matches uses more (the selector keeps at most 256 MiB).

## Limits that fartex puts around the engine

| Limit | Value | When it is reached |
|---|---|---|
| time per file | 15 minutes | the engine is killed; run `failed` with a plain message that names the 15 minutes |
| memory per engine process | 2 GiB resident (checked every 250 ms from `/proc`) | killed; run `failed`: "The analysis used more memory than the limit of 2 GiB and was stopped." |
| a kill from outside (the kernel's out-of-memory killer) | the container limit, 3.5 GiB | the engine ended by SIGKILL that the watchdog did not send: run `failed`: "The analysis engine was stopped by the system, most likely because it ran out of memory. The file is kept as evidence and was not analysed." Any other signal: "The analysis engine was stopped by the system (signal N) and the analysis did not finish." |
| matched events per file | 50,000 distinct events, kept by priority (below) | run `partial`: "Analysis kept N matches and left out M lower-severity matches at the limit." |
| new entities per run | 20,000 | run `partial`: "Analysis stopped at the limit of 20,000 graph items. Findings were kept." |
| new edges per run | 50,000 | the same, with "50,000" |
| entities per case | 100,000 (those of earlier runs count) | the same, with "100,000" |
| findings per run | 5,000 | run `partial`: "Analysis stopped at the limit of 5,000 findings. Findings were kept." |
| file size | 1 GiB | not copied; run `failed` with a plain message. The stored size is checked against the recorded size before the file is hashed or copied. |
| bytes per output line | 16 MiB | run `failed` |
| bytes kept per event field | 4 KiB; 64 KiB per event | cut |
| matches kept in memory | 256 MiB, at most 100 matches per event | the lowest-priority events are left out first |

The limit counts distinct events (channel and record id), not detection lines, because one
event can match many rules.

### What is kept at the 50,000 limit

The first version stopped reading at the limit and kept the earliest matches. Someone who
could place 50,000 low-severity events at the start of a log could push out a critical match.
Now the engine output is read to the end and a selector keeps the events with the highest
priority. The order is total, so the result does not depend on the order of arrival: severity
first (critical, high, medium, low, info), then channel, then record id. The selector holds a
heap of at most 50,000 events and 256 MiB. The message says how many matches were kept and how
many were left out. When some left-out matches were critical or high (more than 50,000 events of
that class), it adds "K of the left out matches were critical or high." The text "Earlier matches
were kept." no longer exists. When the graph is cut, the hosts of high and critical findings are
kept first (see `docs/plans/M1c-detection-graph.md`).

### Output that is not complete

* stderr of the engine is read to the end. The first 32 KiB and the last 32 KiB are kept, with a
  marker for what was left out. A noisy engine could otherwise push its summary line out of a
  plain tail.
* Exit 0 without the summary line (`[+] N Detections found on M documents`) is `partial`: "The
  analysis engine did not report a result summary, so this analysis may be incomplete." It is
  never `done`.

### Hostile numbers and times

Output is read with `UseNumber`. `event_id` must be 0 to 65,535. The record id is a full unsigned
64-bit number (stored as `numeric(20,0)`; the API also gives `record_id_text`). A negative
number, a fraction, an exponent, `0x10`, a huge number in quotes and a number above 2^64-1 are
refused: the match is counted as skipped and the run is `partial`. An event time outside
1990-01-01 to now plus 2 days is not trusted: `happened_at` is null and the text that the log
claimed is kept (64 bytes at most) as `time_as_claimed`. Newlines are removed from every text that
goes to the service log, so an event cannot forge a log line.

## Licences of the samples

No sample file is committed. The test stage of `build/detect.Dockerfile` downloads each one
by a URL pinned to a commit and checks its SHA-256 before use. The release image does not hold them.

| Source | Licence | Why none is committed |
|---|---|---|
| `mdecrevoisier/EVTX-to-MITRE-Attack` at commit `474856008f037ccd42753f02a631b42690195829` | the repository says CC0-1.0 | its README says part of the logs come from other projects (sbousseaden, OTRF Mordor), so the CC0 claim is not clear for each file |
| `sbousseaden/EVTX-ATTACK-SAMPLES` at commit `4ceed2f4706daf601c212a8f91c113dd85349a2c` | GPL-3.0 | redistribution inside the repository would bring the licence with it |

Samples used by the tests (full hashes are in `build/detect.Dockerfile`, stage `samples`):
`a_atexec` (68 KiB), `b_wmiexec_sysmon`, `c_tchopper_service` (1.07 MiB), `g_memssp_sysmon11`,
`f_petipotam_10mb` (10.1 MiB). The spike also used `d_dll_sysmon` and `h_tunna_sysmon3`.
The tests that need no real log use files that the tests build themselves
(`internal/detect/evtx`).

## Differences from the plan

* The plan said `rule_match` is the default finding `kind`. The M1a rows already exist
  and are manual findings, so the migration defaults to `manual` and the detection writer
  sets `rule_match` on each row it creates.
* The unique key of a finding is run, rule and host (not case, rule, host and evidence).
  A new ruleset makes a new run and new findings; the old ones stay, marked with their versions.
* The 50,000 limit counts events, not detection lines.
* The rule source is the Sigma release zip, not a Chainsaw download (the Chainsaw release has no rules).
* Chainsaw does not stream, so the limit does not save Chainsaw memory.
* Truncated logs are silent in Chainsaw, so fartex has its own structure check.
