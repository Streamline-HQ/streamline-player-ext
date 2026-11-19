package e2e

import (
	"net/http"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type langChoice struct {
	Key   string `json:"key"`
	Audio string `json:"audio"`
	Subs  string `json:"subs"`
}

var _ = Describe("language choices", Label("e2e"), func() {
	listChoices := func(k string) []langChoice {
		var list struct{ Items []langChoice }
		getJSON("/langchoices", key(k), &list)
		return list.Items
	}

	It(
		"keeps a user's choices for that user only, a wider one replacing the narrower",
		func() {
			k := stack.SignInApp(stack.NewUser("langs"), "langs-app")
			other := stack.SignInApp(stack.NewUser("langs-other"), "langs-other-app")
			put := func(at string, audio, subs string) {
				status, raw := call(http.MethodPut, "/langchoices/"+at, key(k),
					map[string]string{"audio": audio, "subs": subs})
				Expect(status).To(Equal(http.StatusOK), string(raw))
			}

			put("series:7:1:3", "English", "off")
			put("series:7:2", "Japanese", "French")
			put("series:8:1", "French", "forced")
			put("movies:4", "Japanese", "English")
			Expect(listChoices(k)).To(HaveLen(4))

			put("series:7", "Japanese", "English")
			Expect(listChoices(k)).To(ConsistOf(
				langChoice{"series:7", "Japanese", "English"},
				langChoice{"series:8:1", "French", "forced"},
				langChoice{"movies:4", "Japanese", "English"},
			))
			Expect(listChoices(other)).To(BeEmpty())
		},
	)

	It(
		"refuses a key that names no title and a body without both languages",
		func() {
			k := stack.SignInApp(stack.NewUser("langs-bad"), "langs-bad-app")
			status, _ := call(http.MethodPut, "/langchoices/movies:1:2", key(k),
				map[string]string{"audio": "English", "subs": "off"})
			Expect(status).To(Equal(http.StatusNotFound))
			status, raw := call(http.MethodPut, "/langchoices/movies:1", key(k),
				map[string]string{"audio": "English"})
			Expect(status).To(Equal(http.StatusBadRequest))
			Expect(errorCode(raw)).To(Equal("invalid_request"))
		},
	)
})
