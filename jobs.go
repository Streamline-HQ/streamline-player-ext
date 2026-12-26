package main

import (
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"

	"github.com/datahearth/streamline/extensions/sdk"
	"github.com/streamline-hq/streamline-player-ext/scan"
)

func init() {
	registerSchema(
		`CREATE TABLE IF NOT EXISTS analysis(
			path TEXT PRIMARY KEY,
			version INTEGER NOT NULL,
			json TEXT NOT NULL
		) WITHOUT ROWID`,
		// One credits span per file did not fit a stinger between two stretches
		// of credits. The spans are worked out again from the files, so the old
		// tables go rather than being converted, and dropping one that is
		// already gone is a no-op on every later schema change.
		`DROP TABLE IF EXISTS markers`,
		`DROP TABLE IF EXISTS intro_checked`,
		// owner_key names the job whose result a row came from: a season's
		// intro job or one file's credits job. A file's own credits replace its
		// season's, so a file never has credits from both.
		`CREATE TABLE IF NOT EXISTS segments(
			media_id INTEGER NOT NULL,
			kind TEXT NOT NULL,
			start REAL NOT NULL,
			end REAL NOT NULL,
			source TEXT NOT NULL,
			confidence REAL,
			owner_key TEXT NOT NULL,
			PRIMARY KEY(media_id, kind, start)
		)`,
		`CREATE INDEX IF NOT EXISTS segments_owner ON segments(owner_key)`,
		// Which job a season or a file was last checked with, even when it
		// found nothing, and the engine's credits version at that time.
		`CREATE TABLE IF NOT EXISTS segments_checked(
			owner_key TEXT PRIMARY KEY,
			job_id TEXT NOT NULL,
			version INTEGER NOT NULL DEFAULT 0
		) WITHOUT ROWID`,
		`CREATE TABLE IF NOT EXISTS jobs(
			job_id TEXT PRIMARY KEY,
			kind TEXT NOT NULL,
			path TEXT NOT NULL,
			state TEXT NOT NULL
		)`,
		// When each job finished, for the pace a scan's time left goes by.
		`CREATE TABLE IF NOT EXISTS job_ends(
			job_id TEXT PRIMARY KEY,
			at INTEGER NOT NULL
		) WITHOUT ROWID`,
	)
	handleRoute(http.MethodPost, engineJobsPath+"{id}", Public, postEngineJob)
	handleRoute(http.MethodPost, engineContinuePath, Public, postEngineContinue)
	analysisSource = analysisFor
	markersSource = markersFor
}

const (
	engineJobsPath        = "/engine/jobs/"
	engineContinuePath    = "/engine/continue"
	engineSignatureHeader = "X-Engine-Signature"
	// callbackBaseKey keeps the address of the last admin request, for the
	// calls that carry none.
	callbackBaseKey  = "engine.callback_base"
	scanContinuation = "scan"
)

// signedByEngine says whether the request's body carries the engine's
// signature. The engine's routes take no user credential: this is theirs.
func signedByEngine(r sdk.Request) bool {
	secret, ok := engineSecret()
	if !ok {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(r.Body)
	given, err := hex.DecodeString(
		http.Header(r.Headers).Get(engineSignatureHeader),
	)
	return err == nil && hmac.Equal(given, mac.Sum(nil))
}

// callbackURL is this extension's address for the engine, ending in path, or
// "" when no admin request has given one yet.
func callbackURL(path string) string {
	base := callbackBase
	if base == "" {
		base, _ = setting[string](callbackBaseKey)
	}
	if base == "" {
		return ""
	}
	return base + path
}

// continueLater asks the engine to keep calling until the comparison is done:
// a call here ends after its budget, and nothing else would start the next.
func continueLater() {
	url := callbackURL(engineContinuePath)
	if url == "" {
		return
	}
	if _, err := engineDo(
		http.MethodPut, "/v1/continuations/"+scanContinuation,
		map[string]string{"url": url}, nil,
	); err != nil && !errors.Is(err, errEngineNotConfigured) {
		logFailure("asking the engine to carry the comparison on", err)
	}
}

// postEngineContinue is what the engine calls while a comparison is
// unfinished. 202 asks for the next call, 204 ends them.
func postEngineContinue(c *call) sdk.Response {
	if !signedByEngine(c.R) {
		return fail(http.StatusUnauthorized, "unauthorized", "Unauthorized")
	}
	if len(c.R.Folders) > 0 {
		callFolders = c.R.Folders
	}
	done, err := bringUpToDate(scanScope{}, compareBudget)
	if err != nil {
		return libraryFailed(err)
	}
	if !done {
		return sdk.Response{Status: http.StatusAccepted}
	}
	return sdk.Response{Status: http.StatusNoContent}
}

// postEngineJob is where the engine posts a finished job's result.
func postEngineJob(c *call) sdk.Response {
	if !signedByEngine(c.R) {
		return fail(http.StatusUnauthorized, "unauthorized", "Unauthorized")
	}
	var body struct {
		ID     string          `json:"job_id"`
		State  string          `json:"state"`
		Result json.RawMessage `json:"result"`
	}
	if json.Unmarshal(c.R.Body, &body) != nil || body.ID != c.Params["id"] {
		return fail(http.StatusBadRequest, "invalid_request", "Invalid request")
	}
	res, err := query(
		`SELECT kind, path FROM jobs WHERE job_id = ? AND state = ?`,
		body.ID, jobQueued)
	if err != nil {
		return internalError("reading a job", err)
	}
	if len(res.Rows) == 0 {
		return fail(http.StatusNotFound, "not_found", "No such job")
	}
	rememberFolders(c.R)
	settleJob(body.ID, row(res.Rows[0]).str(0), row(res.Rows[0]).str(1),
		body.State, body.Result)
	return sdk.Response{Status: http.StatusNoContent}
}

const (
	jobQueued = "queued"
	jobDone   = "done"

	// intro results arrive with the paths of one season, so a job carries the
	// season's key where the others carry a file.
	seasonKeyPrefix = "season:"
	fileKeyPrefix   = "file:"
)

// callFolders is what the last call that had folders could see. The engine
// is told host paths, and the guest stats them through this mapping.
var callFolders []sdk.Folder

// callbackBase is where the engine posts a finished job's result: this
// extension as the admin who started the comparison reached it. It stays
// empty for a call that came from the host, which has no address.
var callbackBase string

func rememberFolders(r sdk.Request) {
	if len(r.Folders) > 0 {
		callFolders = r.Folders
	}
	if r.Origin != "" {
		callbackBase = r.Origin + r.BasePath
	}
}

type fileStat struct{ size, mtimeNs int64 }

func statHost(hostPath string) (fileStat, error) {
	guest, ok := sdk.Request{Folders: callFolders}.GuestPath(hostPath)
	if !ok {
		return fileStat{}, errors.New("the file is outside the granted folders")
	}
	info, err := os.Stat(guest)
	if err != nil {
		return fileStat{}, err
	}
	return fileStat{info.Size(), info.ModTime().UnixNano()}, nil
}

// jobIDFor is the engine job id of a job on a file. A file that cannot be
// stat'ed here (no call has handed over the folders yet) falls back to the
// size and mtime the comparison recorded.
func jobIDFor(kind, path string) (string, error) {
	st, err := statHost(path)
	if err != nil {
		res, qerr := query(
			`SELECT size, mtime_ns FROM seen
			WHERE path = ? AND gone_at IS NULL ORDER BY video_file_id DESC LIMIT 1`,
			path)
		if qerr != nil || len(res.Rows) == 0 {
			return "", err
		}
		r := row(res.Rows[0])
		st = fileStat{r.int(0), parseNs(r.str(1))}
	}
	return scan.JobID(kind, path, st.size, st.mtimeNs), nil
}

// analysisFor is the stored result of the analyze job for a file. A job that
// finished since it was last looked at is collected first.
func analysisFor(path string) (json.RawMessage, bool) {
	read := func() (json.RawMessage, bool) {
		res, err := query(`SELECT json FROM analysis WHERE path = ?`, path)
		if err != nil || len(res.Rows) == 0 {
			return nil, false
		}
		return json.RawMessage(row(res.Rows[0]).str(0)), true
	}
	if a, ok := read(); ok {
		return a, true
	}
	res, err := query(
		`SELECT job_id FROM jobs WHERE kind = 'analyze' AND path = ? AND state = ?`,
		path, jobQueued)
	if err != nil {
		return nil, false
	}
	for _, r := range res.Rows {
		collectOne(row(r).str(0), "analyze", path)
	}
	return read()
}

// fileMarkers is what the contract calls a file's markers, its spans in order.
type fileMarkers struct {
	Intro   *[2]float64  `json:"intro"`
	Credits [][2]float64 `json:"credits"`
	// Scenes play under the credits.
	Scenes [][2]float64 `json:"scenes"`
}

func markersFor(mediaID int64) fileMarkers {
	read := func() (sdk.SQLResult, bool) {
		res, err := query(
			`SELECT kind, start, end, owner_key FROM segments
			WHERE media_id = ? ORDER BY start`, mediaID)
		return res, err == nil && len(res.Rows) > 0
	}
	res, ok := read()
	if !ok {
		collectJobs(collectBatch)
		res, _ = read()
	}
	m := fileMarkers{Credits: [][2]float64{}, Scenes: [][2]float64{}}
	var own, season [][2]float64
	for _, r := range res.Rows {
		s := [2]float64{libFloat(row(r)[1]), libFloat(row(r)[2])}
		switch {
		case row(r).str(0) == segmentIntro:
			m.Intro = &s
		case row(r).str(0) == segmentScene:
			m.Scenes = append(m.Scenes, s)
		case strings.HasPrefix(row(r).str(3), fileKeyPrefix):
			own = append(own, s)
		default:
			season = append(season, s)
		}
	}
	if len(own) > 0 {
		m.Credits = append(m.Credits, own...)
	} else {
		m.Credits = append(m.Credits, season...)
	}
	return m
}

const collectBatch = 8

type engineJobSpec struct {
	ID, Kind, Path string
	Paths          []string
	References     []string
	Candidates     []creditsCandidate
	Rerun          bool
}

// creditsCandidate is where something other than the picture places a file's
// credits: the credits job looks closely there and names the source.
type creditsCandidate struct {
	Span   [2]float64 `json:"span"`
	Source string     `json:"source"`
}

func (j engineJobSpec) body() map[string]any {
	m := map[string]any{
		"job_id": j.ID, "type": j.Kind, "priority": "background",
	}
	if url := callbackURL(engineJobsPath + j.ID); url != "" {
		m["callback"] = url
	}
	if j.Rerun {
		m["rerun"] = true
	}
	switch j.Kind {
	case "intro":
		m["paths"] = j.Paths
		if len(j.References) > 0 {
			m["references"] = j.References
		}
	case "credits":
		m["path"] = j.Path
		if len(j.Candidates) > 0 {
			m["candidates"] = j.Candidates
		}
	default:
		m["path"] = j.Path
	}
	return m
}

// submitJobs sends the jobs to the engine in one list and returns those it
// has now, either newly queued or already known. failed counts the ones it
// refused; an engine that answered nothing is reported as reachable false.
func submitJobs(
	specs []engineJobSpec,
) (accepted []engineJobSpec, failed int, reachable bool) {
	if len(specs) == 0 {
		return nil, 0, true
	}
	body := make([]map[string]any, len(specs))
	for i, s := range specs {
		body[i] = s.body()
	}
	var out struct {
		Results []struct {
			Error *struct {
				Code string `json:"code"`
			} `json:"error"`
		} `json:"results"`
	}
	status, err := engineDo(http.MethodPost, "/v1/jobs", body, &out)
	if err != nil {
		return nil, 0, false
	}
	if status != http.StatusAccepted || len(out.Results) != len(specs) {
		return nil, len(specs), true
	}
	for i, r := range out.Results {
		if r.Error == nil || r.Error.Code == "job_exists" {
			accepted = append(accepted, specs[i])
		} else {
			failed++
		}
	}
	return accepted, failed, true
}

func recordJobs(specs []engineJobSpec) error {
	for _, s := range specs {
		if err := exec(
			`INSERT INTO jobs(job_id, kind, path, state) VALUES(?, ?, ?, ?)
			ON CONFLICT(job_id) DO UPDATE SET state = excluded.state`,
			s.ID, s.Kind, s.Path, jobQueued,
		); err != nil {
			return err
		}
	}
	return nil
}

type engineState struct {
	AnalysisVersion int `json:"analysis_version"`
	// CreditsVersion is 0 from an engine without the credits job.
	CreditsVersion int `json:"credits_version"`
	// JobsOwed is how many accepted jobs the engine has yet to finish or to
	// post the result of. Nil while it is still reading its queue back after
	// a restart, and from an engine that does not report it.
	JobsOwed *int64 `json:"jobs_owed"`
	// JobsRunning is how far each job the engine is on says it is, 0 to 1.
	JobsRunning map[string]float64 `json:"jobs_running"`
}

func readEngineState() (engineState, bool) {
	var h engineState
	status, err := engineDo(http.MethodGet, "/v1/health", nil, &h)
	return h, err == nil && status == http.StatusOK
}

// collectJobs asks the engine about up to limit waiting jobs and stores what
// the finished ones produced. The engine posts each result itself; this is
// what catches one whose post never arrived. The jobs are drawn at random: a
// library scan leaves tens of thousands waiting, too many to read into a
// guest on every call, and the oldest ones are the last the engine gets to.
func collectJobs(limit int) {
	res, err := query(
		`SELECT job_id, kind, path FROM jobs WHERE state = ?
		ORDER BY random() LIMIT ?`,
		jobQueued, limit)
	if err != nil {
		return
	}
	for _, r := range res.Rows {
		if !collectOne(row(r).str(0), row(r).str(1), row(r).str(2)) {
			return
		}
	}
}

// collectOne settles one job from the engine's answer about it, and says
// whether the engine answered. A job the engine no longer knows is forgotten,
// so the next comparison submits it again.
func collectOne(id, kind, path string) (answered bool) {
	var st struct {
		State  string          `json:"state"`
		Result json.RawMessage `json:"result"`
	}
	status, err := engineDo(http.MethodGet, "/v1/jobs/"+id, nil, &st)
	switch {
	case err != nil:
		return false
	case status == http.StatusNotFound:
		_ = exec(`DELETE FROM jobs WHERE job_id = ?`, id)
		return true
	case status != http.StatusOK || st.State == jobQueued || st.State == "running":
		return true
	}
	settleJob(id, kind, path, st.State, st.Result)
	return true
}

// settleJob stores what a finished job produced and releases it in the
// engine. A failed job is forgotten: the next comparison submits it again.
func settleJob(id, kind, path, state string, result json.RawMessage) {
	if state != jobDone {
		_ = exec(`DELETE FROM jobs WHERE job_id = ?`, id)
		return
	}
	if kind != "analyze" && kind != "intro" && kind != "credits" {
		markJobDone(id)
		return
	}
	if kind != "intro" && supersededJob(id, kind, path) {
		_, _ = engineDo(http.MethodDelete, "/v1/jobs/"+id, nil, nil)
		_ = exec(`DELETE FROM jobs WHERE job_id = ?`, id)
		return
	}
	var stored error
	var follow []engineJobSpec
	switch kind {
	case "analyze":
		stored = storeAnalysis(path, result)
	case "intro":
		follow, stored = storeMarkers(id, path, result)
	default:
		stored = storeCredits(id, path, result)
	}
	if stored != nil {
		sdk.Log("warn", "storing a job result failed",
			"job", id, "kind", kind, "error", stored.Error())
		return
	}
	_, _ = engineDo(http.MethodDelete, "/v1/jobs/"+id, nil, nil)
	markJobDone(id)
	if accepted, _, _ := submitJobs(follow); len(accepted) > 0 {
		if err := recordJobs(accepted); err != nil {
			sdk.Log("warn", "recording credits jobs failed", "error", err.Error())
		}
	}
}

func markJobDone(id string) {
	_ = exec(`UPDATE jobs SET state = ? WHERE job_id = ?`, jobDone, id)
	_ = exec(
		`INSERT INTO job_ends(job_id, at) VALUES(?, ?)
		ON CONFLICT(job_id) DO NOTHING`, id, now().Unix())
}

// supersededJob says whether the file changed since the job id was made: its
// result describes bytes that are no longer there, and the newer file's own
// job is the one to keep.
func supersededJob(id, kind, path string) bool {
	current, err := jobIDFor(kind, path)
	return err == nil && current != id
}

func storeAnalysis(path string, result json.RawMessage) error {
	var v struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(result, &v); err != nil {
		return err
	}
	return exec(
		`INSERT INTO analysis(path, version, json) VALUES(?, ?, ?)
		ON CONFLICT(path) DO UPDATE
		SET version = excluded.version, json = excluded.json`,
		path, v.Version, string(result))
}

const (
	segmentIntro   = "intro"
	segmentCredits = "credits"
	segmentScene   = "scene"
)

// liveFileID is the file the record holds at path now, and false when it holds
// none.
func liveFileID(path string) (int64, bool, error) {
	res, err := query(
		`SELECT video_file_id FROM seen
		WHERE path = ? AND gone_at IS NULL ORDER BY video_file_id DESC LIMIT 1`,
		path)
	if err != nil || len(res.Rows) == 0 {
		return 0, false, err
	}
	return row(res.Rows[0]).int(0), true, nil
}

func insertSegment(
	mediaID int64, kind string, span [2]float64, source string,
	confidence *float64, owner string,
) error {
	return exec(
		`INSERT OR REPLACE INTO segments(media_id, kind, start, end, source,
			confidence, owner_key) VALUES(?, ?, ?, ?, ?, ?, ?)`,
		mediaID, kind, span[0], span[1], source, confidence, owner)
}

func markChecked(owner, id string, version int) error {
	return exec(
		`INSERT INTO segments_checked(owner_key, job_id, version) VALUES(?, ?, ?)
		ON CONFLICT(owner_key) DO UPDATE
		SET job_id = excluded.job_id, version = excluded.version`,
		owner, id, version)
}

// storeMarkers keeps what the intro job id found for a season, and records
// that the season's files as the id names them were checked, even when no
// episode had a span: a season without an intro leaves no markers behind. It
// returns
// the credits jobs of the episodes whose credits it did not find running to
// the end: a comparison finds only what episodes share, and an episode's own
// credits or scene after them is not.
func storeMarkers(
	id, seasonKey string, result json.RawMessage,
) ([]engineJobSpec, error) {
	var found []struct {
		Path          string      `json:"path"`
		Intro         *[2]float64 `json:"intro"`
		Credits       *[2]float64 `json:"credits"`
		Source        string      `json:"source"`
		CreditsSource string      `json:"credits_source"`
	}
	if err := json.Unmarshal(result, &found); err != nil {
		return nil, err
	}
	if err := exec(
		`DELETE FROM segments WHERE owner_key = ?`, seasonKey,
	); err != nil {
		return nil, err
	}
	engine, _ := readEngineState()
	asker := newIntroDBAsker()
	var follow []engineJobSpec
	for _, f := range found {
		mediaID, ok, err := liveFileID(f.Path)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		if f.Intro != nil {
			err := insertSegment(
				mediaID, segmentIntro, *f.Intro, f.Source, nil, seasonKey)
			if err != nil {
				return nil, err
			}
		}
		// An engine before credits_source gives one source for both.
		creditsSource := cmp.Or(f.CreditsSource, f.Source)
		if !creditsReachEnd(f.Path, f.Credits) {
			var hint []creditsCandidate
			if f.Credits != nil {
				hint = append(hint, creditsCandidate{*f.Credits, creditsSource})
			}
			job, ok, err := creditsJob(
				f.Path, engine.CreditsVersion, hint, asker, false)
			if err != nil {
				return nil, err
			}
			if ok {
				follow = append(follow, job)
			}
		}
		if f.Credits == nil {
			continue
		}
		err = insertSegment(
			mediaID, segmentCredits, *f.Credits, creditsSource, nil, seasonKey)
		if err != nil {
			return nil, err
		}
	}
	return follow, markChecked(seasonKey, id, engine.CreditsVersion)
}

// creditsEndSlack is how close to a file's end credits count as running to
// it: the engine reads a file's duration from its container, and an encoder's
// last frames can fall a little short of it.
const creditsEndSlack = 2.0

func creditsReachEnd(path string, credits *[2]float64) bool {
	if credits == nil {
		return false
	}
	res, err := query(
		`SELECT json_extract(json, '$.duration') FROM analysis WHERE path = ?`,
		path)
	if err != nil || len(res.Rows) == 0 {
		return false
	}
	duration, ok := res.Rows[0][0].(float64)
	return ok && credits[1] >= duration-creditsEndSlack
}

// creditsJob is the credits job of a file not checked at the engine's credits
// version yet, or of a file that changed, and false when there is none: the
// engine has no credits job, the file cannot be read, or TheIntroDB's answer
// is still to fetch. A file checked at an older version runs again.
func creditsJob(
	path string, version int, candidates []creditsCandidate,
	asker *introDBAsker, changed bool,
) (engineJobSpec, bool, error) {
	if version == 0 {
		return engineJobSpec{}, false, nil
	}
	checked := false
	if !changed {
		res, err := query(
			`SELECT version FROM segments_checked WHERE owner_key = ?`,
			fileKey(path))
		if err != nil {
			return engineJobSpec{}, false, err
		}
		checked = len(res.Rows) > 0
		if checked && row(res.Rows[0]).int(0) >= int64(version) {
			return engineJobSpec{}, false, nil
		}
	}
	id, err := jobIDFor("credits", path)
	if err != nil {
		return engineJobSpec{}, false, nil
	}
	hints, ready := asker.candidates(path)
	if !ready {
		return engineJobSpec{}, false, nil
	}
	candidates = append(candidates, hints...)
	return engineJobSpec{
		ID: id, Kind: "credits", Path: path, Candidates: candidates,
		Rerun: checked,
	}, true, nil
}

// storedCandidates is what the record places a file's credits from, other
// than an earlier credits job, for that job to run again.
func storedCandidates(path string) ([]creditsCandidate, error) {
	res, err := query(
		`SELECT s.start, s.end, s.source FROM segments s
		JOIN seen ON seen.video_file_id = s.media_id
		WHERE seen.path = ? AND seen.gone_at IS NULL AND s.kind = ?
			AND s.source != 'signal'
		ORDER BY s.start`, path, segmentCredits)
	if err != nil {
		return nil, err
	}
	out := make([]creditsCandidate, 0, len(res.Rows))
	for _, r := range res.Rows {
		start, _ := r[0].(float64)
		end, _ := r[1].(float64)
		out = append(out, creditsCandidate{[2]float64{start, end}, row(r).str(2)})
	}
	return out, nil
}

// storeCredits keeps what a file's credits job found, beside what its season's
// comparison found, and records the file as checked with that job even when it
// found nothing. A file's own credits are the ones served; when its job found
// none, the comparison's are: an ending shared by every episode is credits
// whatever the picture shows.
func storeCredits(id, path string, result json.RawMessage) error {
	var found struct {
		Version int `json:"version"`
		Credits []struct {
			Span       [2]float64 `json:"span"`
			Source     string     `json:"source"`
			Confidence float64    `json:"confidence"`
		} `json:"credits"`
		// An engine before credits version 2 finds none.
		Scenes [][2]float64 `json:"scenes"`
	}
	if err := json.Unmarshal(result, &found); err != nil {
		return err
	}
	mediaID, ok, err := liveFileID(path)
	if err != nil || !ok {
		return err
	}
	owner := fileKey(path)
	if err := exec(
		`DELETE FROM segments WHERE media_id = ? AND owner_key = ?`,
		mediaID, owner,
	); err != nil {
		return err
	}
	for _, c := range found.Credits {
		err := insertSegment(
			mediaID, segmentCredits, c.Span, c.Source, &c.Confidence, owner)
		if err != nil {
			return err
		}
	}
	for _, s := range found.Scenes {
		err := insertSegment(mediaID, segmentScene, s, "signal", nil, owner)
		if err != nil {
			return err
		}
	}
	return markChecked(owner, id, found.Version)
}

func fileKey(path string) string { return fileKeyPrefix + path }

func seasonKey(id int64) string { return seasonKeyPrefix + fileIDString(id) }

func joinPaths(paths []string) string { return strings.Join(paths, "\n") }
