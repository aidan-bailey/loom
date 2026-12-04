package memsync

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestNewClient_NilHTTPClientTimesOutAfterFiveSeconds(t *testing.T) {
	c := NewClient(Connection{URL: "http://x", APIKey: "wvk_x"}, nil)
	assert.Equal(t, 5*time.Second, c.hc.Timeout)
}
