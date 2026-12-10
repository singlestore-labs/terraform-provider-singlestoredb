package delegatedentities_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/resource"
	"github.com/singlestore-labs/singlestore-go/management"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/examples"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/config"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/testutil"
	"github.com/stretchr/testify/require"
	"github.com/zclconf/go-cty/cty"
)

func TestReadsClusterIdentity(t *testing.T) {
	clusterID := uuid.MustParse("aabbccdd-eeff-1234-5678-90abcdef1234")
	expectedIdentity := "arn:aws:iam::123456789012:role/spaabbccddeeff1234567890abcdef1234"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodGet, r.Method)
		require.Equal(t, fmt.Sprintf("/v2/clusters/%s/identity", clusterID), r.URL.Path)
		w.Header().Add("Content-Type", "application/json")
		_, err := w.Write(testutil.MustJSON(management.CloudWorkloadIdentity{
			Identity: expectedIdentity,
		}))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: server.URL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: testutil.UpdatableConfig(examples.ClusterIdentityDataSource).
					WithClusterIdentityDataSource("this")("cluster_id", cty.StringVal(clusterID.String())).
					String(),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.singlestoredb_cluster_identity.this", config.IDAttribute, clusterID.String()),
					resource.TestCheckResourceAttr("data.singlestoredb_cluster_identity.this", "cluster_id", clusterID.String()),
					resource.TestCheckResourceAttr("data.singlestoredb_cluster_identity.this", "identity", expectedIdentity),
				),
			},
		},
	})
}

func TestClusterIdentityConflictNotConfigured(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"message":"identity not configured for cluster"}`))
	}))
	t.Cleanup(server.Close)

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: server.URL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: testutil.UpdatableConfig(examples.ClusterIdentityDataSource).
					WithClusterIdentityDataSource("this")("cluster_id", cty.StringVal(uuid.New().String())).
					String(),
				ExpectError: regexp.MustCompile("Cloud workload identity is not configured"),
			},
		},
	})
}

func TestClusterIdentityForbidden(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"operation not supported for cluster type"}`))
	}))
	t.Cleanup(server.Close)

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: server.URL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: testutil.UpdatableConfig(examples.ClusterIdentityDataSource).
					WithClusterIdentityDataSource("this")("cluster_id", cty.StringVal(uuid.New().String())).
					String(),
				ExpectError: regexp.MustCompile(`not supported for this\s+cluster type or organization`),
			},
		},
	})
}

func TestClusterIdentityNotFound(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(server.Close)

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: server.URL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: testutil.UpdatableConfig(examples.ClusterIdentityDataSource).
					WithClusterIdentityDataSource("this")("cluster_id", cty.StringVal(uuid.New().String())).
					String(),
				ExpectError: regexp.MustCompile(`Cluster not found`),
			},
		},
	})
}

func TestClusterIdentityForbiddenAccessDeniedPreservesHint(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"Access to organization is not authorized"}`))
	}))
	t.Cleanup(server.Close)

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: server.URL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: testutil.UpdatableConfig(examples.ClusterIdentityDataSource).
					WithClusterIdentityDataSource("this")("cluster_id", cty.StringVal(uuid.New().String())).
					String(),
				ExpectError: regexp.MustCompile(`authenticated account is not authorized`),
			},
		},
	})
}

func TestClusterIdentityInvalidUUID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		require.Fail(t, "should not call API with invalid UUID")
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: server.URL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: testutil.UpdatableConfig(examples.ClusterIdentityDataSource).
					WithClusterIdentityDataSource("this")("cluster_id", cty.StringVal("not-a-uuid")).
					String(),
				ExpectError: regexp.MustCompile("invalid UUID"),
			},
		},
	})
}
