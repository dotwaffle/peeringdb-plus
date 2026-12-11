package mcpserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	pdbsync "github.com/dotwaffle/peeringdb-plus/internal/sync"
	"github.com/dotwaffle/peeringdb-plus/internal/testutil"
)

// TestIntegerArgumentNotation locks that a tool accepts each JSON notation
// of an integer. JSON Schema treats 65002.0 and 6.5002e4 as integers, and
// some clients send them. MCP go-sdk 1.9.0 rejected both.
func TestIntegerArgumentNotation(t *testing.T) {
	t.Parallel()
	c, db := testutil.SetupClientWithDB(t)
	ctx := t.Context()
	require.NoError(t, pdbsync.InitStatusTable(ctx, db))
	now := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)

	org := c.Organization.Create().SetName("Integer Org").SetStatus("ok").
		SetCreated(now).SetUpdated(now).SaveX(ctx)
	c.Network.Create().SetName("Integer Net").SetAsn(65002).SetOrganization(org).
		SetStatus("ok").SetCreated(now).SetUpdated(now).SaveX(ctx)

	mux := http.NewServeMux()
	mux.Handle("/mcp", New(Input{Client: c, DB: db, Version: "v-test", AllowedOrigins: "*"}))
	httpServer := httptest.NewServer(mux)
	t.Cleanup(httpServer.Close)

	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "v-test"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: httpServer.URL + "/mcp"}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, session.Close()) })

	for _, asn := range []string{"65002", "65002.0", "6.5002e4"} {
		t.Run(asn, func(t *testing.T) {
			result, err := session.CallTool(ctx, &mcp.CallToolParams{
				Name:      "get_network",
				Arguments: json.RawMessage(`{"asn":` + asn + `}`),
			})
			require.NoError(t, err)
			content, err := json.Marshal(result.Content)
			require.NoError(t, err)
			require.False(t, result.IsError, "asn %s failed: %s", asn, content)
		})
	}
}
