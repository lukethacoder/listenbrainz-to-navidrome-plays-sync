package listenbrainz

import (
	"context"
	"fmt"
	"time"
)

// ListenSource yields pages of listens older than a timestamp, newest first.
// Implemented by *Client; abstracted for testing.
type ListenSource interface {
	GetListens(ctx context.Context, maxTs int64) ([]Listen, error)
}

// Fetch retrieves the full listen history and caches it on disk month-by-month.
//
// ListenBrainz has no registration-date endpoint, so instead of iterating
// months forward (as the Last.fm fetcher does) this pages backwards from now
// using max_ts, bucketing listens into months as they stream past. When the
// cursor crosses into an already-cached month, that month's time range is
// jumped over without fetching (idempotent). The current calendar month is
// always re-fetched because it is still accumulating plays, as is any past
// month whose cache was written before that month had ended.
//
// Progress events are sent on progressCh as each page and month completes.
// Fetch does NOT close progressCh; the caller is responsible for that.
func Fetch(ctx context.Context, client ListenSource, store *Store, progressCh chan<- FetchProgress) error {
	now := time.Now().UTC()
	currentMonth := now.Format("2006-01")

	cursor := now.Unix() + 1 // max_ts is exclusive
	var bucket []Listen
	bucketMonth := ""
	page := 0

	// flush saves the accumulating month bucket and resets it.
	flush := func() error {
		if bucketMonth == "" {
			return nil
		}
		if err := store.SaveMonth(bucketMonth, bucket); err != nil {
			return fmt.Errorf("saving %s: %w", bucketMonth, err)
		}
		progressCh <- FetchProgress{Month: bucketMonth, Page: page, Listens: len(bucket), MonthDone: true}
		bucket, bucketMonth, page = nil, "", 0
		return nil
	}

	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		// Between months, jump backwards over cached months without fetching.
		if bucketMonth == "" {
			for cursor > listenMinimumTS {
				m := monthOfUnix(cursor - 1)
				if m == currentMonth || !store.HasCompleteMonth(m) {
					break
				}
				progressCh <- FetchProgress{Month: m, Skipped: true}
				cursor = monthStartUnix(m)
			}
			if cursor <= listenMinimumTS {
				return nil
			}
		}

		listens, err := client.GetListens(ctx, cursor)
		if err != nil {
			return fmt.Errorf("fetching listens before %s: %w",
				time.Unix(cursor, 0).UTC().Format("2006-01-02"), err)
		}
		if len(listens) == 0 {
			// Reached the start of the user's history.
			return flush()
		}

		// Bucket this page (newest first) into months, flushing at boundaries.
		jumped := false
		for _, l := range listens {
			m := l.Timestamp.UTC().Format("2006-01")
			if m != bucketMonth {
				if err := flush(); err != nil {
					return err
				}
				if m != currentMonth && store.HasCompleteMonth(m) {
					// Entered a cached month mid-page: discard the rest of the
					// page (it's all older) and jump past the cached month.
					progressCh <- FetchProgress{Month: m, Skipped: true}
					cursor = monthStartUnix(m)
					jumped = true
					break
				}
				bucketMonth = m
			}
			bucket = append(bucket, l)
		}
		if jumped {
			continue
		}

		page++
		progressCh <- FetchProgress{Month: bucketMonth, Page: page, Listens: len(bucket)}

		// Advance the cursor past this page. max_ts is exclusive, so listens
		// sharing the boundary second that fell outside this page are lost —
		// acceptable at 1000 listens per page.
		oldest := listens[len(listens)-1].Timestamp.Unix()
		if oldest >= cursor {
			oldest = cursor - 1 // safety: always make progress
		}
		cursor = oldest
	}
}

// monthOfUnix returns the "YYYY-MM" month containing the given UNIX timestamp.
func monthOfUnix(ts int64) string {
	return time.Unix(ts, 0).UTC().Format("2006-01")
}

// monthStartUnix returns the UNIX timestamp of the first second of month "YYYY-MM".
func monthStartUnix(month string) int64 {
	t, _ := time.Parse("2006-01", month)
	return t.Unix()
}
