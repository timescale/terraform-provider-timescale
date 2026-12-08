package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCreatePgSrcConfig_SendsServiceID(t *testing.T) {
	var variables map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Variables map[string]any `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		variables = body.Variables
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"data":{"connectors":{"createPgSrcConfig":{"sourceConfig":{"sourceId":"src-1"}}}}}`)
	}))
	defer srv.Close()

	cfg, err := newTestClient(srv.URL).CreatePgSrcConfig(context.Background(), "svc-1", "name", "postgres://u:p@h:5432/db", "")
	require.NoError(t, err)
	require.Equal(t, "src-1", cfg.SourceID)
	require.Equal(t, map[string]any{
		"projectId":        "proj",
		"serviceId":        "svc-1",
		"name":             "name",
		"connectionString": "postgres://u:p@h:5432/db",
	}, variables)
}
