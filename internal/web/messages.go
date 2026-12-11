package web

import (
	"net/http"

	"github.com/aidan-bailey/loom/core"
)

// msgIDLen is the length of a message's ID: 8 random bytes in hex
// (core.newModMessageID).
const msgIDLen = 16

// messageActions are the actions the app may ask for on an undelivered
// message; any other action is 404. Each takes the session, the message's ID
// and the request's ID.
var messageActions = map[string]func(core.Core, core.InstanceID, string, core.ReqID){
	"cancel": core.Core.CancelMessage,
}

// messageFromPath reads a message route's message: 16 lowercase hex digits.
func messageFromPath(r *http.Request) (string, bool) {
	msg := r.PathValue("msg")
	if len(msg) != msgIDLen {
		return "", false
	}
	for _, ch := range msg {
		if (ch < '0' || ch > '9') && (ch < 'a' || ch > 'f') {
			return "", false
		}
	}
	return msg, true
}

// messageAction is POST /api/v1/sessions/{id}/messages/{msg}/{action}: an
// action on one of the session's undelivered messages. The model checks that
// the message is the session's and refuses what the action can't do.
func (l *Layer) messageAction(c *call, _ struct{}) (noticesJSON, error) {
	action, ok := messageActions[c.r.PathValue("action")]
	if !ok {
		return noticesJSON{}, &statusError{http.StatusNotFound, "no such action"}
	}
	c.setAction("message_" + c.r.PathValue("action"))
	id, err := c.session()
	if err != nil {
		return noticesJSON{}, err
	}
	msg, ok := messageFromPath(c.r)
	if !ok {
		return noticesJSON{}, &statusError{http.StatusBadRequest, "msg: want a message ID of 16 hex digits"}
	}
	return c.act(func(req core.ReqID) {
		action(l.client, id, msg, req)
	})
}
