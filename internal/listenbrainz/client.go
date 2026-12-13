package listenbrainz

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	baseURL = "https://api.listenbrainz.org/1"

	// pageSize is MAX_ITEMS_PER_GET per the ListenBrainz API docs.
	pageSize = 1000

	// listenMinimumTS is LISTEN_MINIMUM_TS — the API rejects listens before
	// 2002-10-01, so no history can exist earlier than this.
	listenMinimumTS = 1033430400
)

// Client calls the ListenBrainz REST API.
type Client struct {
	username        string
	token           string
	http            *http.Client
	preserveInvalid bool
}

// NewEvidenceClient retains malformed listen records instead of skipping them,
// so analysis can persist the page and explicitly reject its completeness.
// An optional HTTP client supports controlled-response workflow tests.
func NewEvidenceClient(username, token string, httpClient *http.Client) *Client {
	c := NewClient(username, token)
	c.preserveInvalid = true
	if httpClient != nil {
		c.http = httpClient
	}
	return c
}

// NewClient creates a ListenBrainz API client.
// token is optional — listens are public — but authenticated requests get
// relaxed rate limits.
func NewClient(username, token string) *Client {
	// Keep-alives are disabled deliberately. A backfill issues one large page
	// (~1 MB) at a time with rate-limit/backoff pauses in between, so pooled
	// connections routinely go idle long enough for the server to drop them.
	// Go then reuses the dead connection and fails with "unexpected EOF".
	// A fresh connection per page sidesteps this entirely; the extra TCP/TLS
	// handshake is negligible next to the response size and inter-page delays.
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableKeepAlives = true

	return &Client{
		username: username,
		token:    token,
		http: &http.Client{
			Timeout:   60 * time.Second,
			Transport: transport,
		},
	}
}

// --- internal API response shapes ---

type apiListensResponse struct {
	Payload struct {
		Listens []json.RawMessage `json:"listens"`
	} `json:"payload"`
}

type apiListen struct {
	ListenedAt    int64 `json:"listened_at"`
	TrackMetadata struct {
		ArtistName     string `json:"artist_name"`
		TrackName      string `json:"track_name"`
		ReleaseName    string `json:"release_name"`
		AdditionalInfo struct {
			RecordingMBID string  `json:"recording_mbid"`
			DurationMs    float64 `json:"duration_ms"`
			Duration      float64 `json:"duration"` // seconds
		} `json:"additional_info"`
		// mbid_mapping is ListenBrainz's own listen→MusicBrainz resolution,
		// present even when the submitting client sent no MBIDs.
		MBIDMapping struct {
			RecordingMBID string `json:"recording_mbid"`
		} `json:"mbid_mapping"`
	} `json:"track_metadata"`
}

// maxRetries is the number of extra attempts for a page after the first,
// covering both rate-limit (429) responses and transient network failures.
const maxRetries = 3

// GetListens fetches up to one page of listens with listened_at strictly
// before maxTs, newest first. Rate-limit responses (429) are retried after
// the server-indicated delay; transient network failures (timeouts, dropped
// connections) are retried with exponential backoff so a single blip deep in
// a long backfill does not abort the whole run.
func (c *Client) GetListens(ctx context.Context, maxTs int64) ([]Listen, error) {
	for attempt := 0; ; attempt++ {
		listens, retryAfter, err := c.getListensOnce(ctx, maxTs)
		if err == nil {
			return listens, nil
		}
		// Caller-driven cancellation is final; no retry can fix it.
		if ctx.Err() != nil {
			return nil, err
		}
		if attempt >= maxRetries {
			return nil, err
		}

		// Rate-limit responses carry a server-indicated delay; transient
		// network errors get exponential backoff. Anything else is fatal.
		delay := retryAfter
		if delay <= 0 {
			if !isTransient(err) {
				return nil, err
			}
			delay = backoff(attempt)
		}

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
	}
}

// backoff returns the delay before retry attempt n (0-indexed): 1s, 2s, 4s...
// It is a var so tests can shorten it.
var backoff = func(attempt int) time.Duration {
	return time.Duration(1<<attempt) * time.Second
}

// isTransient reports whether err is a network-level failure worth retrying —
// timeouts and dropped/refused connections — as opposed to a definitive
// response the server actually returned. Caller cancellation is handled by
// GetListens before this is consulted.
func isTransient(err error) bool {
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	// http.Client.Do wraps transport failures in *url.Error; those are
	// connection resets, EOFs, refused dials, timeouts, etc. — all retryable.
	var urlErr *url.Error
	return errors.As(err, &urlErr)
}

func (c *Client) getListensOnce(ctx context.Context, maxTs int64) ([]Listen, time.Duration, error) {
	u := fmt.Sprintf("%s/user/%s/listens?count=%d&max_ts=%d",
		baseURL, url.PathEscape(c.username), pageSize, maxTs)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("building request: %w", err)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Token "+c.token)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("listenbrainz request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, resetDelay(resp.Header), fmt.Errorf("listenbrainz: rate limited")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, 0, apiError(resp)
	}

	var result apiListensResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, 0, fmt.Errorf("decoding response: %w", err)
	}

	// Politeness: if this request exhausted the rate-limit window, wait for
	// the window to reset before letting the caller issue the next one.
	if resp.Header.Get("X-RateLimit-Remaining") == "0" {
		delay := resetDelay(resp.Header)
		if delay > 0 {
			select {
			case <-ctx.Done():
				return nil, 0, ctx.Err()
			case <-time.After(delay):
			}
		}
	}

	var listens []Listen
	for _, raw := range result.Payload.Listens {
		var l apiListen
		if err := json.Unmarshal(raw, &l); err != nil {
			if c.preserveInvalid {
				listens = append(listens, Listen{Raw: raw})
				continue
			}
			return nil, 0, fmt.Errorf("decoding listen: %w", err)
		}
		if l.ListenedAt <= 0 || l.TrackMetadata.TrackName == "" {
			if c.preserveInvalid {
				listens = append(listens, Listen{Raw: raw})
			}
			continue
		}
		mbid := l.TrackMetadata.AdditionalInfo.RecordingMBID
		if mbid == "" {
			mbid = l.TrackMetadata.MBIDMapping.RecordingMBID
		}
		durationMs := int(l.TrackMetadata.AdditionalInfo.DurationMs)
		if durationMs == 0 && l.TrackMetadata.AdditionalInfo.Duration > 0 {
			durationMs = int(l.TrackMetadata.AdditionalInfo.Duration * 1000)
		}
		listens = append(listens, Listen{
			Artist:        l.TrackMetadata.ArtistName,
			Album:         l.TrackMetadata.ReleaseName,
			Track:         l.TrackMetadata.TrackName,
			Timestamp:     time.Unix(l.ListenedAt, 0).UTC(),
			RecordingMBID: strings.ToLower(mbid),
			DurationMs:    durationMs,
			Raw:           raw,
		})
	}
	return listens, 0, nil
}

// resetDelay reads the X-RateLimit-Reset-In header (seconds), capped at 60s.
func resetDelay(h http.Header) time.Duration {
	secs, err := strconv.Atoi(h.Get("X-RateLimit-Reset-In"))
	if err != nil || secs <= 0 {
		return 2 * time.Second
	}
	if secs > 60 {
		secs = 60
	}
	return time.Duration(secs) * time.Second
}

// apiError extracts the error message from a non-200 ListenBrainz response.
func apiError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var apiErr struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &apiErr) == nil && apiErr.Error != "" {
		return fmt.Errorf("listenbrainz: HTTP %d: %s", resp.StatusCode, apiErr.Error)
	}
	return fmt.Errorf("listenbrainz: HTTP %d", resp.StatusCode)
}
