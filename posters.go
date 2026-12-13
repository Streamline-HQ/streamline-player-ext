package main

import (
	"net/http"
	"os"
	"path"
	"regexp"
	"strconv"

	"github.com/datahearth/streamline/extensions/sdk"
)

var (
	// The contract's kind in the URL, and the folder core keeps that art in:
	// core files a show's poster under tvshows.
	posterDirs = map[string]string{
		"movies": "movies", "series": "tvshows", "people": "people",
	}
	posterFile  = regexp.MustCompile(`^[a-z0-9_-]+\.(jpg|png|webp)$`)
	posterTypes = map[string]string{
		".jpg": "image/jpeg", ".png": "image/png", ".webp": "image/webp",
	}
	posterID = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
)

func init() {
	handleRoute(http.MethodGet, "/posters/{kind}/{id}/{file}", Public, getPoster)
}

func getPoster(c *call) sdk.Response {
	kind, id, file := c.Params["kind"], c.Params["id"], c.Params["file"]
	if kind == episodeKind && file == backdropFile {
		return getStill(c, id)
	}
	dir, known := posterDirs[kind]
	if !known || !posterID.MatchString(id) || !posterFile.MatchString(file) {
		return libraryNotFound()
	}
	// Core files a person's picture as it does a title's.
	if kind == "people" && file == "photo.jpg" {
		file = "poster.jpg"
	}
	small := file == thumbFile
	if small {
		file = "poster.jpg"
	}
	folder, ok := c.R.Folder("artwork")
	hostPath := path.Join(folder.HostPath, dir, id, file)
	if n, err := strconv.ParseInt(id, 10, 64); file == backdropFile &&
		kind != "people" && err == nil {
		folder, ok = c.R.Folder(storeFolder)
		hostPath = backdropPath(folder.HostPath, kind, n)
	}
	if !ok {
		return libraryNotFound()
	}
	guest, ok := c.R.GuestPath(hostPath)
	if !ok {
		return libraryNotFound()
	}
	info, err := os.Stat(guest)
	if err != nil || info.IsDir() {
		return libraryNotFound()
	}
	if small {
		if thumb, ok := posterThumb(c, kind, id, guest, info); ok {
			hostPath = thumb
		}
	}
	// One URL holds another picture once core replaces the poster, a
	// provider names another backdrop or a deleted title's id is reused: the
	// player revalidates every time and gets a 304 while it is unchanged.
	return sdk.Response{
		Headers: map[string][]string{
			"Cache-Control": {"private, no-cache"},
		},
		SendFile: &sdk.SendFile{
			Path: hostPath, ContentType: posterTypes[path.Ext(file)],
		},
	}
}

// getStill answers an episode's picture: the provider's, else the frame the
// engine took of its file, else its series' backdrop.
func getStill(c *call, id string) sdk.Response {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return libraryNotFound()
	}
	hostPath, ok := stillPath(c, n)
	if !ok {
		return libraryNotFound()
	}
	// The one URL moves up that list as the engine and the provider get to
	// the episode, so the player revalidates every time.
	return sdk.Response{
		Headers:  map[string][]string{"Cache-Control": {"private, no-cache"}},
		SendFile: &sdk.SendFile{Path: hostPath, ContentType: "image/jpeg"},
	}
}

func stillPath(c *call, episode int64) (string, bool) {
	isFile := func(hostPath string) bool {
		guest, ok := c.R.GuestPath(hostPath)
		if !ok {
			return false
		}
		info, err := os.Stat(guest)
		return err == nil && !info.IsDir()
	}
	store, stored := c.R.Folder(storeFolder)
	if stored {
		p := backdropPath(store.HostPath, episodeKind, episode)
		if isFile(p) {
			return p, true
		}
	}
	if p, ok := engineStill(c, episode); ok {
		return p, true
	}
	if !stored {
		return "", false
	}
	res, err := query(
		`SELECT se.series_id FROM streamline_episodes e
		JOIN streamline_seasons se ON se.id = e.season_id WHERE e.id = ?`,
		episode)
	if err != nil || len(res.Rows) == 0 {
		return "", false
	}
	p := backdropPath(store.HostPath, "series", row(res.Rows[0]).int(0))
	return p, isFile(p)
}

// engineStill is the frame the engine's trickplay job took of the episode's
// file, copied to the cache folder the first time it is asked for.
//
// ponytail: a job that ran on an engine older than the still has none, and
// the engine is asked again each time; a rescan with rerun gives it one. Keep
// a "none" mark beside the cache if those 404s ever show.
func engineStill(c *call, episode int64) (string, bool) {
	cache, ok := c.R.Folder(cacheFolder)
	if !ok {
		return "", false
	}
	// The file the library plays the episode from, and its job as it is now:
	// a replaced file has another id.
	res, err := query(
		`SELECT j.job_id FROM jobs j WHERE j.kind = 'trickplay' AND j.state = ?
			AND j.path = (SELECT path FROM streamline_video_files
				WHERE episode_id = ? AND missing = 0 ORDER BY id LIMIT 1)
		ORDER BY j.rowid DESC LIMIT 1`, jobDone, episode)
	if err != nil || len(res.Rows) == 0 {
		return "", false
	}
	job := row(res.Rows[0]).str(0)
	rel := path.Join("stills", job+".jpg")
	guest := path.Join(cache.GuestPath, rel)
	if _, err := os.Stat(guest); err != nil {
		status, raw, err := engineFetch(
			http.MethodGet, "/v1/jobs/"+job+"/files/still.jpg", nil)
		if err != nil || status != http.StatusOK || len(raw) == 0 {
			return "", false
		}
		if err := writeBackdrop(guest, raw); err != nil {
			logFailure("keeping an episode's still", err)
			return "", false
		}
	}
	return path.Join(cache.HostPath, rel), true
}
