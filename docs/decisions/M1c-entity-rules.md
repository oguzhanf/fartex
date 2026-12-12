# M1c: how events become entities and edges

Code: `internal/detect/normalize` (`normalize.go`, `extract.go`). Tests:
`internal/detect/normalize/normalize_test.go`. The ledger stores what this package
produces and checks nothing about meaning; this file is the one place that says what
"the same" means.

Everything an event says is data. It is stored as text, bounded, and never used to
build a path, a command or a query. Control characters never reach a key or a display raw.

## The rule in one line

Two forms are one entity only when they are provably the same. A guess makes a second
entity, and the entity says that it is a guess (`attrs`).

## Kinds and keys

An entity is unique per case, kind and key (`UNIQUE (case_id, kind, key)`).

| Kind | Key | Display | Notes |
|---|---|---|---|
| host | the lower-case first label of the name (`HOST1.corp.example` and `host1` give `host1`); an IP address (canonical text) if the name is an address | the first form seen (full name) | A leading `\` and a trailing `.` are removed. |
| account | `domain\name`, lower case, when the domain is known | `DOMAIN\name` as first seen | `domain_unknown`: false when a domain was given. |
| account, no domain | the lower-case bare name | the bare name | attribute `domain_unknown: true`. Never merged with a domain account. |
| account, UPN | `name@domain`, lower case | as seen | attribute `form: "upn"`. Its own entity: a DNS domain name does not prove which NetBIOS name the domain has. |
| process | host key, `\x1f`, lower-case image path | the path | One process entity per host and image path, not per process id. |
| file | host key, `\x1f`, lower-case path | the path | Same. |
| address | the canonical IP text (IPv4-mapped IPv6 becomes IPv4; `0.0.0.0` and `::` create nothing) | the same | |

Attributes on accounts: `builtin: true` for `NT AUTHORITY`, `NT SERVICE`, `Window Manager`,
`Font Driver Host`, `IIS APPPOOL`, `NT VIRTUAL MACHINE`, `BUILTIN`, and for the names
`SYSTEM`, `LOCAL SERVICE`, `NETWORK SERVICE`, `ANONYMOUS LOGON`; `machine: true` when the name ends with `$`.

The values `""`, `-`, `--`, `(null)`, `null` and `n/a` (any case) mean "nothing here".
They create no entity. Windows writes `-` for a missing domain or account in many events.

## The same account in different forms

| Seen | Result |
|---|---|
| `CORP\alice` and `corp\ALICE` | one account, key `corp\alice` |
| `CORP\alice` and `alice` (no domain) | two accounts: the second has `domain_unknown`. A bare name does not say its domain. |
| `CORP\alice` and `alice@corp.example` | two accounts. The UPN is a different form, and nothing in the event proves they are the same person. |
| `alice` in `SubjectUserName` with `SubjectDomainName` `CORP` | one account `corp\alice` (the extractor passes the domain with the name) |
| `-` or empty | nothing |

## The same host in different forms

| Seen | Result |
|---|---|
| `HOST1`, `host1`, `HOST1.corp.example` | one host, key `host1` |
| `10.0.0.5` and `10.0.0.5` in IPv6-mapped form | one host (when a name is an address), key `10.0.0.5` |
| `host1.corp.example` and `host1.other.example` | **one host**: the key is the first label only. |
| `10.1.1`, `192.168.5` (digits and dots, not a valid address) | **not split** at the first dot. The key is the whole name in lower case and the entity has the attribute `form: "dotted_numeric"`. Taking `10` as the first label would merge `10.1.1` with `10.2.2` and with the address `10.0.0.5`. (review) |

The last row is a known risk, written down on purpose: two computers in different DNS
domains with the same first label are merged. Windows event logs mostly carry the short
(NetBIOS) name, so using the full name would split one computer into two far more often
than the first-label rule merges two computers into one. The display keeps the first form
seen. An analyst can check the evidence of every node. Open item: if cases with several
domains appear, add the DNS domain as an attribute and split on it.

## Bounds

| Bound | Value |
|---|---|
| key | 512 bytes. A longer key becomes its first 492 bytes, `#`, and 16 hex characters of the SHA-256 of the whole key. |
| display | 512 bytes, cut at a character boundary |
| event field | 4 KiB each, 64 KiB per event (`MaxFieldBytes`, `MaxFieldsBytes`) |
| control characters (below U+0020, U+007F, U+0080 to U+009F) | written as `\uXXXX` in keys and displays |
| bidirectional controls (U+200E, U+200F, U+202A to U+202E, U+2066 to U+2069, U+061C) and zero-width characters | written as `\uXXXX` in displays; so a name cannot flip the order of the text around it |
| invalid UTF-8 | replaced with U+FFFD; NUL removed |

Two names that differ only in a hidden character stay two entities, because the
character is written out in the key.

## Events that make entities and edges

Only events that the rules matched are read. Other events of the log make nothing: the
graph shows what the matches touched, not the whole log. Every event is read at most once
per evidence item (`graph_events`), even when it matches under two rules or in a later run.

| Event | Entities | Edges (source to target) |
|---|---|---|
| Security 4624 logon | the account (from TargetDomainName and TargetUserName), the source address (IpAddress, if it is a real address) | account `logged_on_to` host; address `connected_from` host |
| Security 4625 failed logon | the account that was tried, the source address | none: a failed logon logged nobody on, so it has no edge; the entities are linked to the finding only |
| Security 4688 process creation | process (NewProcessName), parent (ParentProcessName), account (the Target account, or the Subject account when the target is empty) | process `ran_on` host; parent `started` process; process `ran_as` account |
| Sysmon 1 process create | process (Image), parent (ParentImage), account (User) | same as 4688 |
| Sysmon 3 network connection | process, destination address, account (User) | process `connected_to` address when Initiated is true; address `connected_from` process when it is false; process `ran_as` account |
| Sysmon 11 file create | process, file (TargetFilename) | process `ran_on` host; process `wrote` file |
| System 7045 service installed | the program of ImagePath (read for display only, never run), the account | none: the event says a service was installed, not that it ran; the entities are linked to the finding |
| Security 4698 scheduled task | the account (Subject) | none; the task name is a field |
| PowerShell 4104 | none beyond the host | none; the script text is a field |

The host is the computer that wrote the event (`System/Computer`). Every event with a computer name
gives the host entity, and a finding is made per run, rule and host.

### How sure an edge is (review)

Every edge has a `certainty`:

* `observed`: the event itself says it. A logon (`logged_on_to`), a source address of a logon or a connection (`connected_from` from an address to a host) are observed.
* `inferred`: **an edge is inferred when either end is a process or a file entity.** The path or image name in an event says what ran or what was written, but a path is text: two machines can have the same path, and a name in an event is not proof of the process on the host. So `started`, `ran_on`, `ran_as`, `wrote` and `connected_to` are `inferred`. `logged_on_to` and an address-to-host `connected_from` stay `observed`.
* When the same edge is seen again, `observed` replaces `inferred`; it never goes the other way.

The rule is applied in one place (`builder.edge` in `extract.go`), and the ledger stores what it is given (`EdgeInput.Certainty`).

### Display of an entity (review)

The display of an entity is the first form that was seen and it is never replaced by a later one, so a later event cannot rename an entity that an analyst already looked at. It is bounded (512 bytes) and escaped as above.

### Host name and the endpoint that sent the log (review)

A log that was collected from an endpoint has a source endpoint (`detection_runs.source_endpoint`, the host name of the earliest collection file for the evidence). When the computer name inside an event is another host than that endpoint, the finding gets `host_mismatch`. The finding keeps the host that the event names; the flag only says "this event claims another computer". A forwarded log, a renamed computer or an attacker who writes a false name all give the flag, and the flag does not tell which. An uploaded log has no source endpoint and never gets the flag.

An edge is unique per case, source, target and kind. A repeat raises the count and the
last-seen time. At most 10 source events are kept per edge (`edge_sources`), each with
evidence id, channel and record id, so the analyst can open the exact event; the count keeps counting.

## Limits in the ledger

| What | Limit |
|---|---|
| occurrences kept per finding | 200 (`MaxOccurrencesPerFinding`); the finding's count keeps counting |
| entities linked to one finding | 200 |
| source events per edge | 10 |
| rule references per finding | 10 (the API returns only `http` and `https` links) |
| new entities per run | 20,000 (`MaxNewEntitiesPerRun`) |
| new edges per run | 50,000 (`MaxNewEdgesPerRun`) |
| entities per case | 100,000 (`MaxEntitiesPerCase`), counting earlier runs |
| findings per run | 5,000 (`MaxFindingsPerRun`) |

A rule that matches 100,000 times on one host gives one finding with a count of 100,000,
200 kept occurrences, and the entities and edges of its events. It does not give 100,000 findings.

At a graph limit the run does not stop reading: the findings and occurrences keep being
written, no new entity or edge is made, and the run ends `partial` ("Analysis stopped at the
limit of N graph items. Findings were kept."). At the finding limit, matches that would make a
new finding are left out and matches of existing findings still count; the run ends `partial`
too. The counters of a run are `detection_runs.new_entities`, `new_edges` and `finding_count`.
