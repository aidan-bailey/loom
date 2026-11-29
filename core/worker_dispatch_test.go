package core

import (
	"encoding/json"
	"testing"

	"github.com/aidan-bailey/loom/remote/wire"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReply_TheWorkerFramesCrossTheWire(t *testing.T) {
	in := Reply{Req: 4, WorkerFrames: []wire.Frame{
		{Type: wire.TypeAck, Ack: &wire.Ack{Job: 7, Attempt: 1, Offset: 12, Exit: true}},
		{Type: wire.TypeCancel, Cancel: &wire.JobRef{Job: 8, Attempt: 2}},
	}}

	data, err := json.Marshal(in)
	require.NoError(t, err)

	var out Reply
	require.NoError(t, json.Unmarshal(data, &out))
	assert.Equal(t, in.WorkerFrames, out.WorkerFrames, "a Reply has a wire form of its own (replyJSON): a field it does not list reads as zero")
	assert.Equal(t, ReqID(4), out.Req)
}

func TestWorkerOrder_CrossesTheWireWithItsFrame(t *testing.T) {
	in := WorkerOrder{Worker: "w-00000001", Frame: wire.Frame{Type: wire.TypeOffer, Offer: &wire.Offer{
		Job: 7, Attempt: 1, Repo: "app-1a2b3c4d", Commit: "abc123", Folder: "crates/x",
		Argv: []string{"cargo", "test"}, Env: []string{"CARGO_TERM_COLOR=always"}, Bundle: true,
	}}}

	data, err := json.Marshal(in)
	require.NoError(t, err)

	var out WorkerOrder
	require.NoError(t, json.Unmarshal(data, &out))
	assert.Equal(t, in, out)
	assert.Contains(t, EventTypes(), Event(WorkerOrder{}), "a codec decodes it by its type name")
}
