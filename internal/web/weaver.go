package web

import (
	"errors"
	"net/http"

	"github.com/aidan-bailey/loom/core"
)

// weaverBody is PUT /api/v1/weaver: Weaver's origin and the Loom Agent key
// the daemon uses for memory sync.
type weaverBody struct {
	URL    string `json:"url"`
	APIKey string `json:"api_key"`
}

// putWeaver stores Weaver's URL and key (Core.ConnectWeaver). A value the
// model refuses is 400 with its text, which quotes neither; a stopping
// daemon is 503; any other failure (the file would not write) is 500. The
// key is never logged here: the route's log line names the action only.
func (l *Layer) putWeaver(_ *call, body weaverBody) (struct{}, error) {
	return struct{}{}, weaverStatus(l.client.ConnectWeaver(body.URL, body.APIKey))
}

// deleteWeaver forgets Weaver's URL and key (Core.DisconnectWeaver).
func (l *Layer) deleteWeaver(_ *call, _ struct{}) (struct{}, error) {
	return struct{}{}, weaverStatus(l.client.DisconnectWeaver())
}

// weaverStatus maps a Weaver request's error to the route's statuses: a
// refusal 400, an unavailable daemon 503, anything else 500 (not the 409
// modelStatus would give: nothing here conflicts with other state).
func weaverStatus(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, core.ErrRefused):
		return &statusError{http.StatusBadRequest, err.Error()}
	case errors.Is(err, core.ErrUnavailable):
		return err
	}
	return &statusError{http.StatusInternalServerError, err.Error()}
}
