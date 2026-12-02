package flowcore

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommon_PipelineIsAnOptionalFlatKey(t *testing.T) {
	with, err := json.Marshal(Common{ID: "x", Pipeline: "p"})
	require.NoError(t, err)
	var flat map[string]any
	require.NoError(t, json.Unmarshal(with, &flat))
	assert.Equal(t, "p", flat["pipeline"])

	without, err := json.Marshal(Common{ID: "x"})
	require.NoError(t, err)
	flat = nil
	require.NoError(t, json.Unmarshal(without, &flat))
	assert.NotContains(t, flat, "pipeline")

	var c Common
	require.NoError(t, json.Unmarshal([]byte(`{"id":"x","pipeline":"p"}`), &c))
	assert.Equal(t, "p", c.Pipeline)
	c = Common{}
	require.NoError(t, json.Unmarshal([]byte(`{"id":"x"}`), &c))
	assert.Equal(t, "", c.Pipeline)
}
