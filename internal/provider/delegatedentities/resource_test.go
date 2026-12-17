package delegatedentities_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/resource"
	"github.com/singlestore-labs/singlestore-go/management"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/examples"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/config"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/testutil"
	"github.com/stretchr/testify/require"
	"github.com/zclconf/go-cty/cty"
)

const testDelegatedEntity = "arn:aws:iam::123456789012:role/singlestore-s3-ro"

func mustDelegatedEntitiesJSON(entities []management.DelegatedEntity) []byte {
	return testutil.MustJSON(management.DelegatedEntitiesResult{Entities: entities})
}

func TestDelegatedEntityLifecycleAndReplace(t *testing.T) {
	clusterID := uuid.MustParse("aabbccdd-eeff-1234-5678-90abcdef1234")
	entityA := testDelegatedEntity
	entityB := "arn:aws:iam::123456789012:role/path/sub/singlestore-s3-rw"
	createdAtA := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	createdAtB := time.Date(2026, 11, 30, 11, 0, 0, 0, time.UTC)
	expectedPath := fmt.Sprintf("/v2/clusters/%s/delegatedEntities", clusterID)

	var mu sync.Mutex
	stored := []management.DelegatedEntity{}

	writeHandlers := []func(w http.ResponseWriter, r *http.Request){
		// Step 1: POST entityA
		func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, http.MethodPost, r.Method)
			require.Equal(t, expectedPath, r.URL.Path)
			var body management.DelegatedEntitiesAppend
			raw, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			require.NoError(t, json.Unmarshal(raw, &body))
			require.Equal(t, []string{entityA}, body.Entities)

			mu.Lock()
			stored = append(stored, management.DelegatedEntity{Entity: entityA, CreatedAt: createdAtA})
			resp := slices.Clone(stored)
			mu.Unlock()

			w.Header().Add("Content-Type", "application/json")
			_, err = w.Write(mustDelegatedEntitiesJSON(resp))
			require.NoError(t, err)
		},
		// Step 2: DELETE entityA (Forces replacement)
		func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, http.MethodDelete, r.Method)
			require.Equal(t, expectedPath, r.URL.Path)
			var body management.DelegatedEntitiesRemove
			raw, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			require.NoError(t, json.Unmarshal(raw, &body))
			require.NotNil(t, body.Entities)
			require.Equal(t, []string{entityA}, *body.Entities)

			mu.Lock()
			stored = []management.DelegatedEntity{}
			mu.Unlock()

			w.WriteHeader(http.StatusNoContent)
		},
		// Step 2: POST entityB
		func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, http.MethodPost, r.Method)
			require.Equal(t, expectedPath, r.URL.Path)
			var body management.DelegatedEntitiesAppend
			raw, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			require.NoError(t, json.Unmarshal(raw, &body))
			require.Equal(t, []string{entityB}, body.Entities)

			mu.Lock()
			stored = append(stored, management.DelegatedEntity{Entity: entityB, CreatedAt: createdAtB})
			resp := slices.Clone(stored)
			mu.Unlock()

			w.Header().Add("Content-Type", "application/json")
			_, err = w.Write(mustDelegatedEntitiesJSON(resp))
			require.NoError(t, err)
		},
		// Final destroy: DELETE entityB
		func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, http.MethodDelete, r.Method)
			require.Equal(t, expectedPath, r.URL.Path)
			var body management.DelegatedEntitiesRemove
			raw, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			require.NoError(t, json.Unmarshal(raw, &body))
			require.NotNil(t, body.Entities)
			require.Equal(t, []string{entityB}, *body.Entities)

			mu.Lock()
			stored = []management.DelegatedEntity{}
			mu.Unlock()

			w.WriteHeader(http.StatusNoContent)
		},
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == expectedPath {
			mu.Lock()
			resp := slices.Clone(stored)
			mu.Unlock()
			w.Header().Add("Content-Type", "application/json")
			_, err := w.Write(mustDelegatedEntitiesJSON(resp))
			require.NoError(t, err)

			return
		}

		require.NotEmpty(t, writeHandlers, "unexpected write request: %s %s", r.Method, r.URL.Path)
		h := writeHandlers[0]
		writeHandlers = writeHandlers[1:]
		h(w, r)
	}))
	t.Cleanup(server.Close)

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: server.URL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: examples.DelegatedEntityResource,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("singlestoredb_delegated_entity.this", config.IDAttribute, fmt.Sprintf("%s/%s", clusterID, entityA)),
					resource.TestCheckResourceAttr("singlestoredb_delegated_entity.this", "cluster_id", clusterID.String()),
					resource.TestCheckResourceAttr("singlestoredb_delegated_entity.this", "entity", entityA),
					resource.TestCheckResourceAttr("singlestoredb_delegated_entity.this", "created_at", createdAtA.Format(time.RFC3339)),
				),
			},
			{
				Config: testutil.UpdatableConfig(examples.DelegatedEntityResource).
					WithDelegatedEntityResource("this")("entity", cty.StringVal(entityB)).
					String(),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("singlestoredb_delegated_entity.this", config.IDAttribute, fmt.Sprintf("%s/%s", clusterID, entityB)),
					resource.TestCheckResourceAttr("singlestoredb_delegated_entity.this", "cluster_id", clusterID.String()),
					resource.TestCheckResourceAttr("singlestoredb_delegated_entity.this", "entity", entityB),
					resource.TestCheckResourceAttr("singlestoredb_delegated_entity.this", "created_at", createdAtB.Format(time.RFC3339)),
				),
			},
			{
				ResourceName:      "singlestoredb_delegated_entity.this",
				ImportState:       true,
				ImportStateVerify: true,
			},
		},
	})

	require.Empty(t, writeHandlers, "all expected mutating calls must be executed")
}

func TestDelegatedEntityAlreadyExistsOnCreate(t *testing.T) {
	clusterID := uuid.MustParse("aabbccdd-eeff-1234-5678-90abcdef1234")
	entity := testDelegatedEntity
	createdAt := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodGet, r.Method, "POST must not be called when entity already exists")
		require.Equal(t, fmt.Sprintf("/v2/clusters/%s/delegatedEntities", clusterID), r.URL.Path)
		w.Header().Add("Content-Type", "application/json")
		_, err := w.Write(mustDelegatedEntitiesJSON([]management.DelegatedEntity{
			{Entity: entity, CreatedAt: createdAt},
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
				Config:      examples.DelegatedEntityResource,
				ExpectError: regexp.MustCompile(`(?s)already registered.*terraform import`),
			},
		},
	})
}

func TestDelegatedEntityDriftRemovedExternally(t *testing.T) {
	clusterID := uuid.MustParse("aabbccdd-eeff-1234-5678-90abcdef1234")
	entity := testDelegatedEntity
	createdAt := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

	var mu sync.Mutex
	stored := []management.DelegatedEntity{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			w.Header().Add("Content-Type", "application/json")
			_, err := w.Write(mustDelegatedEntitiesJSON(stored))
			require.NoError(t, err)
		case http.MethodPost:
			stored = []management.DelegatedEntity{{Entity: entity, CreatedAt: createdAt}}
			w.Header().Add("Content-Type", "application/json")
			_, err := w.Write(mustDelegatedEntitiesJSON(stored))
			require.NoError(t, err)
		case http.MethodDelete:
			stored = []management.DelegatedEntity{}
			w.WriteHeader(http.StatusNoContent)
		default:
			require.Failf(t, "unexpected method", "%s %s", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(server.Close)

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: server.URL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: examples.DelegatedEntityResource,
				Check: resource.TestCheckResourceAttr(
					"singlestoredb_delegated_entity.this",
					config.IDAttribute,
					fmt.Sprintf("%s/%s", clusterID, entity),
				),
			},
			{
				PreConfig: func() {
					mu.Lock()
					stored = []management.DelegatedEntity{}
					mu.Unlock()
				},
				Config:             examples.DelegatedEntityResource,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
		},
	})
}

func TestDelegatedEntityReadClusterNotFoundRemovesState(t *testing.T) {
	clusterID := uuid.MustParse("aabbccdd-eeff-1234-5678-90abcdef1234")
	entity := testDelegatedEntity
	createdAt := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

	var mu sync.Mutex
	clusterDeleted := false
	stored := []management.DelegatedEntity{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if clusterDeleted {
			w.WriteHeader(http.StatusNotFound)

			return
		}
		switch r.Method {
		case http.MethodGet:
			w.Header().Add("Content-Type", "application/json")
			_, err := w.Write(mustDelegatedEntitiesJSON(stored))
			require.NoError(t, err)
		case http.MethodPost:
			stored = []management.DelegatedEntity{{Entity: entity, CreatedAt: createdAt}}
			w.Header().Add("Content-Type", "application/json")
			_, err := w.Write(mustDelegatedEntitiesJSON(stored))
			require.NoError(t, err)
		case http.MethodDelete:
			stored = []management.DelegatedEntity{}
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(server.Close)

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: server.URL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: examples.DelegatedEntityResource,
				Check: resource.TestCheckResourceAttr(
					"singlestoredb_delegated_entity.this",
					config.IDAttribute,
					fmt.Sprintf("%s/%s", clusterID, entity),
				),
			},
			{
				PreConfig: func() {
					mu.Lock()
					clusterDeleted = true
					mu.Unlock()
				},
				Config:             examples.DelegatedEntityResource,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
		},
	})
}

func TestDelegatedEntityDelete207Failed(t *testing.T) {
	entity := testDelegatedEntity
	createdAt := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

	var mu sync.Mutex
	stored := []management.DelegatedEntity{}
	failDelete := true

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			w.Header().Add("Content-Type", "application/json")
			_, err := w.Write(mustDelegatedEntitiesJSON(stored))
			require.NoError(t, err)
		case http.MethodPost:
			stored = []management.DelegatedEntity{{Entity: entity, CreatedAt: createdAt}}
			w.Header().Add("Content-Type", "application/json")
			_, err := w.Write(mustDelegatedEntitiesJSON(stored))
			require.NoError(t, err)
		case http.MethodDelete:
			if failDelete {
				failDelete = false
				w.Header().Add("Content-Type", "application/json")
				w.WriteHeader(http.StatusMultiStatus)
				_, err := w.Write([]byte(fmt.Sprintf(`{"deleted":[],"failed":[%q]}`, entity)))
				require.NoError(t, err)

				return
			}
			stored = []management.DelegatedEntity{}
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(server.Close)

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: server.URL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: examples.DelegatedEntityResource,
			},
			{
				Config:      examples.DelegatedEntityResource,
				Destroy:     true,
				ExpectError: regexp.MustCompile("Failed to delete delegated entity"),
			},
		},
	})
}

func TestDelegatedEntityCreateErrorMappings(t *testing.T) {
	cases := []struct {
		name        string
		status      int
		body        string
		expectError string
	}{
		{
			name:        "conflict identity not configured",
			status:      http.StatusConflict,
			body:        `{"message":"identity not configured"}`,
			expectError: "Cloud workload identity is not configured",
		},
		{
			name:        "forbidden unsupported cluster type",
			status:      http.StatusForbidden,
			body:        `{"message":"not supported for cluster type"}`,
			expectError: `not supported for this\s+cluster type or organization`,
		},
		{
			name:        "unauthorized stops immediately",
			status:      http.StatusUnauthorized,
			body:        `{"message":"unauthorized"}`,
			expectError: http.StatusText(http.StatusUnauthorized),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					w.Header().Add("Content-Type", "application/json")
					_, err := w.Write([]byte(`{"entities":[]}`))
					require.NoError(t, err)

					return
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(server.Close)

			testutil.UnitTest(t, testutil.UnitTestConfig{
				APIServiceURL: server.URL,
				APIKey:        testutil.UnusedAPIKey,
			}, resource.TestCase{
				Steps: []resource.TestStep{
					{
						Config:      examples.DelegatedEntityResource,
						ExpectError: regexp.MustCompile(tc.expectError),
					},
				},
			})
		})
	}
}

func TestDelegatedEntityPreservesClusterIDCasing(t *testing.T) {
	upperClusterID := "AABBCCDD-EEFF-1234-5678-90ABCDEF1234"
	entity := testDelegatedEntity
	createdAt := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

	var mu sync.Mutex
	stored := []management.DelegatedEntity{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			w.Header().Add("Content-Type", "application/json")
			_, err := w.Write(mustDelegatedEntitiesJSON(stored))
			require.NoError(t, err)
		case http.MethodPost:
			stored = []management.DelegatedEntity{{Entity: entity, CreatedAt: createdAt}}
			w.Header().Add("Content-Type", "application/json")
			_, err := w.Write(mustDelegatedEntitiesJSON(stored))
			require.NoError(t, err)
		case http.MethodDelete:
			stored = []management.DelegatedEntity{}
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(server.Close)

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: server.URL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: testutil.UpdatableConfig(examples.DelegatedEntityResource).
					WithDelegatedEntityResource("this")("cluster_id", cty.StringVal(upperClusterID)).
					String(),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("singlestoredb_delegated_entity.this", config.IDAttribute, fmt.Sprintf("%s/%s", upperClusterID, entity)),
					resource.TestCheckResourceAttr("singlestoredb_delegated_entity.this", "cluster_id", upperClusterID),
				),
			},
		},
	})
}

func TestDelegatedEntityCreateWaitFailureRecordsPartialState(t *testing.T) {
	var mu sync.Mutex
	postCalled := false
	deleteCalled := false

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			if !postCalled {
				w.Header().Add("Content-Type", "application/json")
				_, err := w.Write([]byte(`{"entities":[]}`))
				require.NoError(t, err)

				return
			}
			// Post-create wait receives 401 and stops immediately.
			w.WriteHeader(http.StatusUnauthorized)
		case http.MethodPost:
			postCalled = true
			// Return empty list so Create enters waitForDelegatedEntity.
			w.Header().Add("Content-Type", "application/json")
			_, err := w.Write([]byte(`{"entities":[]}`))
			require.NoError(t, err)
		case http.MethodDelete:
			deleteCalled = true
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(server.Close)

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: server.URL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config:      examples.DelegatedEntityResource,
				ExpectError: regexp.MustCompile("Failed to confirm delegated entity"),
			},
		},
	})

	mu.Lock()
	defer mu.Unlock()
	require.True(t, postCalled)
	require.True(t, deleteCalled, "partial state must be saved on wait failure so Terraform destroys the tainted resource")
}

func TestDelegatedEntityDeleteAlreadyAbsent(t *testing.T) {
	cases := []struct {
		name         string
		deleteStatus int
		deleteBody   string
	}{
		{
			name:         "404 cluster or entity already gone",
			deleteStatus: http.StatusNotFound,
		},
		{
			name:         "207 without our entity in failed",
			deleteStatus: http.StatusMultiStatus,
			deleteBody:   `{"deleted":[],"failed":["arn:aws:iam::123456789012:role/other-role"]}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entity := testDelegatedEntity
			createdAt := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

			var mu sync.Mutex
			stored := []management.DelegatedEntity{}

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch r.Method {
				case http.MethodGet:
					w.Header().Add("Content-Type", "application/json")
					_, err := w.Write(mustDelegatedEntitiesJSON(stored))
					require.NoError(t, err)
				case http.MethodPost:
					stored = []management.DelegatedEntity{{Entity: entity, CreatedAt: createdAt}}
					w.Header().Add("Content-Type", "application/json")
					_, err := w.Write(mustDelegatedEntitiesJSON(stored))
					require.NoError(t, err)
				case http.MethodDelete:
					stored = []management.DelegatedEntity{}
					if tc.deleteBody != "" {
						w.Header().Add("Content-Type", "application/json")
					}
					w.WriteHeader(tc.deleteStatus)
					if tc.deleteBody != "" {
						_, err := w.Write([]byte(tc.deleteBody))
						require.NoError(t, err)
					}
				}
			}))
			t.Cleanup(server.Close)

			testutil.UnitTest(t, testutil.UnitTestConfig{
				APIServiceURL: server.URL,
				APIKey:        testutil.UnusedAPIKey,
			}, resource.TestCase{
				Steps: []resource.TestStep{
					{
						Config: examples.DelegatedEntityResource,
					},
					{
						Config:  examples.DelegatedEntityResource,
						Destroy: true,
					},
				},
			})
		})
	}
}

func TestDelegatedEntityCreatePrecheckUnreadable200FailsWithoutPost(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodGet, r.Method, "POST must not be called when precheck GET returns non-JSON 200")
		w.Header().Add("Content-Type", "text/html")
		_, err := w.Write([]byte("<html>gateway page</html>"))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: server.URL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config:      examples.DelegatedEntityResource,
				ExpectError: regexp.MustCompile("unreadable response"),
			},
		},
	})
}

func TestDelegatedEntityReadTransient404PreservesState(t *testing.T) {
	entity := testDelegatedEntity
	createdAt := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

	var mu sync.Mutex
	stored := []management.DelegatedEntity{}
	injectOne404 := false

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			if injectOne404 {
				injectOne404 = false
				w.WriteHeader(http.StatusNotFound)

				return
			}
			w.Header().Add("Content-Type", "application/json")
			_, err := w.Write(mustDelegatedEntitiesJSON(stored))
			require.NoError(t, err)
		case http.MethodPost:
			stored = []management.DelegatedEntity{{Entity: entity, CreatedAt: createdAt}}
			w.Header().Add("Content-Type", "application/json")
			_, err := w.Write(mustDelegatedEntitiesJSON(stored))
			require.NoError(t, err)
		case http.MethodDelete:
			stored = []management.DelegatedEntity{}
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(server.Close)

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: server.URL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: examples.DelegatedEntityResource,
			},
			{
				PreConfig: func() {
					mu.Lock()
					injectOne404 = true
					mu.Unlock()
				},
				Config:   examples.DelegatedEntityResource,
				PlanOnly: true,
			},
		},
	})
}

func TestDelegatedEntityCreatePrecheckNullJSONFailsWithoutPost(t *testing.T) {
	postCalls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			postCalls++
		}
		w.Header().Add("Content-Type", "application/json")
		_, err := w.Write([]byte(`null`))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: server.URL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config:      examples.DelegatedEntityResource,
				ExpectError: regexp.MustCompile(`without a JSON list`),
			},
		},
	})

	require.Equal(t, 0, postCalls, "POST must not be called when precheck GET returns JSON null")
}

func TestDelegatedEntityReadNullJSONPreservesState(t *testing.T) {
	entity := testDelegatedEntity
	createdAt := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

	var mu sync.Mutex
	stored := []management.DelegatedEntity{}
	returnNullOnGet := false

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			w.Header().Add("Content-Type", "application/json")
			if returnNullOnGet {
				returnNullOnGet = false
				_, err := w.Write([]byte(`null`))
				require.NoError(t, err)

				return
			}
			_, err := w.Write(mustDelegatedEntitiesJSON(stored))
			require.NoError(t, err)
		case http.MethodPost:
			stored = []management.DelegatedEntity{{Entity: entity, CreatedAt: createdAt}}
			w.Header().Add("Content-Type", "application/json")
			_, err := w.Write(mustDelegatedEntitiesJSON(stored))
			require.NoError(t, err)
		case http.MethodDelete:
			stored = []management.DelegatedEntity{}
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(server.Close)

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: server.URL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: examples.DelegatedEntityResource,
			},
			{
				PreConfig: func() {
					mu.Lock()
					returnNullOnGet = true
					mu.Unlock()
				},
				Config:      examples.DelegatedEntityResource,
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`without a JSON list`),
			},
			{
				// Resource must still be in state (no recreate planned).
				Config:   examples.DelegatedEntityResource,
				PlanOnly: true,
			},
		},
	})
}

func TestDelegatedEntityCreateReconcilesAmbiguousPostError(t *testing.T) {
	entity := testDelegatedEntity
	createdAt := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

	var mu sync.Mutex
	stored := []management.DelegatedEntity{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			w.Header().Add("Content-Type", "application/json")
			_, err := w.Write(mustDelegatedEntitiesJSON(stored))
			require.NoError(t, err)
		case http.MethodPost:
			// Simulate the server registering the entity and then dropping the connection.
			stored = []management.DelegatedEntity{{Entity: entity, CreatedAt: createdAt}}
			hj, ok := w.(http.Hijacker)
			require.True(t, ok)
			conn, _, err := hj.Hijack()
			require.NoError(t, err)
			_ = conn.Close()
		case http.MethodDelete:
			stored = []management.DelegatedEntity{}
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(server.Close)

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: server.URL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: examples.DelegatedEntityResource,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("singlestoredb_delegated_entity.this", "entity", entity),
					resource.TestCheckResourceAttr("singlestoredb_delegated_entity.this", "created_at", createdAt.Format(time.RFC3339)),
				),
			},
		},
	})
}

func TestDelegatedEntityCreateDecodeErrorOn200RecordsPartialState(t *testing.T) {
	var mu sync.Mutex
	getCalls := 0
	deleteCalls := 0

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			getCalls++
			if getCalls == 1 {
				w.Header().Add("Content-Type", "application/json")
				_, err := w.Write([]byte(`{"entities":[]}`))
				require.NoError(t, err)

				return
			}
			// Reconciliation GET fails after POST returned 200 with malformed JSON.
			w.WriteHeader(http.StatusBadRequest)
		case http.MethodPost:
			w.Header().Add("Content-Type", "application/json")
			_, err := w.Write([]byte(`{not-json`))
			require.NoError(t, err)
		case http.MethodDelete:
			deleteCalls++
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(server.Close)

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: server.URL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config:      examples.DelegatedEntityResource,
				ExpectError: regexp.MustCompile(`SingleStore API client call failed`),
			},
		},
	})

	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, 1, deleteCalls, "partial state must be recorded so Terraform cleans up the tainted resource")
}

func TestDelegatedEntityCreateReconcilesEventualConsistencyAfterPostDrop(t *testing.T) {
	entity := testDelegatedEntity
	createdAt := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

	var mu sync.Mutex
	stored := []management.DelegatedEntity{}
	reconcileGets := 0
	postDropped := false

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			w.Header().Add("Content-Type", "application/json")
			if postDropped {
				reconcileGets++
				if reconcileGets == 1 {
					// First reconciliation GET misses due to eventual consistency.
					_, err := w.Write([]byte(`{"entities":[]}`))
					require.NoError(t, err)

					return
				}
			}
			_, err := w.Write(mustDelegatedEntitiesJSON(stored))
			require.NoError(t, err)
		case http.MethodPost:
			stored = []management.DelegatedEntity{{Entity: entity, CreatedAt: createdAt}}
			postDropped = true
			hj, ok := w.(http.Hijacker)
			require.True(t, ok)
			conn, _, err := hj.Hijack()
			require.NoError(t, err)
			_ = conn.Close()
		case http.MethodDelete:
			stored = []management.DelegatedEntity{}
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(server.Close)

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: server.URL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: examples.DelegatedEntityResource,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("singlestoredb_delegated_entity.this", "entity", entity),
					resource.TestCheckResourceAttr("singlestoredb_delegated_entity.this", "created_at", createdAt.Format(time.RFC3339)),
				),
			},
		},
	})

	mu.Lock()
	defer mu.Unlock()
	require.GreaterOrEqual(t, reconcileGets, 2, "reconciliation must retry GET after an initial eventual-consistency miss")
}

func TestDelegatedEntityCreateAmbiguousPostWithFailedReconcileRecordsPartialState(t *testing.T) {
	var mu sync.Mutex
	getCalls := 0
	deleteCalls := 0

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			getCalls++
			if getCalls == 1 {
				w.Header().Add("Content-Type", "application/json")
				_, err := w.Write([]byte(`{"entities":[]}`))
				require.NoError(t, err)

				return
			}
			// Reconciliation GET cannot confirm absence.
			w.WriteHeader(http.StatusBadRequest)
		case http.MethodPost:
			// Truncated 200 body triggers io.ErrUnexpectedEOF (not json.SyntaxError).
			hj, ok := w.(http.Hijacker)
			require.True(t, ok)
			conn, buf, err := hj.Hijack()
			require.NoError(t, err)
			_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 50\r\n\r\n[{\"entity\":")
			_ = buf.Flush()
			_ = conn.Close()
		case http.MethodDelete:
			deleteCalls++
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(server.Close)

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: server.URL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config:      examples.DelegatedEntityResource,
				ExpectError: regexp.MustCompile(`SingleStore API client call failed`),
			},
		},
	})

	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, 1, deleteCalls, "partial state must be recorded when POST fails ambiguously and GET cannot confirm absence")
}

func delegatedEntityIntegrationConfig(entity string) string {
	return testutil.WithoutOutputs(examples.ClustersResource) + fmt.Sprintf(`
data "singlestoredb_cluster_identity" "this" {
  cluster_id = singlestoredb_cluster.this.id
}

resource "singlestoredb_delegated_entity" "this" {
  cluster_id = singlestoredb_cluster.this.id
  entity     = %q
}
`, entity)
}

func TestDelegatedEntityIntegration(t *testing.T) {
	entityA := "arn:aws:iam::123456789012:role/tf-acc-delegated-entity-a"
	entityB := "arn:aws:iam::123456789012:role/path/tf-acc-delegated-entity-b"

	testutil.IntegrationTest(t, testutil.IntegrationTestConfig{
		APIKey: os.Getenv(config.EnvTestAPIKey),
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: delegatedEntityIntegrationConfig(entityA),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrPair("data.singlestoredb_cluster_identity.this", config.IDAttribute, "singlestoredb_cluster.this", config.IDAttribute),
					resource.TestCheckResourceAttrSet("data.singlestoredb_cluster_identity.this", "identity"),
					resource.TestCheckResourceAttrPair("singlestoredb_delegated_entity.this", "cluster_id", "singlestoredb_cluster.this", config.IDAttribute),
					resource.TestCheckResourceAttr("singlestoredb_delegated_entity.this", "entity", entityA),
					resource.TestCheckResourceAttrSet("singlestoredb_delegated_entity.this", "created_at"),
				),
			},
			{
				ResourceName:      "singlestoredb_delegated_entity.this",
				ImportState:       true,
				ImportStateVerify: true,
			},
			{
				Config: delegatedEntityIntegrationConfig(entityB),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrPair("singlestoredb_delegated_entity.this", "cluster_id", "singlestoredb_cluster.this", config.IDAttribute),
					resource.TestCheckResourceAttr("singlestoredb_delegated_entity.this", "entity", entityB),
					resource.TestCheckResourceAttrSet("singlestoredb_delegated_entity.this", "created_at"),
				),
			},
		},
	})
}
