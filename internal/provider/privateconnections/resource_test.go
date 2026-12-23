package privateconnections_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/resource"
	"github.com/singlestore-labs/singlestore-go/management"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/examples"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/config"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/testutil"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/util"
	"github.com/stretchr/testify/require"
	"github.com/zclconf/go-cty/cty"
)

var (
	allowedList           = "651246146166"
	updateAllowedList     = strings.Join([]string{"updated", allowedList}, "-")
	integrationAllowList  = "123456789012"
	privateConnectionID   = uuid.MustParse("458d14e6-fcc4-4985-a2a6-f1f1f15cef2f")
	workspaceID           = uuid.MustParse("283d4b0d-b0d6-485a-bc2d-a763c523c68a")
	workspaceGroupID      = uuid.MustParse("a4df90a6-e2b2-4de6-a50e-bd0a05aeaa09")
	defaultDeploymentType = management.WorkspaceGroupDeploymentTypePRODUCTION

	workspaceGroup = management.WorkspaceGroup{
		AllowAllTraffic:  util.Ptr(false),
		CreatedAt:        time.Now().UTC().Format(time.RFC3339),
		ExpiresAt:        util.Ptr(config.TestInitialWorkspaceGroupExpiresAt),
		FirewallRanges:   util.Ptr([]string{config.TestFirewallFirewallRangeAllTraffic}),
		Name:             config.TestInitialWorkspaceGroupName,
		Provider:         management.CloudProviderAWS,
		RegionName:       "us-west-2",
		State:            management.WorkspaceGroupStateACTIVE,
		TerminatedAt:     nil,
		UpdateWindow:     nil,
		WorkspaceGroupID: workspaceGroupID,
		DeploymentType:   &defaultDeploymentType,
	}

	workspace = management.Workspace{
		CreatedAt:        "2023-02-28T05:33:06.3003Z",
		Name:             config.TestWorkspaceName,
		State:            management.WorkspaceStateACTIVE,
		WorkspaceID:      workspaceID,
		WorkspaceGroupID: workspaceGroupID,
		LastResumedAt:    nil,
		Endpoint:         util.Ptr("svc-94a328d2-8c3d-412d-91a0-c32a750673cb-dml.aws-oregon-3.svc.singlestore.com"),
		Size:             config.TestInitialWorkspaceSize,
		ScaleFactor:      util.MaybeFloat32(types.Float32Value(1)),
	}

	privateConnection = management.ClusterPrivateConnection{
		ActiveAt:            util.Ptr("2025-01-21T11:11:38.145343Z"),
		AllowList:           util.Ptr(allowedList),
		CreatedAt:           util.Ptr("2025-01-21T11:11:38.145343Z"),
		UpdatedAt:           util.Ptr("2025-01-21T11:11:38.145343Z"),
		Endpoint:            util.Ptr("com.amazonaws.vpce.eu-central-1.vpce-svc-074a8eb58bb50c406"),
		OutboundAllowList:   util.Ptr("127.0.0.0"),
		PrivateConnectionID: privateConnectionID,
		ServiceName:         util.Ptr("test name"),
		Status:              util.Ptr(management.ClusterPrivateConnectionStatusACTIVE),
		Type:                util.Ptr(management.ClusterPrivateConnectionTypeINBOUND),
		ClusterID:           util.Ptr(workspaceID),
	}
)

func TestCRUDPrivateConnection(t *testing.T) {
	workspaceGroupsGetHandler := createGetHandler(t, strings.Join([]string{"/v1/workspaceGroups", workspaceGroupID.String()}, "/"), workspaceGroup)

	workspacesGetHandler := createGetHandler(t, strings.Join([]string{"/v1/workspaces", workspaceID.String()}, "/"), workspace)

	workspaceGroupsPostHandler := func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/v1/workspaceGroups", r.URL.Path)
		require.Equal(t, http.MethodPost, r.Method)

		w.Header().Add("Content-Type", "json")
		_, err := w.Write(testutil.MustJSON(
			struct {
				WorkspaceGroupID uuid.UUID
			}{
				WorkspaceGroupID: workspaceGroupID,
			},
		))
		require.NoError(t, err)
	}

	workspaceGroupsDeleteHandler := func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, strings.Join([]string{"/v1/workspaceGroups", workspaceGroupID.String()}, "/"), r.URL.Path)
		require.Equal(t, http.MethodDelete, r.Method)

		w.Header().Add("Content-Type", "json")
		_, err := w.Write(testutil.MustJSON(
			struct {
				WorkspaceGroupID uuid.UUID
			}{
				WorkspaceGroupID: workspaceGroupID,
			},
		))
		require.NoError(t, err)
	}

	workspacesDeleteHandler := func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, strings.Join([]string{"/v1/workspaces", workspaceID.String()}, "/"), r.URL.Path)
		require.Equal(t, http.MethodDelete, r.Method)

		w.Header().Add("Content-Type", "json")
		_, err := w.Write(testutil.MustJSON(
			struct {
				WorkspaceGroupID uuid.UUID
			}{
				WorkspaceGroupID: workspaceGroupID,
			},
		))
		require.NoError(t, err)
	}

	workspacesPostHandler := func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/v1/workspaces", r.URL.Path)
		require.Equal(t, http.MethodPost, r.Method)

		w.Header().Add("Content-Type", "json")
		_, err := w.Write(testutil.MustJSON(
			struct {
				WorkspaceID uuid.UUID
			}{
				WorkspaceID: workspaceID,
			},
		))
		require.NoError(t, err)
	}

	returnNotFound := true
	privateConnectionsGetHandler := func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != strings.Join([]string{"/v2/privateConnections", privateConnectionID.String()}, "/") ||
			r.Method != http.MethodGet {
			return false
		}

		if returnNotFound {
			w.Header().Add("Content-Type", "json")
			w.WriteHeader(http.StatusNotFound)

			returnNotFound = false

			return true
		}

		w.Header().Add("Content-Type", "json")
		_, err := w.Write(testutil.MustJSON(privateConnection))
		require.NoError(t, err)
		privateConnection.Status = util.Ptr(management.ClusterPrivateConnectionStatusACTIVE) // Marking the state as ACTIVE to end polling.

		return true
	}

	privateConnectionsPostHandler := func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/v2/privateConnections", r.URL.Path)
		require.Equal(t, http.MethodPost, r.Method)
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		var input management.PrivateConnectionCreateV2
		require.NoError(t, json.Unmarshal(body, &input))
		w.Header().Add("Content-Type", "json")
		_, err = w.Write(testutil.MustJSON(
			struct {
				PrivateConnectionID uuid.UUID
			}{
				PrivateConnectionID: privateConnectionID,
			},
		))
		require.NoError(t, err)
	}

	returnInternalError := true
	privateConnectionsPatchHandler := func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, strings.Join([]string{"/v2/privateConnections", privateConnectionID.String()}, "/"), r.URL.Path)

		if returnInternalError {
			w.Header().Add("Content-Type", "json")
			w.WriteHeader(http.StatusInternalServerError)

			returnInternalError = false

			return
		}

		require.Equal(t, http.MethodPatch, r.Method)
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		var input management.PrivateConnectionUpdateV2
		require.NoError(t, json.Unmarshal(body, &input))
		require.Equal(t, updateAllowedList, util.Deref(input.AllowList))
		w.Header().Add("Content-Type", "json")
		_, err = w.Write(testutil.MustJSON(
			struct {
				PrivateConnectionID uuid.UUID
			}{
				PrivateConnectionID: privateConnectionID,
			},
		))
		require.NoError(t, err)
		privateConnection.AllowList = input.AllowList // Finally, the AllowList after resume.
	}

	privateConnectionsDeleteHandler := func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, strings.Join([]string{"/v2/privateConnections", privateConnectionID.String()}, "/"), r.URL.Path)
		require.Equal(t, http.MethodDelete, r.Method)

		w.Header().Add("Content-Type", "json")
		_, err := w.Write(testutil.MustJSON(
			struct {
				PrivateConnectionID uuid.UUID
			}{
				PrivateConnectionID: privateConnectionID,
			},
		))
		require.NoError(t, err)
	}

	readOnlyHandlers := []func(w http.ResponseWriter, r *http.Request) bool{
		workspaceGroupsGetHandler,
		workspacesGetHandler,
		privateConnectionsGetHandler,
	}

	writeHandlers := []func(w http.ResponseWriter, r *http.Request){
		workspaceGroupsPostHandler,
		workspacesPostHandler,
		privateConnectionsPostHandler,
		privateConnectionsPatchHandler,
		privateConnectionsPatchHandler, // retry
		privateConnectionsDeleteHandler,
		workspacesDeleteHandler,
		workspaceGroupsDeleteHandler,
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, h := range readOnlyHandlers {
			if h(w, r) {
				return
			}
		}

		h := writeHandlers[0]

		h(w, r)

		writeHandlers = writeHandlers[1:]
	}))
	t.Cleanup(server.Close)

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: server.URL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: examples.PrivateConnectionsResource,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", config.IDAttribute, privateConnectionID.String()),
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "active_at", "2025-01-21T11:11:38.145343Z"),
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "allow_list", allowedList),
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "created_at", "2025-01-21T11:11:38.145343Z"),
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "endpoint", "com.amazonaws.vpce.eu-central-1.vpce-svc-074a8eb58bb50c406"),
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "outbound_allow_list", "127.0.0.0"),
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "service_name", "test name"),
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "status", "ACTIVE"),
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "type", "INBOUND"),
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "workspace_id", "283d4b0d-b0d6-485a-bc2d-a763c523c68a"),
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "cluster_id", "283d4b0d-b0d6-485a-bc2d-a763c523c68a"),
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "workspace_group_id", "a4df90a6-e2b2-4de6-a50e-bd0a05aeaa09"),
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "updated_at", "2025-01-21T11:11:38.145343Z"),
				),
			},
			{
				Config: testutil.UpdatableConfig(examples.PrivateConnectionsResource).
					WithPrivateConnectionResource("this")("allow_list", cty.StringVal(updateAllowedList)).
					String(),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", config.IDAttribute, privateConnectionID.String()),
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "active_at", "2025-01-21T11:11:38.145343Z"),
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "allow_list", updateAllowedList),
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "created_at", "2025-01-21T11:11:38.145343Z"),
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "endpoint", "com.amazonaws.vpce.eu-central-1.vpce-svc-074a8eb58bb50c406"),
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "outbound_allow_list", "127.0.0.0"),
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "service_name", "test name"),
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "status", "ACTIVE"),
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "type", "INBOUND"),
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "workspace_id", "283d4b0d-b0d6-485a-bc2d-a763c523c68a"),
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "cluster_id", "283d4b0d-b0d6-485a-bc2d-a763c523c68a"),
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "workspace_group_id", "a4df90a6-e2b2-4de6-a50e-bd0a05aeaa09"),
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "updated_at", "2025-01-21T11:11:38.145343Z"),
				),
			},
		},
	})

	require.Empty(t, writeHandlers, "all the mutating REST calls should have been called, but %d is left not called yet", len(writeHandlers))
}

// TestMalformedWorkspaceIdentifierAliasesFailAtPlan guards against uuid.MustParse
// panicking during Create/resolveClusterID. Only cluster_id originally had a UUID
// validator; a malformed workspace_id or workspace_group_id must now be rejected at
// plan time too, instead of passing plan and crashing the provider later.
func TestMalformedWorkspaceIdentifierAliasesFailAtPlan(t *testing.T) {
	for _, tc := range []struct {
		name      string
		attribute string
	}{
		{name: "workspace_id", attribute: "workspace_id"},
		{name: "workspace_group_id", attribute: "workspace_group_id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testutil.UnitTest(t, testutil.UnitTestConfig{
				APIKey: testutil.UnusedAPIKey,
			}, resource.TestCase{
				Steps: []resource.TestStep{
					{
						Config: fmt.Sprintf(`
provider "singlestoredb" {
}

resource "singlestoredb_private_connection" "this" {
  type         = "OUTBOUND"
  service_name = "test-service"
  %s           = "not-a-uuid"
}
`, tc.attribute),
						PlanOnly:    true,
						ExpectError: regexp.MustCompile(`(?i)uuid`),
					},
				},
			})
		})
	}
}

// TestChangingClusterIDAloneReportsChangingClusterIDNotSupported guards against the
// generic "cluster_id and workspace_id must be equal" conflict check firing first when
// only cluster_id changes. workspace_id is Optional+Computed with UseStateForUnknown, so
// an unset workspace_id still plans to its prior-state value (the old cluster_id), which
// would otherwise look like a conflict with the newly configured cluster_id. The specific
// "Changing the cluster_id configuration is not supported" error must win instead.
func TestChangingClusterIDAloneReportsChangingClusterIDNotSupported(t *testing.T) {
	oldClusterID := uuid.MustParse("283d4b0d-b0d6-485a-bc2d-a763c523c68a")
	newClusterID := uuid.MustParse("458d14e6-fcc4-4985-a2a6-f1f1f15cef2f")

	privateConnectionsGetHandler := createGetHandler(t, strings.Join([]string{"/v2/privateConnections", privateConnectionID.String()}, "/"), management.ClusterPrivateConnection{
		AllowList:           util.Ptr(allowedList),
		PrivateConnectionID: privateConnectionID,
		Status:              util.Ptr(management.ClusterPrivateConnectionStatusACTIVE),
		Type:                util.Ptr(management.ClusterPrivateConnectionTypeINBOUND),
		ClusterID:           util.Ptr(oldClusterID),
	})
	privateConnectionsPostHandler := func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/v2/privateConnections", r.URL.Path)
		require.Equal(t, http.MethodPost, r.Method)
		w.Header().Add("Content-Type", "json")
		_, err := w.Write(testutil.MustJSON(struct{ PrivateConnectionID uuid.UUID }{PrivateConnectionID: privateConnectionID}))
		require.NoError(t, err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if privateConnectionsGetHandler(w, r) {
			return
		}
		if r.URL.Path == "/v2/privateConnections" && r.Method == http.MethodPost {
			privateConnectionsPostHandler(w, r)

			return
		}
		// restoreWorkspaceGroupID's best-effort lookup for the deprecated alias; a 404
		// leaves it unset without failing the read.
		if strings.HasPrefix(r.URL.Path, "/v1/workspaces/") && r.Method == http.MethodGet {
			w.WriteHeader(http.StatusNotFound)

			return
		}
		if r.URL.Path == strings.Join([]string{"/v2/privateConnections", privateConnectionID.String()}, "/") && r.Method == http.MethodDelete {
			w.Header().Add("Content-Type", "json")
			_, err := w.Write(testutil.MustJSON(struct{ PrivateConnectionID uuid.UUID }{PrivateConnectionID: privateConnectionID}))
			require.NoError(t, err)

			return
		}
		t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
	}))
	t.Cleanup(server.Close)

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: server.URL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: fmt.Sprintf(`
provider "singlestoredb" {
}

resource "singlestoredb_private_connection" "this" {
  type       = "INBOUND"
  allow_list = %[1]q
  cluster_id = %[2]q
}
`, allowedList, oldClusterID.String()),
			},
			{
				Config: fmt.Sprintf(`
provider "singlestoredb" {
}

resource "singlestoredb_private_connection" "this" {
  type       = "INBOUND"
  allow_list = %[1]q
  cluster_id = %[2]q
}
`, allowedList, newClusterID.String()),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`Changing the cluster_id configuration is not supported`),
			},
		},
	})
}

// TestClusterIdentifiersKeepConfiguredUUIDSpelling covers cluster_id and workspace_id
// given in a letter case other than the lowercase the API returns: equal UUIDs are not
// conflicting aliases, apply stores the configured spelling, and a case-only change
// updates state without calling the API.
func TestClusterIdentifiersKeepConfiguredUUIDSpelling(t *testing.T) {
	clusterID := uuid.MustParse("283d4b0d-b0d6-485a-bc2d-a763c523c68a")
	upper := strings.ToUpper(clusterID.String())
	connectionPath := strings.Join([]string{"/v2/privateConnections", privateConnectionID.String()}, "/")

	getHandler := createGetHandler(t, connectionPath, management.ClusterPrivateConnection{
		AllowList:           util.Ptr(allowedList),
		PrivateConnectionID: privateConnectionID,
		Status:              util.Ptr(management.ClusterPrivateConnectionStatusACTIVE),
		Type:                util.Ptr(management.ClusterPrivateConnectionTypeINBOUND),
		ClusterID:           util.Ptr(clusterID),
	})
	var mu sync.Mutex
	posts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if getHandler(w, r) {
			return
		}
		switch {
		case r.URL.Path == "/v2/privateConnections" && r.Method == http.MethodPost:
			var input management.PrivateConnectionCreateV2
			require.NoError(t, json.NewDecoder(r.Body).Decode(&input))
			require.Equal(t, clusterID, input.ClusterID)
			mu.Lock()
			posts++
			mu.Unlock()
		case strings.HasPrefix(r.URL.Path, "/v1/workspaces/") && r.Method == http.MethodGet:
			w.WriteHeader(http.StatusNotFound)

			return
		case r.URL.Path == connectionPath && r.Method == http.MethodDelete:
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)

			return
		}
		w.Header().Add("Content-Type", "json")
		_, err := w.Write(testutil.MustJSON(struct{ PrivateConnectionID uuid.UUID }{PrivateConnectionID: privateConnectionID}))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	cfg := func(cluster, workspace string) string {
		return fmt.Sprintf(`
provider "singlestoredb" {
}

resource "singlestoredb_private_connection" "this" {
  type         = "INBOUND"
  allow_list   = %[1]q
  cluster_id   = %[2]q
  workspace_id = %[3]q
}
`, allowedList, cluster, workspace)
	}

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: server.URL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: cfg(upper, clusterID.String()),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "cluster_id", upper),
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "workspace_id", clusterID.String()),
				),
			},
			{
				Config: cfg(clusterID.String(), upper),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "cluster_id", clusterID.String()),
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "workspace_id", upper),
				),
			},
		},
	})

	require.Equal(t, 1, posts)
}

// TestCreatePrivateConnectionWithoutClusterIdentifierFailsAtPlan guards against a config
// that configures none of cluster_id, workspace_id, or workspace_group_id passing plan
// and only failing later, mid-apply, inside resolveClusterID.
func TestCreatePrivateConnectionWithoutClusterIdentifierFailsAtPlan(t *testing.T) {
	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIKey: testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: `
provider "singlestoredb" {
}

resource "singlestoredb_private_connection" "this" {
  type         = "OUTBOUND"
  service_name = "test-service"
}
`,
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`(?s)Missing Attribute Configuration.*cluster_id.*workspace_id.*workspace_group_id`),
			},
		},
	})
}

func createGetHandler(t *testing.T, expectedPath string, responseData interface{}) func(w http.ResponseWriter, r *http.Request) bool {
	t.Helper()

	return func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != expectedPath || r.Method != http.MethodGet {
			return false
		}

		w.Header().Add("Content-Type", "application/json")
		_, err := w.Write(testutil.MustJSON(responseData))
		require.NoError(t, err)

		return true
	}
}

func TestPrivateConnectionResourceIntegration(t *testing.T) {
	testutil.IntegrationTest(t, testutil.IntegrationTestConfig{
		APIKey: os.Getenv(config.EnvTestAPIKey),
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: examples.PrivateConnectionsResource,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("singlestoredb_private_connection.this", config.IDAttribute),
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "allow_list", allowedList),
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "type", "INBOUND"),
					resource.TestCheckResourceAttrSet("singlestoredb_private_connection.this", "workspace_id"),
					resource.TestCheckResourceAttrSet("singlestoredb_private_connection.this", "workspace_group_id"),
				),
			},
			{
				// The Management API accepts AWS account IDs only. Values such as
				// "updated-<account>" are ignored, leaving the original allow list
				// in place and causing the provider's update wait to time out.
				Config: testutil.UpdatableConfig(examples.PrivateConnectionsResource).
					WithPrivateConnectionResource("this")("allow_list", cty.StringVal(integrationAllowList)).
					String(),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("singlestoredb_private_connection.this", config.IDAttribute),
					resource.TestCheckResourceAttr("singlestoredb_private_connection.this", "allow_list", integrationAllowList),
				),
			},
		},
	})
}
