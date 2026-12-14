package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/datahearth/streamline/extensions/sdk"
)

func init() {
	registerSchema(
		// answer is TheIntroDB's body for the file's title, '' when it had none.
		`CREATE TABLE IF NOT EXISTS theintrodb(
			media_id INTEGER PRIMARY KEY,
			fetched_at INTEGER NOT NULL,
			answer TEXT NOT NULL
		)`,
	)
}

const (
	theIntroDBKey    = "markers.theintrodb"
	theIntroDBURLKey = "markers.theintrodb_url"
	// A title TheIntroDB had no times for is asked about again after this:
	// its users add them over time.
	theIntroDBRetry = 30 * 24 * time.Hour
)

// theIntroDBLast paces the calls like the backdrop providers': TheIntroDB
// answers 30 a window, and a first scan holds hundreds of films.
var theIntroDBLast time.Time

// theIntroDBBudget bounds the time one call into the extension spends asking
// TheIntroDB: the host ends a call at 30 s, and a page cut short there is
// compared again from its start.
const theIntroDBBudget = 5 * time.Second

// introDBAsker asks TheIntroDB for one call into the extension.
type introDBAsker struct {
	until time.Time
	// down is set by the first failure: the rest of the call goes without.
	down bool
}

func newIntroDBAsker() *introDBAsker {
	return &introDBAsker{until: now().Add(theIntroDBBudget)}
}

// candidates is where TheIntroDB places a file's credits, when the admin
// turned it on. Its times are what its users timed, so they are hints for the
// credits job, never markers of their own. The bool is false when the answer
// is not known yet and this call has no time left to ask: the job waits for
// the next comparison rather than run without. When TheIntroDB cannot be
// asked, the job runs without.
func (a *introDBAsker) candidates(path string) ([]creditsCandidate, bool) {
	if on, _ := setting[bool](theIntroDBKey); !on {
		return nil, true
	}
	res, err := query(
		`SELECT f.id, ifnull(m.tmdb_id, 0), ifnull(sr.tvdb_id, 0),
			ifnull(se.number, 0), ifnull(e.number, 0),
			ifnull(json_extract(an.json, '$.duration'), 0), t.fetched_at, t.answer
		FROM streamline_video_files f
		LEFT JOIN streamline_movies m ON m.id = f.movie_id
		LEFT JOIN streamline_episodes e ON e.id = f.episode_id
		LEFT JOIN streamline_seasons se ON se.id = e.season_id
		LEFT JOIN streamline_series sr ON sr.id = se.series_id
		LEFT JOIN analysis an ON an.path = f.path
		LEFT JOIN theintrodb t ON t.media_id = f.id
		WHERE f.path = ? AND f.missing = 0`, path)
	if err != nil || len(res.Rows) == 0 {
		return nil, true
	}
	r := row(res.Rows[0])
	answer := r.str(7)
	stale := r[6] == nil ||
		answer == "" && now().Sub(time.Unix(r.int(6), 0)) > theIntroDBRetry
	if stale && !a.down {
		if !now().Before(a.until) {
			return nil, false
		}
		q := url.Values{}
		switch {
		case r.int(1) != 0:
			q.Set("tmdb_id", strconv.FormatInt(r.int(1), 10))
		case r.int(2) != 0:
			q.Set("tvdb_id", strconv.FormatInt(r.int(2), 10))
			q.Set("season", strconv.FormatInt(r.int(3), 10))
			q.Set("episode", strconv.FormatInt(r.int(4), 10))
		default:
			return nil, true
		}
		answer, err = fetchTheIntroDB(q)
		if err != nil {
			a.down = true
			sdk.Log("warn", "asking TheIntroDB failed", "error", err.Error())
			return nil, true
		}
		if err := exec(
			`INSERT INTO theintrodb(media_id, fetched_at, answer) VALUES(?, ?, ?)
			ON CONFLICT(media_id) DO UPDATE
			SET fetched_at = excluded.fetched_at, answer = excluded.answer`,
			r.int(0), now().Unix(), answer,
		); err != nil {
			logFailure("keeping TheIntroDB's answer", err)
		}
	}
	duration, _ := r[5].(float64)
	return parseTheIntroDB(answer, duration), true
}

func theIntroDBURL() string {
	return providerURL(theIntroDBURLKey, "https://api.theintrodb.org")
}

// fetchTheIntroDB is TheIntroDB's answer for a title, "" when it has none.
func fetchTheIntroDB(q url.Values) (string, error) {
	if wait := providerInterval - now().Sub(theIntroDBLast); wait > 0 {
		time.Sleep(wait)
	}
	theIntroDBLast = now()
	res, err := sdk.Fetch(sdk.FetchRequest{
		Method: http.MethodGet,
		URL:    theIntroDBURL() + "/v4/media?" + q.Encode(),
	})
	switch {
	case err != nil:
		return "", err
	case res.Error != "":
		return "", errors.New(res.Error)
	case res.Status == http.StatusNotFound:
		return "", nil
	case res.Status != http.StatusOK:
		return "", errors.New("TheIntroDB answered " + strconv.Itoa(res.Status))
	}
	return string(res.Body), nil
}

// parseTheIntroDB reads the credits out of an answer. An end of null is the
// end of the file, so such credits are kept only when its duration is known.
func parseTheIntroDB(answer string, duration float64) []creditsCandidate {
	if answer == "" {
		return nil
	}
	var a struct {
		Credits []struct {
			Start *float64 `json:"start_ms"`
			End   *float64 `json:"end_ms"`
		} `json:"credits"`
	}
	if json.Unmarshal([]byte(answer), &a) != nil {
		return nil
	}
	var out []creditsCandidate
	for _, c := range a.Credits {
		if c.Start == nil {
			continue
		}
		end := duration
		if c.End != nil {
			end = *c.End / 1000
		}
		if start := *c.Start / 1000; end > start {
			out = append(out, creditsCandidate{[2]float64{start, end}, "theintrodb"})
		}
	}
	return out
}
