# listenbrainz-to-navidrome-plays-sync (lb2nd)

A TUI tool to sync your [ListenBrainz](https://listenbrainz.org) listening
history into a [Navidrome](https://www.navidrome.org) database — play counts and
last-played dates for tracks, albums, and artists.

![](./docs/example.gif)

## How it works

The tool runs in two stages:

1. **ListenBrainz – Fetch Listening Data** — pages backwards through your full listen history and caches it month-by-month under `./listenbrainz/listens/`.
   - Cached months are skipped on re-runs; the current month — and any month whose cache was written before that month had ended — is always re-fetched.
   - Requires `LISTENBRAINZ_USERNAME`; `LISTENBRAINZ_TOKEN` is optional but gives relaxed rate limits.

2. **Navidrome – Sync ListenBrainz Plays** — aggregates the cached listens into
   per-track play counts and last-played dates, matches them against
   `navidrome.db`, and writes them to the `annotation` table:

   - Tracks with a MusicBrainz recording ID are matched exactly against `media_file.mbz_recording_id`; the rest fall back to a fuzzy matcher (FTS5 + Jaro-Winkler + duration tiebreaker).
   - Low-confidence and unmatched tracks are skipped and written to `./listenbrainz/unmatched-sync.json`. Press `R` on the confirm screen to review them interactively — accept a suggested candidate or search the library manually — before applying. To revisit them later without re-syncing everything, run `--sync-review-listens-only`, which walks the same review and writes only the tracks you resolve.
   - ListenBrainz is the source of truth for `play_count`: it's set to the synced value (never summed), overwriting Navidrome's existing count even if that count is higher. `play_date` is raised to the latest listen, so a more recent local scrobble date is kept. Re-runs are idempotent.
   - Track plays roll up to album and artist annotations too (mirroring Navidrome's own scrobble handling), so last-played dates and play counts show up in the "Recently Played" albums view and artist listings.
   - A `VACUUM INTO` backup of the DB is created before anything is written, and you confirm the plan in the TUI first.

> **Stop Navidrome before syncing** — the DB is written directly.
> `NAVIDROME_USERNAME` selects which user to write annotations for (optional when the DB has exactly one user).
>
> - `sudo systemctl stop podman-navidrome.service`
> - `sudo systemctl start podman-navidrome.service`

## Setup

Copy `.env.example` to `.env` and fill in your values:

```env
NAVIDROME_DB=/path/to/navidrome.db
# Optional if the DB has exactly one user
NAVIDROME_USERNAME=

LISTENBRAINZ_USERNAME=your_username
# Optional — relaxed rate limits (from listenbrainz.org/settings)
LISTENBRAINZ_TOKEN=
LISTENBRAINZ_OUTPUT_DIR=./listenbrainz

# Optional — path to the match overrides file
# (defaults to <LISTENBRAINZ_OUTPUT_DIR>/overrides.json)
MATCH_OVERRIDES=
```

## Build

```sh
go build -o lb2nd.exe ./cmd/lb2nd        # or: go install ./cmd/lb2nd
```

## Run

Run interactively with a menu:

```sh
go run ./cmd/lb2nd
```

Run stages directly:

```sh
lb2nd --listenbrainz-only         # fetch listens → JSON cache
lb2nd --sync-listens-only         # sync plays → navidrome.db
lb2nd --sync-review-listens-only  # review unmatched listens, sync only the picks
```

Other flags:

```sh
--db /path/to/navidrome.db   # override NAVIDROME_DB
--min-listens 10             # skip unmatched tracks with fewer listens during review (default 10)
--debug                      # write debug logs to ./debug.log
```

## Read-only ListenBrainz duplicate investigation

Run `go run ./cmd/lb-dedupe` separately to discover small cache-based samples,
fetch full fresh metadata and save a new calibration JSON plan. It never deletes
listens, changes monthly caches, or runs as part of Navidrome sync.
All candidates remain review-only or blocked; deletion recommendations are empty.
See [calibration usage and initial findings](docs/dedupe-calibration.md) for flags,
evidence, safety limitations and the deferred destructive milestone.

## Track matching

Tracks are matched against `navidrome.db` using:

1. Exact MusicBrainz recording ID match against `media_file.mbz_recording_id`
2. SQLite FTS5 full-text search (if available)
3. Normalized string comparison + Jaro-Winkler similarity with a duration
   tiebreaker (±3s) as fallback

Tracks that cannot be confidently matched are flagged for interactive review
and reported in `./listenbrainz/unmatched-sync.json`.

## Match overrides

Sometimes the fuzzy matcher picks the wrong copy of a song — e.g. a clean or instrumental listen lands on the explicit version. Because those matches clear the auto-match threshold, they never reach interactive review, so you correct them with a hand-authored overrides file.

Create `./listenbrainz/overrides.json` (or point elsewhere with `--overrides` or the `MATCH_OVERRIDES` env var). It's a JSON array of entries, each with a `match` clause (which listen it applies to) and a `target` (where to pin it). Overrides take precedence over the cache, MBID, and fuzzy matching. See [overrides.example.json](overrides.example.json) for a full set of examples.

**Selecting the listen** (`match`) — either a MusicBrainz recording MBID, or `artist` + `track` (with optional `album` to disambiguate). String comparison uses the same normalization as the matcher, so casing/punctuation don't matter.
An MBID match applies to the listen whether or not it also aggregated without an MBID.

**Pinning the target** (`target`) — exactly one of:

| Target                     | Meaning                                                                            |
| -------------------------- | ---------------------------------------------------------------------------------- |
| `"media_file_id": "…"`     | Pin to an exact Navidrome file. Always unambiguous.                                |
| `"mbid": "…"`              | Pin to the file with this `mbz_recording_id`.                                      |
| `"artist"/"track"/"album"` | Pin by metadata; must resolve to exactly one file (add `album` if it's ambiguous). |
| `"skip": true`             | Block the track from matching — nothing is written for it.                         |

```jsonc
[
  {
    "match": { "artist": "Artist", "track": "Song (Instrumental)" },
    "target": { "media_file_id": "abc123…" },
  },

  {
    "match": { "artist": "Artist", "track": "Song (Clean)" },
    "target": { "mbid": "…recording-mbid…" },
  },

  {
    "match": { "artist": "Artist", "track": "Wrong Auto-Match" },
    "target": { "skip": true },
  },
]
```

To find a file's `media_file_id` (needed for the exact-file target), search the
library:

```sh
lb2nd --find "song title"
```

Overrides are validated against the library when the sync loads: any entry whose target can't be resolved (unknown ID, ambiguous metadata, etc.) is **ignored and listed on the confirm screen** rather than silently applied, so typos surface. A malformed overrides file aborts the run. Applied overrides are counted as "overridden" in the confirm summary and are never written into the automatic `match-cache.json`, so editing the file always takes effect on the next run.

## Idempotency

Both stages are safe to re-run:

- Fetch skips months already cached (except the current/partial month).
- Sync sets `play_count` to the synced value and raises `play_date` to the latest listen; resolved matches are cached in `./listenbrainz/match-cache.json` so future runs skip re-matching them.
