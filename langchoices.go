package main

import (
	"net/http"
	"regexp"

	"github.com/datahearth/streamline/extensions/sdk"
)

// A choice key names a film or series, then optionally a season and an
// episode: "movies:12", "series:7", "series:7:2", "series:7:2:5".
var choiceKey = regexp.MustCompile(`^(movies:\d+|series:\d+(:\d+){0,2})$`)

const maxChoiceText = 64

func init() {
	registerSchema(
		`CREATE TABLE IF NOT EXISTS lang_choices(
			user_id INTEGER NOT NULL,
			key TEXT NOT NULL,
			audio TEXT NOT NULL,
			subs TEXT NOT NULL,
			PRIMARY KEY(user_id, key)
		) WITHOUT ROWID`,
	)
	handleRoute(http.MethodGet, "/langchoices", Any, listLangChoices)
	handleRoute(http.MethodPut, "/langchoices/{key}", Any, putLangChoice)
}

func listLangChoices(c *call) sdk.Response {
	res, err := query(
		`SELECT key, audio, subs FROM lang_choices WHERE user_id = ?`, c.User.ID,
	)
	if err != nil {
		return internalError("listing language choices", err)
	}
	items := make([]map[string]any, 0, len(res.Rows))
	for _, r := range res.Rows {
		v := row(r)
		items = append(items, map[string]any{
			"key": v.str(0), "audio": v.str(1), "subs": v.str(2),
		})
	}
	return jsonOK(http.StatusOK, map[string]any{"items": items})
}

// putLangChoice sets the choice at key and drops the narrower ones under it,
// so a series-wide choice replaces the per-season and per-episode ones.
func putLangChoice(c *call) sdk.Response {
	key := c.Params["key"]
	if !choiceKey.MatchString(key) {
		return fail(http.StatusNotFound, "not_found", "No such title")
	}
	var body struct {
		Audio *string `json:"audio"`
		Subs  *string `json:"subs"`
	}
	if err := decodeBody(c, &body); err != nil ||
		body.Audio == nil || body.Subs == nil || *body.Subs == "" ||
		len(*body.Audio) > maxChoiceText || len(*body.Subs) > maxChoiceText {
		return fail(http.StatusBadRequest, "invalid_request",
			"The body must carry audio and subs")
	}
	if err := exec(
		`DELETE FROM lang_choices WHERE user_id = ? AND key LIKE ? || ':%'`,
		c.User.ID, key,
	); err != nil {
		return internalError("clearing narrower language choices", err)
	}
	if err := exec(
		`INSERT INTO lang_choices(user_id, key, audio, subs) VALUES(?, ?, ?, ?)
		ON CONFLICT(user_id, key) DO UPDATE SET
			audio = excluded.audio, subs = excluded.subs`,
		c.User.ID, key, *body.Audio, *body.Subs,
	); err != nil {
		return internalError("saving a language choice", err)
	}
	return jsonOK(http.StatusOK, map[string]any{
		"key": key, "audio": *body.Audio, "subs": *body.Subs,
	})
}
