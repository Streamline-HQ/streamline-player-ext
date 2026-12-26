package main

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/datahearth/streamline/extensions/sdk"
	"github.com/streamline-hq/streamline-player-ext/scan"
)

func init() {
	registerSchema(
		`CREATE TABLE IF NOT EXISTS seen(
			video_file_id INTEGER PRIMARY KEY,
			path TEXT NOT NULL,
			size INTEGER NOT NULL,
			mtime_ns TEXT NOT NULL,
			movie_id INTEGER,
			episode_id INTEGER,
			seen_at INTEGER NOT NULL,
			gone_at INTEGER
		)`,
		`CREATE INDEX IF NOT EXISTS seen_movie ON seen(movie_id)`,
		`CREATE INDEX IF NOT EXISTS seen_episode ON seen(episode_id)`,
		`CREATE INDEX IF NOT EXISTS seen_path ON seen(path)`,
		`CREATE TABLE IF NOT EXISTS seen_quality(
			video_file_id INTEGER PRIMARY KEY,
			quality TEXT,
			height INTEGER,
			video_codec TEXT,
			dynamic_range TEXT,
			audio_codec TEXT,
			channels INTEGER
		)`,
		`CREATE TABLE IF NOT EXISTS scan_state(
			id INTEGER PRIMARY KEY CHECK (id = 1),
			cursor INTEGER NOT NULL,
			scope TEXT NOT NULL,
			started_at INTEGER NOT NULL,
			finished_at INTEGER,
			added INTEGER NOT NULL DEFAULT 0,
			replaced INTEGER NOT NULL DEFAULT 0,
			errors INTEGER NOT NULL DEFAULT 0,
			last_at INTEGER,
			last_added INTEGER NOT NULL DEFAULT 0,
			last_replaced INTEGER NOT NULL DEFAULT 0,
			last_errors INTEGER NOT NULL DEFAULT 0
		)`,
	)
	handleRoute(http.MethodGet, "/admin/library", Admin, adminLibrary)
	handleRoute(http.MethodPost, "/admin/library/scan", Admin, adminScan)
}

const (
	pageSize = 200
	// A request has 30 s; the comparison stops starting pages after this.
	compareBudget = 20 * time.Second
	// etaSample is how many of the last finished jobs set the pace the time
	// left goes by: enough to mix the quick kinds with the slow ones.
	etaSample = 100
	// maxID bounds an id window that runs to the end of the view. It stays
	// below 2^53 so it survives the host's JSON numbers.
	maxID = 1 << 52
)

// libraryEvent is what a comparison tells the activity feed: a file that
// arrived, or one that replaced Previous.
type libraryEvent struct {
	Replaced bool
	File     scan.File
	Previous *scan.Seen
}

var addEvent = func(libraryEvent) {}

type scanScope struct {
	Full     []string `json:"full,omitempty"`
	Movies   []int64  `json:"movies,omitempty"`
	Episodes []int64  `json:"episodes,omitempty"`
	// Rerun submits every job again, the engine's finished ones included:
	// an admin's scan asks for this, a hook never does.
	Rerun bool `json:"rerun,omitempty"`
}

func (s scanScope) empty() bool {
	return len(s.Full) == 0 && len(s.Movies) == 0 && len(s.Episodes) == 0
}

func (s scanScope) merge(o scanScope) scanScope {
	union := func(a, b []string) []string {
		return slices.Compact(
			slices.Sorted(slices.Values(append(slices.Clone(a), b...))),
		)
	}
	unionIDs := func(a, b []int64) []int64 {
		return slices.Compact(
			slices.Sorted(slices.Values(append(slices.Clone(a), b...))),
		)
	}
	return scanScope{
		Full:     union(s.Full, o.Full),
		Movies:   unionIDs(s.Movies, o.Movies),
		Episodes: unionIDs(s.Episodes, o.Episodes),
		Rerun:    s.Rerun || o.Rerun,
	}.normalized()
}

// normalized drops the ids a full folder already takes in.
func (s scanScope) normalized() scanScope {
	if slices.Contains(s.Full, "movies") {
		s.Movies = nil
	}
	if slices.Contains(s.Full, "series") {
		s.Episodes = nil
	}
	return s
}

func (s scanScope) equal(o scanScope) bool {
	return slices.Equal(s.Full, o.Full) && slices.Equal(s.Movies, o.Movies) &&
		slices.Equal(s.Episodes, o.Episodes) && s.Rerun == o.Rerun
}

// only is the part of the scope that lies in folder.
func (s scanScope) only(folder string) scanScope {
	var o scanScope
	if slices.Contains(s.Full, folder) {
		o.Full = []string{folder}
	}
	if folder == "movies" {
		o.Movies = s.Movies
	} else {
		o.Episodes = s.Episodes
	}
	return o
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// where is a condition on the owner columns of the view or of seen, which
// are named alike.
func (s scanScope) where() (string, []any) {
	var parts []string
	var args []any
	if slices.Contains(s.Full, "movies") {
		parts = append(parts, "movie_id IS NOT NULL")
	}
	if slices.Contains(s.Full, "series") {
		parts = append(parts, "episode_id IS NOT NULL")
	}
	if len(s.Movies) > 0 {
		parts = append(parts, "movie_id IN ("+placeholders(len(s.Movies))+")")
		for _, id := range s.Movies {
			args = append(args, id)
		}
	}
	if len(s.Episodes) > 0 {
		parts = append(parts, "episode_id IN ("+placeholders(len(s.Episodes))+")")
		for _, id := range s.Episodes {
			args = append(args, id)
		}
	}
	if len(parts) == 0 {
		return "0", nil
	}
	return "(" + strings.Join(parts, " OR ") + ")", args
}

type scanState struct {
	exists                  bool
	cursor                  int64
	scope                   scanScope
	rawScope                string
	startedAt, finishedAt   int64
	added, replaced, errors int64
}

func (s scanState) finished() bool { return !s.exists || s.finishedAt != 0 }

func loadScanState() (scanState, error) {
	res, err := query(
		`SELECT cursor, scope, started_at, ifnull(finished_at, 0), added,
			replaced, errors FROM scan_state WHERE id = 1`)
	if err != nil || len(res.Rows) == 0 {
		return scanState{}, err
	}
	r := row(res.Rows[0])
	st := scanState{
		exists: true, cursor: r.int(0), rawScope: r.str(1), startedAt: r.int(2),
		finishedAt: r.int(3), added: r.int(4), replaced: r.int(5),
		errors: r.int(6),
	}
	_ = json.Unmarshal([]byte(r.str(1)), &st.scope)
	return st, nil
}

func saveScanState(st scanState) error {
	scope, _ := json.Marshal(st.scope)
	var finished any
	if st.finishedAt != 0 {
		finished = st.finishedAt
	}
	if err := exec(
		`INSERT INTO scan_state(id, cursor, scope, started_at, finished_at,
			added, replaced, errors) VALUES(1, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET cursor = excluded.cursor,
			scope = excluded.scope, started_at = excluded.started_at,
			finished_at = excluded.finished_at, added = excluded.added,
			replaced = excluded.replaced, errors = excluded.errors`,
		st.cursor, string(scope), st.startedAt, finished,
		st.added, st.replaced, st.errors,
	); err != nil {
		return err
	}
	if st.finishedAt == 0 || len(st.scope.Full) == 0 {
		return nil
	}
	return exec(
		`UPDATE scan_state SET last_at = ?, last_added = ?, last_replaced = ?,
			last_errors = ? WHERE id = 1`,
		st.finishedAt, st.added, st.replaced, st.errors)
}

// scanLeaseKey names the meta row that says a request is comparing.
const (
	scanLeaseKey    = "scan_lease"
	scanLeaseMargin = 10 * time.Second
)

// claimScan takes the right to run comparison pages for as long as budget
// allows. Requests run side by side, and two of them on one page would
// classify the same rows twice and each hold a store connection for the
// whole call. A claim that is never released, because the request was cut
// short, runs out by itself.
func claimScan(budget time.Duration) (bool, error) {
	res, err := run(
		`INSERT INTO meta(key, value) VALUES(?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value
		WHERE CAST(meta.value AS INTEGER) < ?`,
		scanLeaseKey, now().Add(budget+scanLeaseMargin).Unix(), now().Unix(),
	)
	return err == nil && res.RowsAffected > 0, err
}

func releaseScan() {
	if err := exec(
		`UPDATE meta SET value = '0' WHERE key = ?`, scanLeaseKey,
	); err != nil {
		logFailure("releasing the comparison", err)
	}
}

// registerScope makes scope part of the comparison: it starts one when none
// is running, and otherwise adds what the running one does not cover yet,
// which sends it back to the first row. A folder already being compared is
// left alone.
func registerScope(scope scanScope) error {
	if scope.empty() {
		return nil
	}
	for range 3 {
		st, err := loadScanState()
		if err != nil {
			return err
		}
		if st.finished() {
			return saveScanState(scanState{
				exists: true, scope: scope.normalized(), startedAt: now().Unix(),
			})
		}
		merged := st.scope.merge(scope)
		if merged.equal(st.scope) {
			return nil
		}
		st.scope, st.cursor = merged, 0
		if ok, err := advanceScan(st, st.rawScope); err != nil || ok {
			return err
		}
	}
	return nil
}

// advanceScan writes an unfinished comparison's progress, unless its scope
// changed or it finished since prevScope was read.
func advanceScan(st scanState, prevScope string) (bool, error) {
	scope, _ := json.Marshal(st.scope)
	var finished any
	if st.finishedAt != 0 {
		finished = st.finishedAt
	}
	res, err := run(
		`UPDATE scan_state SET cursor = ?, scope = ?, finished_at = ?, added = ?,
			replaced = ?, errors = ? WHERE id = 1 AND scope = ?
			AND finished_at IS NULL`,
		st.cursor, string(scope), finished, st.added, st.replaced, st.errors,
		prevScope,
	)
	if err != nil || res.RowsAffected == 0 {
		return false, err
	}
	if st.finishedAt == 0 || len(st.scope.Full) == 0 {
		return true, nil
	}
	return true, exec(
		`UPDATE scan_state SET last_at = ?, last_added = ?, last_replaced = ?,
			last_errors = ? WHERE id = 1`,
		st.finishedAt, st.added, st.replaced, st.errors)
}

// compare brings the record of seen files up to date with the view, for the
// files scope names, and queues the engine jobs the changes call for. It
// stops after budget and answers done false; the cursor is kept, so the
// next call goes on where this one stopped. A scope that is not empty joins
// the comparison already running, or starts a new one. Only one request at a
// time runs pages; the others leave that to it.
func compare(scope scanScope, budget time.Duration) (done bool, err error) {
	if err := registerScope(scope); err != nil {
		return false, err
	}
	claimed, err := claimScan(budget)
	if err != nil || !claimed {
		return false, err
	}
	defer releaseScan()
	q := newJobQueue()
	deadline := now().Add(budget)
	for {
		st, err := loadScanState()
		if err != nil {
			return false, err
		}
		if st.finished() {
			outdated, err := q.outdatedScope()
			if err != nil || outdated.empty() {
				return err == nil, err
			}
			if err := registerScope(outdated); err != nil {
				return false, err
			}
			continue
		}
		last, err := comparePage(&st, q)
		if err != nil {
			return false, err
		}
		if last {
			st.finishedAt = now().Unix()
		}
		advanced, err := advanceScan(st, st.rawScope)
		if err != nil {
			return false, err
		}
		if advanced && last {
			continue
		}
		if !now().Before(deadline) {
			return false, nil
		}
	}
}

// jobQueue is what one comparison knows about the engine: its analysis and
// credits versions, whether it answers, and the seasons whose intro job it has
// looked at.
type jobQueue struct {
	version        int
	creditsVersion int
	reachable      bool
	seasons        map[int64]bool
	introDB        *introDBAsker
}

func newJobQueue() *jobQueue {
	q := &jobQueue{seasons: map[int64]bool{}, introDB: newIntroDBAsker()}
	var h engineState
	h, q.reachable = readEngineState()
	q.version, q.creditsVersion = h.AnalysisVersion, h.CreditsVersion
	return q
}

// creditsComparedKey names the meta row that says for which credits version of
// the engine the library was last compared because of it.
const (
	creditsComparedKey = "credits_compared"
	watchedFirst       = 5
)

// outdatedScope is what to compare because the engine now finds intros and
// credits better than when they were stored: once for each version, the series
// watched last and then the whole library. It is empty when nothing is
// outdated.
func (q *jobQueue) outdatedScope() (scanScope, error) {
	if !q.reachable || q.creditsVersion == 0 {
		return scanScope{}, nil
	}
	res, err := query(
		`SELECT ifnull((SELECT value FROM meta WHERE key = ?), ''),
			EXISTS(SELECT 1 FROM segments_checked WHERE version < ?)`,
		creditsComparedKey, q.creditsVersion)
	if err != nil || len(res.Rows) == 0 {
		return scanScope{}, err
	}
	whole := strconv.Itoa(q.creditsVersion)
	watched := whole + ":watched"
	reached := row(res.Rows[0]).str(0)
	if reached == whole || row(res.Rows[0]).int(1) == 0 {
		return scanScope{}, nil
	}
	if reached != watched {
		scope, err := watchedSeries()
		if err != nil {
			return scanScope{}, err
		}
		if !scope.empty() {
			return scope, keepCreditsCompared(watched)
		}
	}
	return scanScope{Full: []string{"movies", "series"}}, keepCreditsCompared(whole)
}

func keepCreditsCompared(reached string) error {
	return exec(
		`INSERT INTO meta(key, value) VALUES(?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		creditsComparedKey, reached)
}

// watchedSeries is every episode of the few series somebody watched last.
func watchedSeries() (scanScope, error) {
	res, err := query(
		`SELECT e.id FROM streamline_episodes e
		JOIN streamline_seasons se ON se.id = e.season_id
		WHERE se.series_id IN (
			SELECT ws.series_id FROM watch w
			JOIN streamline_video_files f ON f.id = w.media_id
			JOIN streamline_episodes we ON we.id = f.episode_id
			JOIN streamline_seasons ws ON ws.id = we.season_id
			GROUP BY ws.series_id ORDER BY max(w.updated_at) DESC LIMIT ?)`,
		watchedFirst)
	if err != nil {
		return scanScope{}, err
	}
	var scope scanScope
	for _, r := range res.Rows {
		scope.Episodes = append(scope.Episodes, row(r).int(0))
	}
	return scope.normalized(), nil
}

// Nanosecond times are past 2^53, so they cross the host as text.
func parseNs(s string) int64 {
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

func nullable(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

func fileOf(r row) scan.File {
	return scan.File{
		ID: r.int(0), MovieID: r.int(1), EpisodeID: r.int(2), Path: r.str(3),
		Size: r.int(4), Missing: r.int(5) != 0,
	}
}

func seenRow(r row) scan.Seen {
	return scan.Seen{
		ID: r.int(0), MovieID: r.int(1), EpisodeID: r.int(2), Path: r.str(3),
		Size: r.int(4), MtimeNs: parseNs(r.str(5)), GoneAt: r.int(6),
	}
}

const seenColumns = `video_file_id, ifnull(movie_id, 0), ifnull(episode_id, 0),
	path, size, mtime_ns, ifnull(gone_at, 0)`

// comparePage handles the next page of the view and says whether it was the
// last. The record and the cursor are written together, after the engine has
// been told, so a request cut short repeats a page rather than skipping one.
func comparePage(st *scanState, q *jobQueue) (last bool, err error) {
	cond, scopeArgs := st.scope.where()
	res, err := query(
		`SELECT id, ifnull(movie_id, 0), ifnull(episode_id, 0), path, size,
			missing FROM streamline_video_files
		WHERE id > ? AND `+cond+` ORDER BY id LIMIT ?`,
		append(append([]any{st.cursor}, scopeArgs...), pageSize)...)
	if err != nil {
		return false, err
	}
	page := make([]scan.File, 0, len(res.Rows))
	for _, r := range res.Rows {
		page = append(page, fileOf(row(r)))
	}
	last = len(page) < pageSize
	hi := int64(maxID)
	if !last {
		hi = page[len(page)-1].ID
	}

	seen, err := seenWindow(st, cond, scopeArgs, hi, page)
	if err != nil {
		return false, err
	}
	stats := map[int64]fileStat{}
	unreadable := map[int64]bool{}
	var usable []scan.File
	for _, f := range page {
		if f.Missing {
			usable = append(usable, f)
			continue
		}
		stat, err := statHost(f.Path)
		if err != nil {
			st.errors++
			unreadable[f.ID] = true
			continue
		}
		f.MtimeNs = stat.mtimeNs
		stats[f.ID] = stat
		usable = append(usable, f)
	}
	seen = slices.DeleteFunc(
		seen,
		func(s scan.Seen) bool { return unreadable[s.ID] },
	)
	changes := scan.Classify(seen, usable)

	rerun := st.scope.Rerun
	var specs []engineJobSpec
	changed := map[int64]bool{}
	var seasonFiles, keptEpisodes []scan.File
	for _, c := range changes {
		if c.Kind == scan.Gone {
			continue
		}
		changed[c.File.ID] = true
		specs = append(specs, fileJobs(c.File.Path, stats[c.File.ID], rerun)...)
		if c.File.EpisodeID != 0 {
			seasonFiles = append(seasonFiles, c.File)
		}
		if c.File.MovieID != 0 {
			specs, err = q.creditsJob(specs, c.File.Path, rerun, true)
			if err != nil {
				return false, err
			}
		}
	}
	liveSeen := map[int64]scan.Seen{}
	for _, s := range seen {
		if s.GoneAt == 0 {
			liveSeen[s.ID] = s
		}
	}
	for _, f := range usable {
		if _, known := liveSeen[f.ID]; !known || changed[f.ID] || f.Missing {
			continue
		}
		if rerun || q.wants(f.Path) {
			specs = append(specs, fileJobs(f.Path, stats[f.ID], rerun)...)
		}
		due := f.MovieID != 0
		if !due {
			if due, err = episodeCreditsDue(f); err != nil {
				return false, err
			}
		}
		if due {
			if specs, err = q.creditsJob(specs, f.Path, rerun, false); err != nil {
				return false, err
			}
		}
		if f.EpisodeID != 0 {
			keptEpisodes = append(keptEpisodes, f)
		}
	}
	changedSeasons, err := episodeSeasons(seasonFiles)
	if err != nil {
		return false, err
	}
	intro, err := seasonJobs(changedSeasons, rerun)
	if err != nil {
		return false, err
	}
	for _, s := range changedSeasons {
		q.seasons[s] = true
	}
	keptSeasons, err := episodeSeasons(keptEpisodes)
	if err != nil {
		return false, err
	}
	lostIntro, err := q.introJobs(keptSeasons, rerun)
	if err != nil {
		return false, err
	}
	// A kept season goes ahead of its episodes' credits jobs: its intros are
	// what an outdated comparison gets wrong most.
	specs = slices.Concat(lostIntro, specs, intro)
	accepted, failed := q.submit(specs)
	st.errors += int64(failed)

	if err := apply(st, changes, accepted); err != nil {
		return false, err
	}
	// After apply: an upgrade's event describes the file that went from what
	// the comparison before this one kept.
	if err := exec(
		`INSERT INTO seen_quality(video_file_id, `+qualityColumns+`)
		SELECT id, `+qualityColumns+` FROM streamline_video_files
		WHERE id > ? AND id <= ? AND NOT missing AND `+cond+`
		ON CONFLICT(video_file_id) DO UPDATE SET quality = excluded.quality,
			height = excluded.height, video_codec = excluded.video_codec,
			dynamic_range = excluded.dynamic_range,
			audio_codec = excluded.audio_codec, channels = excluded.channels`,
		append([]any{st.cursor, hi}, scopeArgs...)...,
	); err != nil {
		return false, err
	}
	st.cursor = hi
	if !last {
		st.cursor = page[len(page)-1].ID
	}
	return last, nil
}

// seenWindow is the record's rows for the page's id window, plus the rows of
// the page's owners that went away, which a replacement names: the ones the
// record already holds as gone, and the ones it still holds as live that the
// view no longer carries. Those lie behind the cursor when a replacement
// lands during a full comparison, which absorbs the hook's ids and never
// reaches them again.
func seenWindow(
	st *scanState, cond string, scopeArgs []any, hi int64, page []scan.File,
) ([]scan.Seen, error) {
	res, err := query(
		`SELECT `+seenColumns+` FROM seen
		WHERE video_file_id > ? AND video_file_id <= ? AND `+cond,
		append([]any{st.cursor, hi}, scopeArgs...)...)
	if err != nil {
		return nil, err
	}
	var seen []scan.Seen
	have := map[int64]bool{}
	for _, r := range res.Rows {
		s := seenRow(row(r))
		have[s.ID] = true
		seen = append(seen, s)
	}
	var movies, episodes []any
	for _, f := range page {
		if have[f.ID] {
			continue
		}
		if f.MovieID != 0 {
			movies = append(movies, f.MovieID)
		}
		if f.EpisodeID != 0 {
			episodes = append(episodes, f.EpisodeID)
		}
	}
	for _, o := range []struct {
		col string
		ids []any
	}{{"movie_id", movies}, {"episode_id", episodes}} {
		if len(o.ids) == 0 {
			continue
		}
		res, err := query(
			`SELECT `+seenColumns+` FROM seen s WHERE (gone_at IS NOT NULL
				OR NOT EXISTS (SELECT 1 FROM streamline_video_files f
					WHERE f.id = s.video_file_id AND f.missing = 0))
			AND `+o.col+` IN (`+placeholders(len(o.ids))+`)`, o.ids...)
		if err != nil {
			return nil, err
		}
		for _, r := range res.Rows {
			if s := seenRow(row(r)); !have[s.ID] {
				have[s.ID] = true
				seen = append(seen, s)
			}
		}
	}
	return seen, nil
}

// fileJobs are the jobs one file gets: its analysis, subtitle tracks and
// trickplay sheets.
func fileJobs(path string, st fileStat, rerun bool) []engineJobSpec {
	kinds := []string{"analyze", "subtitles", "trickplay"}
	out := make([]engineJobSpec, len(kinds))
	for i, k := range kinds {
		out[i] = engineJobSpec{
			ID: scan.JobID(k, path, st.size, st.mtimeNs), Kind: k, Path: path,
			Rerun: rerun,
		}
	}
	return out
}

// wants says whether a file the record already holds needs its jobs again:
// it has no analysis of the engine's current version. The jobs are submitted
// whether or not the engine already has them: it answers that it does, which
// costs less than asking it for everything it holds, and brings back the ones
// an engine replaced without its jobs_dir forgot.
func (q *jobQueue) wants(path string) bool {
	if !q.reachable {
		return false
	}
	res, err := query(`SELECT version FROM analysis WHERE path = ?`, path)
	if err != nil {
		return false
	}
	return len(res.Rows) == 0 || row(res.Rows[0]).int(0) < int64(q.version)
}

// creditsJob appends the credits job of a file not checked at the engine's
// credits version. An episode's first one comes after its season's comparison,
// which says where to look.
func (q *jobQueue) creditsJob(
	specs []engineJobSpec, path string, rerun, changed bool,
) ([]engineJobSpec, error) {
	if !q.reachable {
		return specs, nil
	}
	hints, err := storedCandidates(path)
	if err != nil {
		return specs, err
	}
	job, ok, err := creditsJob(path, q.creditsVersion, hints, q.introDB, changed)
	if err != nil || !ok {
		return specs, err
	}
	job.Rerun = job.Rerun || rerun
	return append(specs, job), nil
}

// episodeCreditsDue says whether a kept episode may need a credits job: one
// ran before, and may be of an older version, or its season's comparison ran
// and did not find credits running to its end. The job after the comparison
// is submitted when the comparison is stored; this catches the ones that
// could not be, such as while the engine was unreachable or older.
func episodeCreditsDue(f scan.File) (bool, error) {
	res, err := query(
		`SELECT
			EXISTS(SELECT 1 FROM segments_checked WHERE owner_key = ?),
			EXISTS(SELECT 1 FROM segments_checked c
				JOIN streamline_episodes e ON e.id = ?
				WHERE c.owner_key = ? || e.season_id),
			(SELECT MAX(end) FROM segments WHERE media_id = ? AND kind = ?)`,
		fileKey(f.Path), f.EpisodeID, seasonKeyPrefix, f.ID, segmentCredits)
	if err != nil || len(res.Rows) == 0 {
		return false, err
	}
	r := row(res.Rows[0])
	if r.int(0) == 1 {
		return true, nil
	}
	if r.int(1) == 0 {
		return false, nil
	}
	var credits *[2]float64
	if end, ok := r[2].(float64); ok {
		credits = &[2]float64{0, end}
	}
	return !creditsReachEnd(f.Path, credits), nil
}

func (q *jobQueue) submit(
	specs []engineJobSpec,
) (accepted []engineJobSpec, failed int) {
	if !q.reachable || len(specs) == 0 {
		return nil, 0
	}
	accepted, failed, q.reachable = submitJobs(specs)
	return accepted, failed
}

// introJobs is the intro job of each season, not looked at yet in this
// comparison, that has no markers stored and was not checked with its files
// as they are now, or that was checked at an older credits version; with
// rerun, of each season not looked at yet.
//
// ponytail: "not looked at yet" lasts one call, so a rerun season whose files
// fall in pages of several calls is submitted once per call. The engine
// answers job_exists while the first is still queued, which a long rerun's
// backlog makes likely; a season_key -> scan started_at record would close it.
func (q *jobQueue) introJobs(seasons []int64, rerun bool) ([]engineJobSpec, error) {
	if !q.reachable {
		return nil, nil
	}
	var bare, outdated []int64
	for _, s := range seasons {
		if q.seasons[s] {
			continue
		}
		q.seasons[s] = true
		if rerun {
			bare = append(bare, s)
			continue
		}
		res, err := query(
			`SELECT EXISTS(SELECT 1 FROM segments_checked
					WHERE owner_key = ? AND version < ?),
				EXISTS(SELECT 1 FROM segments WHERE owner_key = ?)`,
			seasonKey(s), q.creditsVersion, seasonKey(s))
		if err != nil || len(res.Rows) == 0 {
			return nil, err
		}
		switch r := row(res.Rows[0]); {
		case r.int(0) == 1:
			outdated = append(outdated, s)
		case r.int(1) == 0:
			bare = append(bare, s)
		}
	}
	specs, err := seasonJobs(bare, rerun)
	if err != nil || rerun {
		return specs, err
	}
	out, err := seasonJobs(outdated, true)
	if err != nil {
		return nil, err
	}
	for _, j := range specs {
		res, err := query(
			`SELECT 1 FROM segments_checked WHERE owner_key = ? AND job_id = ?`,
			j.Path, j.ID)
		if err != nil {
			return nil, err
		}
		if len(res.Rows) == 0 {
			out = append(out, j)
		}
	}
	return out, nil
}

func episodeSeasons(files []scan.File) ([]int64, error) {
	episodes := make([]any, 0, len(files))
	for _, f := range files {
		episodes = append(episodes, f.EpisodeID)
	}
	if len(episodes) == 0 {
		return nil, nil
	}
	res, err := query(
		`SELECT DISTINCT season_id FROM streamline_episodes
		WHERE id IN (`+placeholders(len(episodes))+`)`, episodes...)
	if err != nil {
		return nil, err
	}
	seasons := make([]int64, 0, len(res.Rows))
	for _, r := range res.Rows {
		seasons = append(seasons, row(r).int(0))
	}
	return seasons, nil
}

// referenceCount is how many episodes of other seasons a season of one file
// is compared with: enough for an opening or an ending shared across the series
// to show, few enough that the job stays the size of a short season.
const referenceCount = 4

// seasonJobs is one intro job for each season with a file. A season of one
// file is compared with episodes of the nearest other seasons, specials last.
func seasonJobs(seasons []int64, rerun bool) ([]engineJobSpec, error) {
	var out []engineJobSpec
	for _, season := range seasons {
		rows, err := query(
			`SELECT vf.path FROM streamline_video_files vf
			JOIN streamline_episodes e ON e.id = vf.episode_id
			WHERE e.season_id = ? AND vf.missing = 0
			ORDER BY e.number, vf.id`, season)
		if err != nil {
			return nil, err
		}
		var paths, references []string
		var size, mtime int64
		readable := func(rows [][]any) []string {
			var out []string
			for _, r := range rows {
				p := row(r).str(0)
				st, err := statHost(p)
				if err != nil {
					continue
				}
				out = append(out, p)
				size += st.size
				mtime = max(mtime, st.mtimeNs)
			}
			return out
		}
		paths = readable(rows.Rows)
		if len(paths) == 0 {
			continue
		}
		if len(paths) == 1 {
			refs, err := query(
				`SELECT vf.path FROM streamline_video_files vf
				JOIN streamline_episodes e ON e.id = vf.episode_id
				JOIN streamline_seasons se ON se.id = e.season_id
				JOIN streamline_seasons own ON own.id = ?
				WHERE se.series_id = own.series_id AND se.id != own.id
					AND vf.missing = 0
				ORDER BY se.number = 0, abs(se.number - own.number), e.number
				LIMIT ?`, season, referenceCount)
			if err != nil {
				return nil, err
			}
			references = readable(refs.Rows)
		}
		out = append(out, engineJobSpec{
			ID: scan.JobID(
				"intro", joinPaths(append(slices.Clip(paths), references...)),
				size, mtime),
			Kind:       "intro",
			Path:       seasonKey(season),
			Paths:      paths,
			References: references,
			Rerun:      rerun,
		})
	}
	return out, nil
}

// apply writes a page's changes to the record in one transaction.
func apply(
	st *scanState,
	changes []scan.Change,
	queued []engineJobSpec,
) (err error) {
	// It reads before it writes. SQLite refuses at once to turn a reader into a
	// writer while something else writes, instead of waiting for its turn.
	if err := exec(`BEGIN IMMEDIATE`); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = exec(`ROLLBACK`)
			return
		}
		err = exec(`COMMIT`)
	}()
	at := now().Unix()
	baseline, err := firstComparison()
	if err != nil {
		return err
	}
	var events []libraryEvent
	for _, c := range changes {
		f := c.File
		switch c.Kind {
		case scan.Gone:
			err = exec(
				`UPDATE seen SET gone_at = ? WHERE video_file_id = ?`,
				at,
				f.ID,
			)
			if err == nil {
				err = dropDerived(f.Path, f.ID)
			}
		case scan.New, scan.Replaced:
			if c.Previous != nil {
				err = dropDerived(c.Previous.Path, c.Previous.ID)
			}
			if err == nil {
				err = exec(
					`INSERT INTO seen(video_file_id, path, size, mtime_ns, movie_id,
						episode_id, seen_at, gone_at) VALUES(?, ?, ?, ?, ?, ?, ?, NULL)
					ON CONFLICT(video_file_id) DO UPDATE SET path = excluded.path,
						size = excluded.size, mtime_ns = excluded.mtime_ns,
						seen_at = excluded.seen_at, gone_at = NULL`,
					f.ID,
					f.Path,
					f.Size,
					strconv.FormatInt(f.MtimeNs, 10),
					nullable(f.MovieID),
					nullable(f.EpisodeID),
					at,
				)
			}
			if c.Kind == scan.New {
				st.added++
			} else {
				st.replaced++
			}
			if c.Kind == scan.New && baseline {
				continue
			}
			events = append(events, libraryEvent{
				Replaced: c.Kind == scan.Replaced, File: f, Previous: c.Previous,
			})
		}
		if err != nil {
			return err
		}
	}
	if err = recordJobs(queued); err != nil {
		return err
	}
	for _, e := range events {
		addEvent(e)
	}
	return nil
}

// firstComparison says whether no comparison has ever finished. What it
// finds is the library that was there before the extension, not something
// that arrived, so it is recorded without telling the activity feed.
func firstComparison() (bool, error) {
	res, err := query(
		`SELECT 1 FROM scan_state WHERE id = 1 AND last_at IS NULL`,
	)
	return err == nil && len(res.Rows) == 1, err
}

// dropDerived forgets what was worked out from a file that is gone or was
// replaced, so nothing describes bytes that are no longer there.
func dropDerived(path string, mediaID int64) error {
	if err := exec(`DELETE FROM analysis WHERE path = ?`, path); err != nil {
		return err
	}
	if err := exec(`DELETE FROM segments WHERE media_id = ?`, mediaID); err != nil {
		return err
	}
	if err := exec(
		`DELETE FROM theintrodb WHERE media_id = ?`,
		mediaID,
	); err != nil {
		return err
	}
	return exec(`DELETE FROM segments_checked WHERE owner_key = ?`, fileKey(path))
}

type libraryFolder struct {
	ID    string      `json:"id"`
	Name  string      `json:"name"`
	Path  string      `json:"path"`
	Kind  string      `json:"kind"`
	Count int64       `json:"count"`
	Size  int64       `json:"size"`
	Scan  *folderScan `json:"scan,omitempty"`
}

type folderScan struct {
	Progress   float64 `json:"progress"`
	ETASeconds int64   `json:"eta_seconds"`
}

type lastScan struct {
	At       string `json:"at"`
	Added    int64  `json:"added"`
	Replaced int64  `json:"replaced"`
	Errors   int64  `json:"errors"`
}

type libraryView struct {
	Folders  []libraryFolder `json:"folders"`
	LastScan *lastScan       `json:"last_scan,omitempty"`
}

var libraryFolders = []struct {
	id, name, kind, titles, owner string
}{
	{"movies", "Movies", "movies", "streamline_movies", "movie_id"},
	{"series", "Series", "series", "streamline_series", "episode_id"},
}

var errCountFolder = errors.New("counting the files of a folder failed")

func adminLibrary(c *call) sdk.Response {
	rememberFolders(c.R)
	health, reachable := readEngineState()
	st, err := loadScanState()
	if err != nil {
		return libraryFailed(err)
	}
	active := scanActive(st, reachable, health.JobsOwed)

	view := libraryView{Folders: []libraryFolder{}}
	for _, f := range libraryFolders {
		granted, ok := c.R.Folder(f.id)
		if !ok {
			continue
		}
		counts, err := query(
			`SELECT (SELECT count(*) FROM ` + f.titles + `),
				ifnull((SELECT sum(size) FROM streamline_video_files
					WHERE missing = 0 AND ` + f.owner + ` IS NOT NULL), 0)`)
		if err != nil || len(counts.Rows) == 0 {
			return libraryFailed(errCountFolder)
		}
		out := libraryFolder{
			ID: f.id, Name: f.name, Path: granted.HostPath, Kind: f.kind,
			Count: row(counts.Rows[0]).int(0), Size: row(counts.Rows[0]).int(1),
		}
		if active {
			progress, running, err := folderProgress(st, f.id, health.JobsRunning)
			if err != nil {
				return libraryFailed(err)
			}
			if running {
				out.Scan = &progress
			}
		}
		view.Folders = append(view.Folders, out)
	}
	if last, err := query(
		`SELECT last_at, last_added, last_replaced, last_errors
		FROM scan_state WHERE id = 1 AND last_at IS NOT NULL`); err == nil &&
		len(last.Rows) == 1 {
		r := row(last.Rows[0])
		view.LastScan = &lastScan{
			At:    time.Unix(r.int(0), 0).UTC().Format("2006-01-02T15:04:05.000Z"),
			Added: r.int(1), Replaced: r.int(2), Errors: r.int(3),
		}
	}
	return jsonOK(http.StatusOK, view)
}

// scanActive says whether a scan is running: the comparison has rows left, or
// the engine has jobs to finish. Once it is over, the finished jobs are
// cleared, and so are those still waiting here when the engine owes none: it
// has lost them, and the next comparison submits their files again.
func scanActive(st scanState, reachable bool, owed *int64) bool {
	if !st.finished() {
		return true
	}
	// Only once the comparison is over: while it runs it records the jobs
	// the engine has just accepted, and one recorded between the engine's
	// answer and this delete would be lost.
	if reachable && owed != nil && *owed == 0 {
		_ = exec(`DELETE FROM jobs`)
		_ = exec(`DELETE FROM job_ends`)
		return false
	}
	res, err := query(
		`SELECT count(*), ifnull(sum(state = ?), 0) FROM jobs`, jobQueued)
	var total, waiting int64
	if err == nil && len(res.Rows) == 1 {
		total, waiting = row(res.Rows[0]).int(0), row(res.Rows[0]).int(1)
	}
	if reachable && waiting > 0 {
		return true
	}
	if total > 0 {
		_ = exec(`DELETE FROM jobs WHERE state != ?`, jobQueued)
		_ = exec(`DELETE FROM job_ends`)
	}
	return false
}

// folderProgress is how far the running scan is on one folder, and whether
// the folder has anything left: the rows of the comparison's scope there, the
// jobs queued for the folder's files, and the time left at the pace of the
// last jobs to finish. The jobs count for the whole folder, not for the scope: a
// change to one title starts a comparison of its own while the engine still
// works through a full scan's jobs.
func folderProgress(
	st scanState, folder string, running map[string]float64,
) (folderScan, bool, error) {
	var compared, rows int64
	// Only a comparison of the whole folder holds the progress back: one
	// started for a title that changed has a row or two to compare, and
	// counting those threw a running scan back to 0 % for as long as it took.
	comparing := !st.finished() && slices.Contains(st.scope.Full, folder)
	if comparing {
		cond, args := st.scope.only(folder).where()
		res, err := query(
			`SELECT ifnull(sum(id <= ?), 0), count(*) FROM streamline_video_files
			WHERE `+cond,
			append([]any{st.cursor}, args...)...)
		if err != nil {
			return folderScan{}, false, err
		}
		compared, rows = row(res.Rows[0]).int(0), row(res.Rows[0]).int(1)
	}
	// Every file job is recorded together with its file's row in seen, which
	// names the owner; intro jobs carry a season key instead of a path.
	cond, args := scanScope{Full: []string{folder}}.where()
	owned := `EXISTS (SELECT 1 FROM seen WHERE seen.path = jobs.path AND ` +
		cond + `)`
	if folder == "series" {
		owned = `(jobs.kind = 'intro' OR ` + owned + `)`
	}
	res, err := query(
		`SELECT ifnull(sum(state = ?), 0), count(*) FROM jobs WHERE `+owned,
		append([]any{jobQueued}, args...)...)
	if err != nil {
		return folderScan{}, false, err
	}
	waiting, jobs := row(res.Rows[0]).int(0), row(res.Rows[0]).int(1)
	// A season's intro job runs for ten minutes and more: counting only whole
	// jobs left the scan looking stalled between two of them.
	var partial, partialAhead float64
	for id, done := range running {
		res, err := query(
			`SELECT `+owned+` FROM jobs WHERE job_id = ? AND state = ?`,
			append(args, id, jobQueued)...)
		if err != nil {
			return folderScan{}, false, err
		}
		if len(res.Rows) == 0 {
			continue
		}
		done = min(max(done, 0), 1)
		partialAhead += done
		if row(res.Rows[0]).int(0) != 0 {
			partial += done
		}
	}
	// The engine has one queue for every folder: all the analyses, then the
	// rest as it was submitted, which is the order of the rows here. A
	// folder is done when its last job is, so its time left is that of every
	// job up to that one, whoever's: its own alone promised minutes to a
	// folder whose last jobs sat at the far end of another's day of work.
	var ahead int64
	res, err = query(
		`SELECT kind != 'analyze', rowid FROM jobs WHERE state = ? AND `+owned+`
		ORDER BY 1 DESC, 2 DESC LIMIT 1`,
		append([]any{jobQueued}, args...)...)
	if err != nil {
		return folderScan{}, false, err
	}
	if len(res.Rows) > 0 {
		late, last := row(res.Rows[0]).int(0), row(res.Rows[0]).int(1)
		res, err = query(
			`SELECT count(*) FROM jobs WHERE state = ? AND (
				(kind != 'analyze') < ? OR
				((kind != 'analyze') = ? AND rowid <= ?))`,
			jobQueued, late, late, last)
		if err != nil {
			return folderScan{}, false, err
		}
		ahead = row(res.Rows[0]).int(0)
	}
	// The comparison takes minutes where the jobs take hours, so the time
	// left is the jobs' alone, at the engine's pace over every folder.
	res, err = query(
		`SELECT count(*), ifnull(min(at), 0), ifnull(max(at), 0) FROM (
			SELECT at FROM job_ends ORDER BY at DESC LIMIT ?)`, etaSample)
	if err != nil {
		return folderScan{}, false, err
	}
	r := row(res.Rows[0])
	oldest, newest := time.Unix(r.int(1), 0), time.Unix(r.int(2), 0)
	p := scan.Progress(compared, rows, waiting, jobs, partial)
	return folderScan{
		Progress: math.Round(p*1000) / 1000,
		ETASeconds: scan.ETASeconds(
			ahead, r.int(0), newest.Sub(oldest), now().Sub(newest), partialAhead),
	}, comparing || waiting > 0, nil
}

func adminScan(c *call) sdk.Response {
	rememberFolders(c.R)
	var body struct {
		FolderID string  `json:"folder_id"`
		Movies   []int64 `json:"movies"`
		Episodes []int64 `json:"episodes"`
	}
	if len(c.R.Body) > 0 {
		if err := decodeBody(c, &body); err != nil {
			return fail(http.StatusBadRequest, "invalid_request", "Invalid request")
		}
	}
	scope := scanScope{Full: []string{"movies", "series"}}
	switch {
	case len(body.Movies) > 0 || len(body.Episodes) > 0:
		scope = scanScope{Movies: body.Movies, Episodes: body.Episodes}
	case body.FolderID != "":
		if body.FolderID != "movies" && body.FolderID != "series" {
			return libraryNotFound()
		}
		scope = scanScope{Full: []string{body.FolderID}}
	}
	scope.Rerun = true
	if err := putSetting(callbackBaseKey, callbackBase); err != nil {
		return internalError("keeping the address for the engine", err)
	}
	done, err := bringUpToDate(scope, compareBudget)
	if err != nil {
		return libraryFailed(err)
	}
	noteUnfinished(done)
	return jsonOK(http.StatusAccepted, struct{}{})
}

func noteUnfinished(done bool) {
	if !done {
		continueLater()
	}
}
