# Listen deduplication: read-only calibration

## Scope

This is the spec's first milestone, **not deletion implementation**. The new
`cmd/lb-dedupe` command cannot approve plans or submit deletion requests. Navidrome
sync never invokes it. Recommendations are always empty; survivor choices remain
unresolved until evidence supports calibrated rules.

```sh
go run ./cmd/lb-dedupe
go run ./cmd/lb-dedupe --samples 8 --window 120 --max-pages 4
go run ./cmd/lb-dedupe --start 2021-01-06T23:00:00Z --end 2021-01-06T23:25:00Z
```

Uses existing `.env` configuration: `LISTENBRAINZ_USERNAME`, optional token, and
`LISTENBRAINZ_OUTPUT_DIR`. No Navidrome DB required. Default output is a new
timestamped JSON file under `<output dir>/dedupe/`. `--output` selects another
path whose parent must exist. Existing files are never overwritten.
Treat evidence as private listening history; default output is already gitignored.

## What the JSON means

- Version 1, `stage: calibration-only`; requested account, settings, acquisition
  times, sample selection reasons, cursor coverage and limitations are explicit.
  The account is the requested public-history account, not verified token ownership.
- Full fetched records (including unknown fields, MSIDs, client/source claims and
  mappings) are retained in `fetched_pages`. `records` contains in-range evidence;
  group indices refer to this chronologically sorted array.
- `recommended_deletions` is empty. `review_only` is identity/proximity evidence,
  **not confirmed duplicates**. `blocked` includes incomplete acquisitions,
  conflicting recording IDs, groups of three or more, missing MSIDs, shared deletion
  identities, and groups near sample edges that may hide additional plays.
- All original page records are retained, even outside the selected range.
  Page overlap merges canonical full-record equality, never just timestamp/title;
  identical records retain the maximum multiplicity observed in any page.
- The next request includes the oldest second again. Coverage requires crossing
  the sample start (or an initially empty response). Stalled same-second pagination,
  budget exhaustion, invalid ordering, or missing full evidence cannot prove
  completeness. `complete` is cursor coverage, not a transactional snapshot.
- Source/client labels are claims. Same recording identity does not establish the
  same playback. Matching trims outer whitespace and ignores case only; it does
  not strip version qualifiers or use Navidrome fuzzy scoring. Fuzzy discovery is
  deferred; differently spelled names can still match a shared recording MBID.
- No monthly caches are rewritten by analysis: a small partial sample is not a
  month refresh. Future normal fetches preserve full records in an optional `raw`
  field alongside the existing sync-compatible fields. Legacy cache files remain
  readable and are used only for discovery. Calibration retains malformed records
  as raw evidence and marks coverage incomplete, without changing normal sync's
  existing skip behavior for records missing timestamp/title.
- A handled retrieval error saves incomplete evidence and returns failure.
  A hard kill while fetching/writing can leave a reserved incomplete output file;
  run again with a new filename. This is not a destructive-operation journal.

Default discovery scans existing months read-only, grouping conservative
artist/title candidates across month boundaries. It prioritizes conflicts,
multi-record groups, month boundaries, short tracks and gap bands, then samples
across time. Selection is deterministic but purposive, **not a statistically
representative estimate of history-wide duplicates**. Metadata is freshly fetched
for all decisions. Use explicit ranges to investigate missed categories.

## Initial live evidence — 2026-12-13

Local evidence:
`listenbrainz/dedupe/calibration-20261213T080945.327271400Z.json`.
Eight ranges selected from the existing cache produced **114 in-range records**,
11 review-only groups, four blocked groups, and **zero deletion recommendations**.
All eight ranges crossed their lower retrieval boundary. They span examples from
2015 through 2023, not the entire history. The complete raw evidence stays local;
the following examples explain calibration implications.

### Strong overlap hypothesis: timestamp semantics, not a universal offset

On 2021-01-06 (UTC), neighboring Yacht Rock 2 records show:

| Track | Last.fm-labelled timestamp | Spotify-labelled timestamp | Gap | Spotify duration |
| --- | --- | --- | --- | --- |
| Ocean Prime | 23:09:02 | 23:10:43 | 101 s | 99.906 s |
| Harry O. | 23:10:42 | 23:12:22 | 100 s | 99.080 s |
| Sand Castles | 23:12:21 | 23:15:11 | 170 s | 168.906 s |
| Eastside | 23:15:10 | 23:17:58 | 168 s | 167.160 s |

The shared recording mappings, different importer claims, ordered neighboring
tracks and gaps near played durations are convincing evidence **consistent with**
two timestamp conventions for one playback. They are not independently verified
provenance or proof. The last two pairs exceed the initial 120-second window:
that window can miss plausible overlap. A constant nine- or thirty-second shift
does not explain these examples. Duration-aware neighboring alignment deserves
investigation before any recommendation rule.

For Ocean Prime and Harry O., the Spotify-labelled record has richer duration,
played-time and service identifiers. It is a **metadata-preservation preference
only**, not an approved survivor: if one timestamp is playback start and the other
end, retaining the richer record may change the event's chronology. Compare the
start/end semantics against adjacent tracks before choosing either.

### Counterexamples and ambiguities

- **Giratina, 2015-10-19 06:46:54 / 06:48:02 UTC:** both records claim Spotify and
  the archive importer. Gap 68 s; played times 58.005 and 61.248 s, despite the same
  280.615 s track duration. Separate partial plays/restarts are plausible. Do not
  treat same identity plus proximity as import overlap. Preserve both.
- **Logic — Under Pressure, 2021-03-16 08:36:29 / 08:36:38 UTC:** only nine seconds
  apart but conflicting recording MBIDs, distinct MSIDs, and base versus deluxe
  album metadata. Block; determine recording identity before considering overlap.
- **Tropical Storm Lenny, 2021-01-06:** Spotify-labelled records at 23:07:36 and
  23:09:03 with a Last.fm-labelled record at 23:08:06. Played durations 32.960 and
  57.312 s complicate a simple pair interpretation. Block all three, no survivor.
- **Amaarae — TRUST FUND BABY, 2021-05-27:** three records at 06:20:52, 06:20:59,
  06:22:32, two Last.fm-labelled and one Spotify-labelled. Preserve the entire
  ambiguous group. Do not transitively collapse its 7 s and 93 s gaps.
- **Little Simz — No More Wonderland, 2021-07-21:** Last.fm-labelled times
  11:22:01, 11:22:10, 11:25:48 and Spotify-labelled 11:25:39. The two local 9 s
  pairs look simple inside 120 s, but the 217.656 s duration connects their
  interpretation across a longer timespan. Same-source duplication and start/end
  timestamp differences may coexist. Do not select survivors from local pairs.
- **Megadeth — We'll Be Back, 2022-08-05:** Last.fm-labelled 09:41:58, Spotify
  09:42:37 (38.730 s played), then Spotify 09:46:23 (226.116 s played). The local
  39 s candidate is insufficient to distinguish overlap from segmented playback.

The sample does not establish ground-truth legitimate repeats, live/remix
equivalence, source reliability, or a safe survivor tie-break. Deterministic tests
cover preservation boundaries; additional labelled evidence is still required.

## Before the next milestone

1. Investigate start/end timestamp semantics using wider neighboring sequences and
   played time, including records beyond the initial window.
2. Obtain user-labelled duplicate and legitimate-play examples; do not turn these
   eight purposive samples into accuracy claims.
3. Establish how source ambiguity, submitted versus mapped IDs, partial plays and
   same-source duplicate imports affect classification and survivor selection.
4. Only then design fixed approval binding, account validation, durable submission
   journaling, asynchronous absence verification and cache snapshots/stale state.
   Pending cleanup must have defined, tested sync behavior before deletion ships.

API contract consulted: [core listens API](https://listenbrainz.readthedocs.io/en/latest/users/api/core.html)
and [listen JSON](https://listenbrainz.readthedocs.io/en/latest/users/json.html).
No deletion endpoint was called. Full-history acquisition, fuzzy discovery,
approval/execution, cache invalidation and restoration remain deferred.
