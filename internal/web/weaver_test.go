package web

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testWeaverURL = "https://weaver.example.com"
	testWeaverKey = "wvk_0123456789abcdefSECRET"
)

func weaverFilePath() string {
	return filepath.Join(os.Getenv(config.EnvGlobalDir), core.WeaverFile)
}

func TestPutWeaver_ForwardsAValidConnection(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})

	status, body := env.do(http.MethodPut, "/api/v1/weaver", map[string]string{"url": testWeaverURL + "/", "api_key": testWeaverKey})

	assert.Equal(t, http.StatusNoContent, status, string(body))
	assert.Empty(t, body)
	data, err := os.ReadFile(weaverFilePath())
	require.NoError(t, err)
	assert.Contains(t, string(data), testWeaverURL)
	require.Eventually(t, func() bool {
		return env.layer.client.Web().Integration.WeaverURL == testWeaverURL
	}, 5*time.Second, 10*time.Millisecond, "the replica never saw the connection")
}

func TestPutWeaver_RefusesBadInputWith400QuotingNothing(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	for name, in := range map[string]map[string]string{
		"a key without the prefix": {"url": testWeaverURL, "api_key": "nope_SECRETSECRET"},
		"a URL with a path":        {"url": testWeaverURL + "/SECRETPATH", "api_key": testWeaverKey},
		"nothing":                  {},
	} {
		t.Run(name, func(t *testing.T) {
			status, body := env.do(http.MethodPut, "/api/v1/weaver", in)

			assert.Equal(t, http.StatusBadRequest, status, string(body))
			assert.NotEmpty(t, apiErrorOf(t, body))
			assert.NotContains(t, string(body), "SECRET")
			assert.NoFileExists(t, weaverFilePath())
		})
	}
	status, _ := env.do(http.MethodPut, "/api/v1/weaver", `{not json`)
	assert.Equal(t, http.StatusBadRequest, status)
}

func TestPutWeaver_AFailedWriteIs500(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	require.NoError(t, os.MkdirAll(filepath.Join(weaverFilePath(), "x"), 0o700), "a directory where the file goes")

	status, body := env.do(http.MethodPut, "/api/v1/weaver", map[string]string{"url": testWeaverURL, "api_key": testWeaverKey})

	assert.Equal(t, http.StatusInternalServerError, status, string(body))
	assert.NotContains(t, string(body), testWeaverKey)
}

func TestDeleteWeaver_Disconnects(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	status, _ := env.do(http.MethodPut, "/api/v1/weaver", map[string]string{"url": testWeaverURL, "api_key": testWeaverKey})
	require.Equal(t, http.StatusNoContent, status)

	status, body := env.do(http.MethodDelete, "/api/v1/weaver", nil)

	assert.Equal(t, http.StatusNoContent, status, string(body))
	assert.NoFileExists(t, weaverFilePath())
	require.Eventually(t, func() bool {
		return env.layer.client.Web().Integration.WeaverURL == ""
	}, 5*time.Second, 10*time.Millisecond)
	status, _ = env.do(http.MethodDelete, "/api/v1/weaver", nil)
	assert.Equal(t, http.StatusNoContent, status, "again is still 204")
}

func TestWeaverRoutes_ServeOnTheIntegrationListenerWithAToken(t *testing.T) {
	env, addr, tokens := integrationEnv(t, nil, "weaver")
	in := `{"url":"` + testWeaverURL + `","api_key":"` + testWeaverKey + `"}`

	for _, tc := range []struct{ method, body string }{{http.MethodPut, in}, {http.MethodDelete, ""}} {
		status, _ := answerOf(t, integrationDo(t, addr, "", tc.method, "/api/v1/weaver", tc.body))
		assert.Equal(t, http.StatusUnauthorized, status, "%s without a token", tc.method)
		status, _ = answerOf(t, integrationDo(t, addr, "bogus", tc.method, "/api/v1/weaver", tc.body))
		assert.Equal(t, http.StatusUnauthorized, status, "%s with a wrong token", tc.method)
	}
	assert.NoFileExists(t, weaverFilePath(), "no refused request reached the model")

	status, body := answerOf(t, integrationDo(t, addr, tokens["weaver"], http.MethodPut, "/api/v1/weaver", in))
	assert.Equal(t, http.StatusNoContent, status, string(body))
	assert.FileExists(t, weaverFilePath())

	status, body = answerOf(t, integrationDo(t, addr, tokens["weaver"], http.MethodDelete, "/api/v1/weaver", ""))
	assert.Equal(t, http.StatusNoContent, status, string(body))
	assert.NoFileExists(t, weaverFilePath())
	_ = env
}

func TestPutWeaver_NeverLogsTheKey(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})

	for _, in := range []map[string]string{
		{"url": testWeaverURL, "api_key": testWeaverKey},
		{"url": testWeaverURL + "/p", "api_key": testWeaverKey},
	} {
		env.do(http.MethodPut, "/api/v1/weaver", in)
	}

	require.NotEmpty(t, env.logged())
	for _, a := range env.logged() {
		assert.NotContains(t, a.result, testWeaverKey)
		assert.Equal(t, "weaver", a.name)
	}
	if logged, err := os.ReadFile(log.LogFilePath()); err == nil {
		assert.NotContains(t, string(logged), testWeaverKey)
	}
}
