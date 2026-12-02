package rpc

import (
	"encoding/json"
	"testing"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// MCPServers crosses the socket by its field names, nested args and env
// included: a json:"-" tag or an unexported field would drop the secrets'
// carrier without a failure anywhere else.
func TestMCPServers_SurviveTheWire(t *testing.T) {
	servers := map[string]session.MCPServer{"a": {Command: "c", Args: []string{"x", "y"}, Env: map[string]string{"K": "V"}}}
	data, err := json.Marshal(CreateParams{ID: 1, Spec: core.NewInstance{Title: "t", Program: "claude", MCPServers: servers}, Req: 2})
	require.NoError(t, err)

	var got CreateParams
	require.NoError(t, decodeParams(data, &got))

	assert.Equal(t, servers, got.Spec.MCPServers)
}
